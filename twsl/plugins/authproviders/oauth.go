// Package authproviders supplies subscription-based credentials for the anthropic
// and openai inference providers. "claude" signs in with a Claude (Anthropic)
// subscription, "codex" with a ChatGPT/Codex (OpenAI) subscription.
//
// Both login flows follow dario: Claude uses PKCE with the copy-and-paste
// redirect, Codex uses its PKCE authorization-code flow with the Codex CLI's
// redirect URI. Both are browser-on-another-machine flows, so neither needs a
// localhost callback server here. Refresh tokens rotate on every use, so
// refreshes are single-flight and dario's retry, cooldown and terminal-failure
// rules apply.
package authproviders

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/network"
	"github.com/maximhq/bifrost/framework/livestore"
)

const (
	// maxOAuthBodyBytes bounds every response read from an authorization server.
	maxOAuthBodyBytes = 1 << 20
	// tokenTimeout bounds one token endpoint call. Dario uses 30s for code
	// exchange and Codex refresh, 15s per Claude refresh attempt.
	tokenTimeout         = 30 * time.Second
	claudeRefreshTimeout = 15 * time.Second
	// expiryMargin is dario's REFRESH_BUFFER_MS: refresh 30 minutes before
	// expiry, so a nearly expired token is never handed to an upstream call.
	expiryMargin = 30 * time.Minute
	// Claude refresh retries, like dario: three attempts with 2s then 4s
	// backoff, and a 60s cooldown after a failure.
	refreshAttempts = 3
	refreshCooldown = 60 * time.Second
	// stateTTL bounds a pending authorization request.
	stateTTL = 15 * time.Minute
)

// ClaudeOAuthBeta must accompany every OAuth-authenticated Anthropic request
// and the profile lookup; without it Anthropic rejects the bearer as an API key.
const ClaudeOAuthBeta = "oauth-2025-04-20"

// tokenScopes mirrors dario: an absent scope claim still means inference is
// available.
func tokenScopes(scope string) []string {
	if fields := strings.Fields(scope); len(fields) > 0 {
		return fields
	}
	return []string{"user:inference"}
}

// Kind names the subscription whose OAuth flow is used.
type Kind string

const (
	KindClaude Kind = "claude"
	KindCodex  Kind = "codex"
)

// ParseKind accepts a kind or a provider name, so the sign-in routes can be
// addressed as /api/providers/anthropic/sign-in as well as .../claude/sign-in.
func ParseKind(value string) (Kind, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case string(KindClaude), "anthropic":
		return KindClaude, true
	case string(KindCodex), "openai":
		return KindCodex, true
	default:
		return "", false
	}
}

// Provider returns the inference provider the credentials are for.
func (k Kind) Provider() string {
	if k == KindCodex {
		return "openai"
	}
	return "anthropic"
}

// Flow is how a login is completed. Dario's manual paste flows are both
// authorization-code flows, so there is one flow today; the value is kept on
// the wire so a future callback flow can be added without changing clients.
type Flow string

const FlowCode Flow = "code"

// Endpoints are the authorization-server URLs. They are fields rather than
// constants so tests can point the engine at a fake server.
type Endpoints struct {
	ClaudeAuthorizeURL string
	ClaudeTokenURL     string
	ClaudeProfileURL   string
	CodexAuthorizeURL  string
	CodexTokenURL      string
}

// DefaultEndpoints returns the production endpoints. Claude values come from
// dario and CLIProxyAPI; Codex values from the Codex CLI and CLIProxyAPI.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		ClaudeAuthorizeURL: "https://claude.ai/oauth/authorize",
		ClaudeTokenURL:     "https://platform.claude.com/v1/oauth/token",
		ClaudeProfileURL:   "https://api.anthropic.com/api/oauth/profile",
		CodexAuthorizeURL:  "https://auth.openai.com/oauth/authorize",
		CodexTokenURL:      "https://auth.openai.com/oauth/token",
	}
}

// Tokens is one successful token response, normalised across both providers.
type Tokens struct {
	AccessToken    string
	RefreshToken   string
	IDToken        string
	ExpiresAt      time.Time
	Email          string
	AccountID      string
	OrganizationID string
	Plan           string
	Scopes         []string
}

// IsExpiring reports whether a token is missing or within expiryMargin of its
// expiry. A zero expiry is treated as expiring: a token with no lifetime cannot
// be served safely.
func (t *Tokens) IsExpiring() bool {
	return t == nil || t.AccessToken == "" || t.ExpiresAt.IsZero() || time.Until(t.ExpiresAt) <= expiryMargin
}

// Pending is one in-flight authorization request. Its state and PKCE verifier
// are kept server-side; the browser only sees the authorization URL.
type Pending struct {
	State        string    `json:"state"`
	CodeVerifier string    `json:"code_verifier"`
	Kind         Kind      `json:"kind"`
	RedirectURI  string    `json:"redirect_uri"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// Start is what a caller needs to finish a login.
type Start struct {
	Kind         Kind   `json:"kind"`
	Provider     string `json:"provider"`
	Flow         Flow   `json:"flow"`
	State        string `json:"state"`
	AuthorizeURL string `json:"authorize_url"`
}

// ErrExpired means an authorization request is no longer usable.
var ErrExpired = errors.New("authorization request expired")

// Engine performs the OAuth exchanges. One engine is shared by the whole
// process; it holds only an HTTP client and the endpoint configuration.
type Engine struct {
	client     *http.Client
	endpoints  Endpoints
	refreshing *livestore.Table[string, *refreshCall]
}

type refreshCall struct {
	done chan struct{}
	res  *Tokens
	err  error
}

// NewEngine builds an OAuth client that follows the gateway's proxy settings.
func NewEngine(ctx context.Context, endpoints Endpoints, live *livestore.Store) (*Engine, error) {
	if live == nil {
		return nil, livestore.ErrNoLiveStore
	}
	calls, err := live.NewTable[string, *refreshCall](ctx, "auth_provider_refresh_calls", livestore.HoldsHandles())
	if err != nil {
		return nil, err
	}
	return &Engine{
		client:     &http.Client{Timeout: tokenTimeout, Transport: network.DefaultTransport(network.ClientPurposeAPI)},
		endpoints:  endpoints,
		refreshing: calls,
	}, nil
}

func (e *Engine) endpoint(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

func randomToken(bytes int) string {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ParsePaste accepts everything an operator can copy back from the validation
// page: dario's "code#state" form, a bare code, or the full redirect URL from
// the browser address bar (Claude's platform.claude.com copy page and Codex's
// loopback callback both put code and state in the URL). A bare code is still
// exchangeable because PKCE and state are checked against the pending request.
func ParsePaste(input string) (code, state string) {
	value := strings.TrimSpace(input)
	if parsed, err := url.Parse(value); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		query := parsed.Query()
		code = strings.TrimSpace(query.Get("code"))
		state = strings.TrimSpace(query.Get("state"))
		if code == "" && parsed.Fragment != "" {
			// The copy page can also put "code#state" in the fragment.
			code, state = splitPaste(parsed.Fragment)
		}
		// The authorize URL carries code=true as an instruction to render the
		// code on the page; it is never the code itself.
		if code == "true" {
			return "", ""
		}
		if code != "" {
			return code, state
		}
	}
	return splitPaste(value)
}

func splitPaste(value string) (code, state string) {
	if i := strings.IndexByte(value, '#'); i >= 0 {
		return strings.TrimSpace(value[:i]), strings.TrimSpace(value[i+1:])
	}
	return strings.TrimSpace(value), ""
}

// queryPair is one key/value in the order dario's URLSearchParams emits it.
// Go's url.Values.Encode sorts keys, which changes the literal request even
// though the meaning is the same, so the authorization URL and token forms are
// built in dario's order explicitly.
type queryPair struct{ key, value string }

func encodeOrdered(pairs ...queryPair) string {
	var b strings.Builder
	for i, pair := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(pair.key))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(pair.value))
	}
	return b.String()
}

func (e *Engine) postForm(ctx context.Context, target string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return e.doJSON(ctx, req, out)
}

// postFormOrdered sends a form whose fields keep dario's wire order.
func (e *Engine) postFormOrdered(ctx context.Context, target string, form string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return e.doJSON(ctx, req, out)
}

func (e *Engine) postJSON(ctx context.Context, target string, body any, out any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(encoded)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", "axios/1.15.2")
	return e.doJSON(ctx, req, out)
}

// getJSON reads a control-plane document with the OAuth bearer. Dario's
// profile lookup also sends the OAuth beta, so callers can pass extra headers.
func (e *Engine) getJSON(ctx context.Context, target, token string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return e.doJSON(ctx, req, out)
}

// oauthHTTPError carries the status and a bounded body so a refresh can tell a
// dead refresh token (401/403/invalid_grant) from a transient failure.
type oauthHTTPError struct {
	status int
	body   string
}

func (e *oauthHTTPError) Error() string {
	return fmt.Sprintf("authorization server answered HTTP %d", e.status)
}

// isTerminalRefreshFailure matches dario: a 401, a 403 or an invalid_grant
// body means the refresh token is revoked or already rotated out.
func isTerminalRefreshFailure(err error) bool {
	var httpErr *oauthHTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	return httpErr.status == http.StatusUnauthorized || httpErr.status == http.StatusForbidden ||
		strings.Contains(strings.ToLower(httpErr.body), "invalid_grant")
}

func (e *Engine) doJSON(ctx context.Context, req *http.Request, out any) error {
	resp, err := e.client.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach authorization server: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthBodyBytes))
	if err != nil {
		return fmt.Errorf("could not read authorization server response: %w", err)
	}
	// An OAuth error body is reported by code, never by echoing its raw text:
	// dario redacts token-shaped values before an error reaches an operator.
	var probe struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if json.Unmarshal(body, &probe) == nil && probe.Error != "" {
		if probe.ErrorDescription != "" {
			return &oauthHTTPError{status: resp.StatusCode, body: probe.Error + ": " + probe.ErrorDescription}
		}
		return &oauthHTTPError{status: resp.StatusCode, body: probe.Error}
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &oauthHTTPError{status: resp.StatusCode, body: string(body)}
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("could not parse authorization server response: %w", err)
		}
	}
	return nil
}

// Refresh serialises refreshes for one refresh token. Anthropic rotates its
// refresh token on every use, so two concurrent refreshes would log the account
// out. The singleflight is keyed by the token rather than by account so a peer
// that still holds the old token shares the in-flight exchange.
func (e *Engine) Refresh(ctx context.Context, kind Kind, refreshToken string) (*Tokens, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return nil, errors.New("refresh token is required")
	}
	key := string(kind) + ":" + refreshToken
	if call, ok := e.refreshing.Get(key); ok {
		return awaitRefresh(ctx, call)
	}
	call := &refreshCall{done: make(chan struct{})}
	if stored := e.refreshing.PutIfAbsent(key, call, 0); !stored {
		if existing, ok := e.refreshing.Get(key); ok {
			return awaitRefresh(ctx, existing)
		}
	}
	defer func() {
		e.refreshing.Delete(key)
		close(call.done)
	}()
	call.res, call.err = e.refreshOnce(ctx, kind, refreshToken)
	return call.res, call.err
}

func awaitRefresh(ctx context.Context, call *refreshCall) (*Tokens, error) {
	select {
	case <-call.done:
		return call.res, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) refreshOnce(ctx context.Context, kind Kind, refreshToken string) (*Tokens, error) {
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenTimeout)
	defer cancel()
	if kind == KindClaude {
		return e.refreshClaude(refreshCtx, refreshToken)
	}
	return e.refreshCodex(refreshCtx, refreshToken)
}
