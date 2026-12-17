package authproviders

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/livestore"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
)

// PluginName is the compiled-in plugin's name in config.json and the plugins API.
const PluginName = "auth-providers"

// Headers a client can send to pick an account and a subscription kind. The
// account header wins; without it the first enabled account for the requested
// kind serves the request.
const (
	AccountHeader = "x-bf-auth-account"
	KindHeader    = "x-bf-auth-kind"
)

// MarkerPrefix prefixes the value of a provider key created by signing in with
// a subscription. The rest of the value is the account ID, so the key stays a
// reference to the server-side account (which holds the rotating tokens)
// instead of carrying a token that expires within hours. The plugin resolves
// the reference when the key is pinned by ID or name, or when every enabled
// key of the provider is such a reference to one account.
const MarkerPrefix = "twsl-auth:"

// MarkerValue returns the provider-key value that references an account.
func MarkerValue(accountID string) string { return MarkerPrefix + accountID }

// MarkerAccountID reads the account a provider-key value references.
func MarkerAccountID(value string) (string, bool) {
	id := strings.TrimSpace(strings.TrimPrefix(value, MarkerPrefix))
	if value == MarkerPrefix+id && id != "" {
		return id, true
	}
	return "", false
}

// accountKey is the small context handle the HTTP pre-hook passes to PreLLMHook.
const accountKey schemas.BifrostContextKey = "twsl-auth-account-id"

// Config lets an operator point a subscription at a different provider entry,
// for example a custom provider whose base URL is the Codex backend.
type Config struct {
	ClaudeProvider string `json:"claude_provider,omitempty"`
	CodexProvider  string `json:"codex_provider,omitempty"`
}

func (c *Config) claudeProvider() schemas.ModelProvider {
	if c != nil && strings.TrimSpace(c.ClaudeProvider) != "" {
		return schemas.ModelProvider(c.ClaudeProvider)
	}
	return schemas.Anthropic
}

func (c *Config) codexProvider() schemas.ModelProvider {
	if c != nil && strings.TrimSpace(c.CodexProvider) != "" {
		return schemas.ModelProvider(c.CodexProvider)
	}
	return schemas.OpenAI
}

// Plugin injects managed subscription credentials into inference requests. It
// holds only long-lived handles: accounts are read from a live-store table that
// boot fills from the config store, and tokens are refreshed on demand.
type Plugin struct {
	config    *Config
	logger    schemas.Logger
	store     configstore.ConfigStore
	live      *livestore.Store
	accounts  *livestore.Table[string, *tables.TableAuthAccount]
	snapshot  *livestore.Table[string, []*tables.TableAuthAccount]
	cooldowns *livestore.Table[string, time.Time]
	engine    *Engine
}

var (
	_ schemas.BasePlugin          = (*Plugin)(nil)
	_ schemas.LLMPlugin           = (*Plugin)(nil)
	_ schemas.HTTPTransportPlugin = (*Plugin)(nil)
)

// Init builds the plugin. The config store and live store are required: the
// former owns the credentials, the latter is where this process keeps them.
func Init(ctx context.Context, config *Config, logger schemas.Logger, store configstore.ConfigStore, live *livestore.Store, engine *Engine) (*Plugin, error) {
	if logger == nil {
		return nil, fmt.Errorf("%s plugin: logger is required", PluginName)
	}
	if store == nil {
		return nil, fmt.Errorf("%s plugin: config store is required", PluginName)
	}
	if live == nil {
		return nil, livestore.ErrNoLiveStore
	}
	if config == nil {
		config = &Config{}
	}
	if engine == nil {
		var err error
		engine, err = NewEngine(ctx, DefaultEndpoints(), live)
		if err != nil {
			return nil, fmt.Errorf("%s plugin: refresh table: %w", PluginName, err)
		}
	}
	accounts, err := live.NewTable[string, *tables.TableAuthAccount](ctx, "auth_provider_accounts")
	if err != nil {
		return nil, fmt.Errorf("%s plugin: accounts table: %w", PluginName, err)
	}
	snapshot, err := live.NewTable[string, []*tables.TableAuthAccount](ctx, "auth_provider_snapshot")
	if err != nil {
		return nil, fmt.Errorf("%s plugin: snapshot table: %w", PluginName, err)
	}
	cooldowns, err := live.NewTable[string, time.Time](ctx, "auth_provider_refresh_cooldowns")
	if err != nil {
		return nil, fmt.Errorf("%s plugin: cooldown table: %w", PluginName, err)
	}
	p := &Plugin{
		config:    config,
		logger:    logger,
		store:     store,
		live:      live,
		accounts:  accounts,
		snapshot:  snapshot,
		cooldowns: cooldowns,
		engine:    engine,
	}
	if err := p.Reload(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// Reload re-reads every account from the config store and publishes a fresh
// snapshot into the live table. Deleted accounts disappear from memory too.
func (p *Plugin) Reload(ctx context.Context) error {
	rows, err := editionstore.ListAuthAccounts(ctx, p.store)
	if err != nil {
		return fmt.Errorf("%s plugin: read accounts: %w", PluginName, err)
	}
	snapshot := make([]*tables.TableAuthAccount, 0, len(rows))
	for i := range rows {
		account := rows[i]
		p.accounts.Put(account.ID, &account)
		snapshot = append(snapshot, &account)
	}
	p.snapshot.Put(allKey, snapshot)
	return nil
}

// allKey holds this process's ordered account snapshot. A request with an
// explicit account id is one table load; one without only scans this slice.
const allKey = "*"

// GetName implements schemas.BasePlugin.
func (p *Plugin) GetName() string { return PluginName }

// Cleanup implements schemas.BasePlugin. The plugin holds no background work.
func (p *Plugin) Cleanup() error { return nil }

// HTTPTransportPreAuthHook is a no-op: credentials are supplied after the
// transport has authenticated the caller, not before.
func (p *Plugin) HTTPTransportPreAuthHook(_ *schemas.BifrostContext, _ *schemas.HTTPRequest) (*schemas.HTTPResponse, error) {
	return nil, nil
}

// HTTPTransportPreHook copies the optional account selector from the request
// into the BifrostContext. It never rejects a request: inference without a
// selector keeps using registered provider keys.
func (p *Plugin) HTTPTransportPreHook(ctx *schemas.BifrostContext, req *schemas.HTTPRequest) (*schemas.HTTPResponse, error) {
	if ctx == nil || req == nil {
		return nil, nil
	}
	if id := strings.TrimSpace(req.CaseInsensitiveHeaderLookup(AccountHeader)); id != "" {
		ctx.SetValue(accountKey, id)
	}
	if kind, ok := ParseKind(req.CaseInsensitiveHeaderLookup(KindHeader)); ok {
		ctx.SetValue(kindKey, kind)
	}
	return nil, nil
}

const kindKey schemas.BifrostContextKey = "twsl-auth-kind"

// HTTPTransportPostHook is a no-op.
func (p *Plugin) HTTPTransportPostHook(_ *schemas.BifrostContext, _ *schemas.HTTPRequest, _ *schemas.HTTPResponse) error {
	return nil
}

// HTTPTransportResponseHeadersHook leaves response headers unchanged.
func (p *Plugin) HTTPTransportResponseHeadersHook(_ *schemas.BifrostContext, _ *schemas.HTTPRequest, _ *schemas.HTTPResponseMetadata) error {
	return nil
}

// HTTPTransportStreamChunkHook passes every chunk through unchanged.
func (p *Plugin) HTTPTransportStreamChunkHook(_ *schemas.BifrostContext, _ *schemas.HTTPRequest, chunk *schemas.BifrostStreamChunk) (*schemas.BifrostStreamChunk, error) {
	return chunk, nil
}

// PreRequestHook routes a request that named an authorization kind to that
// subscription's provider, unless the caller pinned a provider explicitly.
func (p *Plugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	if ctx == nil || req == nil {
		return nil
	}
	kind, _ := ctx.Value(kindKey).(Kind)
	if kind == "" {
		if id, _ := ctx.Value(accountKey).(string); id != "" {
			if account, ok := p.accounts.Get(id); ok {
				kind = Kind(account.Kind)
			}
		}
	}
	if kind == "" {
		return nil
	}
	provider, model, _ := req.GetRequestFields()
	// An explicit kind header is an instruction to use that subscription, so it
	// overrides a provider the caller may have left at a stale value. Otherwise
	// a caller that pinned a different provider keeps it.
	if _, forced := ctx.Value(kindKey).(Kind); !forced {
		if provider != "" && provider != schemas.ModelProvider(kind.Provider()) && !isDefaultProvider(provider) {
			return nil
		}
	}
	target := p.config.claudeProvider()
	if kind == KindCodex {
		target = p.config.codexProvider()
	}
	req.SetProvider(target)
	_ = model
	return nil
}

func isDefaultProvider(provider schemas.ModelProvider) bool {
	return provider == "" || provider == "auto"
}

// PreLLMHook resolves the account, refreshes its token when needed and puts
// the credential where the anthropic and openai providers read it.
func (p *Plugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	if ctx == nil || req == nil {
		return req, nil, nil
	}
	account := p.selectAccount(ctx, req)
	if account == nil {
		return req, nil, nil
	}
	tokens, err := p.resolve(ctx, account)
	if err != nil {
		return nil, &schemas.LLMPluginShortCircuit{Error: authError(err)}, nil
	}
	if account.Kind == string(KindClaude) {
		p.injectClaude(ctx, tokens.AccessToken, account.SessionID)
	} else {
		ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{
			Name:  account.Name,
			Value: *schemas.NewSecretVar(tokens.AccessToken),
		})
	}
	return req, nil, nil
}

// PostLLMHook leaves responses untouched. A rejected credential is left to the
// provider's own error path; the next request refreshes before reusing it.
func (p *Plugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// selectAccount resolves the subscription a request uses, in order: an
// explicit account header, an explicit kind header, the provider key the
// caller pinned (x-bf-api-key-id / x-bf-api-key-name) when that key is a
// subscription reference, and finally a provider whose every enabled key is a
// reference to one account — the shape the key form's sign-in creates. A pin
// to an ordinary API key, or a mixed key pool with no pin, never hijacks the
// request onto a subscription.
func (p *Plugin) selectAccount(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) *tables.TableAuthAccount {
	provider, _, _ := req.GetRequestFields()
	if id, _ := ctx.Value(accountKey).(string); id != "" {
		if account, ok := p.accounts.Get(id); ok && account.Enabled {
			return account
		}
		return nil
	}
	if kind, _ := ctx.Value(kindKey).(Kind); kind != "" {
		for _, account := range p.accountsSnapshot() {
			if account.Enabled && account.Kind == string(kind) {
				return account
			}
		}
		return nil
	}
	if account, handled := p.pinnedAccount(ctx, provider); handled {
		return account
	}
	return p.onlyKeyAccount(provider)
}

// pinnedAccount reports whether the caller pinned a provider key, and the
// account that key references when it is a subscription key. A pin the live
// store cannot resolve (no config store, or a key since deleted) is handled
// with no account: the pin named a credential, and substituting a
// subscription for it would bill the wrong account silently.
func (p *Plugin) pinnedAccount(ctx *schemas.BifrostContext, provider schemas.ModelProvider) (*tables.TableAuthAccount, bool) {
	pinID, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string)
	pinName, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyName).(string)
	pinID, pinName = strings.TrimSpace(pinID), strings.TrimSpace(pinName)
	if pinID == "" && pinName == "" {
		return nil, false
	}
	if p.live == nil {
		return nil, true
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(provider))
	if !ok || keys == nil {
		return nil, true
	}
	for _, key := range *keys {
		if pinID != "" && pinID != key.ID {
			continue
		}
		if pinID == "" && pinName != key.Name {
			continue
		}
		if accountID, isMarker := MarkerAccountID(key.Value.GetValue()); isMarker {
			if account, found := p.accounts.Get(accountID); found && account.Enabled {
				return account, true
			}
		}
		return nil, true
	}
	return nil, true
}

// onlyKeyAccount returns the account every enabled key of the provider
// references, when there is at least one such key and they all reference the
// same enabled account. This is the shape the key form's sign-in creates, so
// a provider whose only credential is a subscription needs no pin header.
func (p *Plugin) onlyKeyAccount(provider schemas.ModelProvider) *tables.TableAuthAccount {
	if p.live == nil || provider == "" {
		return nil
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(provider))
	if !ok || keys == nil {
		return nil
	}
	accountID := ""
	for _, key := range *keys {
		if key.Enabled != nil && !*key.Enabled {
			continue
		}
		id, isMarker := MarkerAccountID(key.Value.GetValue())
		if !isMarker {
			return nil
		}
		if accountID == "" {
			accountID = id
		} else if accountID != id {
			return nil
		}
	}
	if accountID == "" {
		return nil
	}
	if account, found := p.accounts.Get(accountID); found && account.Enabled {
		return account
	}
	return nil
}

// accountsSnapshot returns the snapshot Reload published. Looking up an
// account by id and scanning the snapshot are both in-memory table loads; a
// config-store read happens only when boot or a management write reloads.
func (p *Plugin) accountsSnapshot() []*tables.TableAuthAccount {
	snapshot, _ := p.snapshot.Get(allKey)
	return snapshot
}

func (p *Plugin) resolve(ctx context.Context, account *tables.TableAuthAccount) (*Tokens, error) {
	tokens := &Tokens{
		AccessToken:    account.AccessToken,
		RefreshToken:   account.RefreshToken,
		ExpiresAt:      account.ExpiresAt,
		Email:          account.Email,
		AccountID:      account.AccountID,
		OrganizationID: account.OrganizationID,
		Plan:           account.Plan,
	}
	if !tokens.IsExpiring() {
		return tokens, nil
	}
	// Dario serves the current token during the cooldown after a failed
	// refresh rather than retrying on every request.
	if until, ok := p.cooldowns.Get(account.ID); ok && time.Now().Before(until) {
		return tokens, nil
	}
	// The engine dedupes by refresh token, so concurrent requests that still
	// hold the same single-use token share one exchange.
	refreshed, err := p.refresh(ctx, account)
	if err != nil {
		p.cooldowns.Put(account.ID, time.Now().Add(refreshCooldown))
		// A refresh failure does not discard a token that may still work:
		// dario keeps serving it and reports the failure out of band.
		return tokens, nil
	}
	p.cooldowns.Delete(account.ID)
	return refreshed, nil
}

func (p *Plugin) refresh(ctx context.Context, account *tables.TableAuthAccount) (*Tokens, error) {
	tokens, err := p.engine.Refresh(ctx, Kind(account.Kind), account.RefreshToken)
	if err != nil {
		_ = editionstore.UpdateAuthAccountTokens(ctx, p.store, account.ID, account.AccessToken, account.RefreshToken,
			account.ExpiresAt, "refresh_failed", truncate(err.Error(), 500))
		return nil, err
	}
	if err := editionstore.UpdateAuthAccountTokens(ctx, p.store, account.ID, tokens.AccessToken, tokens.RefreshToken,
		tokens.ExpiresAt, "ready", ""); err != nil {
		return nil, fmt.Errorf("save refreshed credential: %w", err)
	}
	updated := *account
	updated.AccessToken = tokens.AccessToken
	updated.RefreshToken = tokens.RefreshToken
	updated.ExpiresAt = tokens.ExpiresAt
	updated.Status = "ready"
	updated.LastError = ""
	updated.Email, updated.AccountID, updated.OrganizationID, updated.Plan = tokens.Email, tokens.AccountID, tokens.OrganizationID, tokens.Plan
	p.accounts.Put(account.ID, &updated)
	return tokens, nil
}

// injectClaude puts dario's OAuth bearer and Claude Code identity headers in
// the context. The anthropic provider sends a caller's Authorization when no
// key was selected, and merges the beta header into its computed value. The
// OAuth beta is always present: without it Anthropic rejects the bearer.
func (p *Plugin) injectClaude(ctx *schemas.BifrostContext, token, sessionID string) {
	headers := map[string][]string{}
	if existing, ok := ctx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string); ok {
		for k, values := range existing {
			headers[k] = append([]string(nil), values...)
		}
	}
	if sessionID == "" {
		sessionID = uuid.NewString()
	}
	headers["Authorization"] = []string{"Bearer " + token}
	headers["anthropic-beta"] = []string{"claude-code-20250219," + ClaudeOAuthBeta + ",interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05"}
	headers["anthropic-version"] = []string{"2023-06-01"}
	headers["anthropic-dangerous-direct-browser-access"] = []string{"true"}
	headers["x-app"] = []string{"cli"}
	headers["user-agent"] = []string{"claude-cli/2.1.321 (external, cli)"}
	headers["x-claude-code-session-id"] = []string{sessionID}
	headers["x-client-request-id"] = []string{uuid.NewString()}
	headers["accept"] = []string{"application/json"}
	headers["x-stainless-lang"] = []string{"js"}
	headers["x-stainless-runtime"] = []string{"node"}
	headers["x-stainless-timeout"] = []string{"600"}
	headers["x-stainless-retry-count"] = []string{"0"}
	headers["x-stainless-package-version"] = []string{"0.128.0"}
	headers["x-stainless-runtime-version"] = []string{"v26.12.1"}
	ctx.SetValue(schemas.BifrostContextKeyExtraHeaders, headers)
	ctx.SetValue(schemas.BifrostContextKeySkipKeySelection, true)
}

func authError(err error) *schemas.BifrostError {
	return &schemas.BifrostError{
		Type:           schemas.Ptr(string(schemas.ErrorTypeProviderAuthFailed)),
		StatusCode:     schemas.Ptr(401),
		IsBifrostError: true,
		Error:          &schemas.ErrorField{Message: err.Error()},
		AllowFallbacks: schemas.Ptr(false),
	}
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
