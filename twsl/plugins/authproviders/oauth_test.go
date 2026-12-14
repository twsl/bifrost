package authproviders

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/framework/livestore"
)

func TestParsePaste(t *testing.T) {
	code, state := ParsePaste(" abc#def ")
	if code != "abc" || state != "def" {
		t.Fatalf("ParsePaste = %q, %q", code, state)
	}
	code, state = ParsePaste("bare")
	if code != "bare" || state != "" {
		t.Fatalf("bare paste = %q, %q", code, state)
	}
}

func TestParsePasteAcceptsValidationURL(t *testing.T) {
	for _, tc := range []struct {
		input, code, state string
	}{
		{"https://platform.claude.com/oauth/code/callback?code=abc123&state=st-1", "abc123", "st-1"},
		{"http://localhost:1455/auth/callback?code=abc123&state=st-1", "abc123", "st-1"},
		{"https://platform.claude.com/oauth/code/callback?code=a%23b&state=s%2F1", "a#b", "s/1"},
		{"https://claude.ai/oauth/authorize?code=true&client_id=x", "", ""},
		{"abc123#st-1", "abc123", "st-1"},
		{"  abc123  ", "abc123", ""},
	} {
		code, state := ParsePaste(tc.input)
		if code != tc.code || state != tc.state {
			t.Errorf("ParsePaste(%q) = %q, %q; want %q, %q", tc.input, code, state, tc.code, tc.state)
		}
	}
}

func TestAuthorizeURLWireOrderMatchesDario(t *testing.T) {
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	engine, err := NewEngine(context.Background(), DefaultEndpoints(), live)
	if err != nil {
		t.Fatal(err)
	}
	_, claude, err := engine.StartClaude(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantClaude := strings.Join([]string{
		"code=true",
		"client_id=" + url.QueryEscape(claudeClientID),
		"response_type=code",
		"redirect_uri=" + url.QueryEscape(claudeRedirectURI),
		"scope=" + url.QueryEscape(claudeScopes),
		"code_challenge=" + url.QueryEscape(pkceChallenge("verifier")),
		"code_challenge_method=S256",
		"state=" + url.QueryEscape(claude.State),
	}, "&")
	parsed, _ := url.Parse(claude.AuthorizeURL)
	gotKeys := strings.Split(parsed.RawQuery, "&")
	wantKeys := strings.Split(wantClaude, "&")
	// The challenge value differs per run; compare only the key order.
	for i := range gotKeys {
		gotKeys[i] = strings.SplitN(gotKeys[i], "=", 2)[0]
		wantKeys[i] = strings.SplitN(wantKeys[i], "=", 2)[0]
	}
	if strings.Join(gotKeys, "&") != strings.Join(wantKeys, "&") {
		t.Fatalf("claude authorize order = %v, want %v", gotKeys, wantKeys)
	}

	_, codex, err := engine.StartCodex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ = url.Parse(codex.AuthorizeURL)
	gotKeys = strings.Split(parsed.RawQuery, "&")
	for i := range gotKeys {
		gotKeys[i] = strings.SplitN(gotKeys[i], "=", 2)[0]
	}
	want := []string{"response_type", "client_id", "redirect_uri", "scope", "code_challenge", "code_challenge_method", "state"}
	if strings.Join(gotKeys, "&") != strings.Join(want, "&") {
		t.Fatalf("codex authorize order = %v, want %v", gotKeys, want)
	}
}

func TestRefreshFormWireOrderMatchesDario(t *testing.T) {
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		_, _ = w.Write([]byte(`{"access_token":"fresh","refresh_token":"rt2","expires_in":3600}`))
	}))
	defer server.Close()
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	engine, err := NewEngine(context.Background(), Endpoints{
		ClaudeTokenURL: server.URL + "/token",
		CodexTokenURL:  server.URL + "/token",
	}, live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Refresh(context.Background(), KindClaude, "rt1"); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Refresh(context.Background(), KindCodex, "rt1"); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("token endpoint calls = %d, want 2", len(bodies))
	}
	wantClaude := encodeOrdered(queryPair{"grant_type", "refresh_token"}, queryPair{"refresh_token", "rt1"}, queryPair{"client_id", claudeClientID})
	if bodies[0] != wantClaude {
		t.Fatalf("claude refresh body = %q, want %q", bodies[0], wantClaude)
	}
	wantCodex := encodeOrdered(queryPair{"grant_type", "refresh_token"}, queryPair{"refresh_token", "rt1"}, queryPair{"client_id", codexClientID})
	if bodies[1] != wantCodex {
		t.Fatalf("codex refresh body = %q, want %q", bodies[1], wantCodex)
	}
}

func TestTokensIsExpiring(t *testing.T) {
	if (&Tokens{}).IsExpiring() == false {
		t.Fatal("a token with no expiry must be expiring")
	}
	if (&Tokens{AccessToken: "a", ExpiresAt: time.Now().Add(time.Hour)}).IsExpiring() {
		t.Fatal("a fresh token must not be expiring")
	}
	if (&Tokens{AccessToken: "a", ExpiresAt: time.Now().Add(time.Minute)}).IsExpiring() == false {
		t.Fatal("a token inside the refresh margin must be expiring")
	}
}

func TestClaudeManualFlow(t *testing.T) {
	var exchangeBody map[string]any
	var refreshValues url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("token method = %s", r.Method)
		}
		if r.Header.Get("Content-Type") == "application/json" && r.Header.Get("User-Agent") != "axios/1.15.2" {
			t.Errorf("token user-agent = %q", r.Header.Get("User-Agent"))
		}
		if r.Header.Get("Content-Type") == "application/x-www-form-urlencoded" {
			_ = r.ParseForm()
			refreshValues = r.PostForm
			_, _ = w.Write([]byte(`{"access_token":"fresh","refresh_token":"rt2","expires_in":3600}`))
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&exchangeBody)
		_, _ = w.Write([]byte(`{"access_token":"first","refresh_token":"rt1","expires_in":3600}`))
	})
	mux.HandleFunc("/api/oauth/profile", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer first" && r.Header.Get("Authorization") != "Bearer fresh" {
			t.Errorf("profile authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"account":{"uuid":"acct","email":"a@example.com"},"organization":{"uuid":"org"}}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	engine, err := NewEngine(context.Background(), Endpoints{
		ClaudeAuthorizeURL: "https://claude.ai/oauth/authorize",
		ClaudeTokenURL:     server.URL + "/v1/oauth/token",
		ClaudeProfileURL:   server.URL + "/api/oauth/profile",
	}, live)
	if err != nil {
		t.Fatal(err)
	}
	pending, started, err := engine.StartClaude(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(started.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if q.Get("code") != "true" || q.Get("client_id") != claudeClientID || q.Get("redirect_uri") != claudeRedirectURI {
		t.Fatalf("authorize params = %v", q)
	}
	if q.Get("state") != pending.State || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("PKCE params = %v", q)
	}
	if len(q.Get("scope")) < 40 || !strings.Contains(q.Get("scope"), "org:create_api_key") {
		t.Fatalf("scope = %q", q.Get("scope"))
	}

	tokens, err := engine.CompleteClaude(context.Background(), pending, "the-code#"+pending.State)
	if err != nil {
		t.Fatal(err)
	}
	if tokens.AccessToken != "first" || tokens.Email != "a@example.com" || tokens.AccountID != "acct" || tokens.OrganizationID != "org" {
		t.Fatalf("tokens = %+v", tokens)
	}
	if exchangeBody["code"] != "the-code" || exchangeBody["code_verifier"] != pending.CodeVerifier || exchangeBody["state"] != pending.State {
		t.Fatalf("exchange body = %v", exchangeBody)
	}

	if _, err := engine.CompleteClaude(context.Background(), pending, "other#wrong-state"); err == nil {
		t.Fatal("a mismatched state must be refused")
	}

	refreshed, err := engine.Refresh(context.Background(), KindClaude, tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.AccessToken != "fresh" || refreshed.RefreshToken != "rt2" {
		t.Fatalf("refreshed = %+v", refreshed)
	}
	// Dario's Claude refresh carries only the grant, token and client id —
	// no scope, and the params arrive in that order.
	if refreshValues.Get("grant_type") != "refresh_token" || refreshValues.Get("scope") != "" ||
		refreshValues.Get("refresh_token") != "rt1" || refreshValues.Get("client_id") != claudeClientID {
		t.Fatalf("refresh form = %v", refreshValues)
	}
}

func TestCodexDarioAuthorizationCodeFlow(t *testing.T) {
	tokenEndpointCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		tokenEndpointCalls++
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		form := r.PostForm
		if tokenEndpointCalls == 1 && form.Get("redirect_uri") != codexRedirectURI {
			t.Errorf("redirect uri = %q, want %q", form.Get("redirect_uri"), codexRedirectURI)
		}
		if tokenEndpointCalls == 1 {
			if form.Get("grant_type") != "authorization_code" || form.Get("code") != "the-code" ||
				form.Get("code_verifier") == "" || form.Get("scope") != "" {
				t.Errorf("exchange form = %v", form)
			}
		} else if form.Get("grant_type") != "refresh_token" || form.Get("scope") != "" {
			t.Errorf("refresh form = %v", form)
		}
		claims := struct {
			Email string `json:"email"`
			Auth  struct {
				AccountID string `json:"chatgpt_account_id"`
				Plan      string `json:"chatgpt_plan_type"`
			} `json:"https://api.openai.com/auth"`
		}{Email: "user@example.com"}
		claims.Auth.AccountID, claims.Auth.Plan = "acct", "plus"
		raw, _ := json.Marshal(claims)
		idToken := base64.RawURLEncoding.EncodeToString([]byte("header")) + "." + base64.RawURLEncoding.EncodeToString(raw)
		_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","id_token":"` + idToken + `","expires_in":3600}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	engine, err := NewEngine(context.Background(), Endpoints{
		CodexAuthorizeURL: "https://auth.openai.com/oauth/authorize",
		CodexTokenURL:     server.URL + "/oauth/token",
	}, live)
	if err != nil {
		t.Fatal(err)
	}
	pending, started, err := engine.StartCodex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if started.Flow != FlowCode {
		t.Fatalf("flow = %s, want code", started.Flow)
	}
	parsed, err := url.Parse(started.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if q.Get("client_id") != codexClientID || q.Get("redirect_uri") != codexRedirectURI ||
		q.Get("scope") != codexScope || q.Get("state") != pending.State ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("authorize params = %v", q)
	}
	if _, ok := q["prompt"]; ok {
		t.Fatal("dario's Codex authorize URL has no prompt parameter")
	}

	tokens, err := engine.CompleteCodex(context.Background(), pending, "the-code#"+pending.State)
	if err != nil {
		t.Fatal(err)
	}
	if tokens.AccessToken != "access" || tokens.Email != "user@example.com" || tokens.AccountID != "acct" || tokens.Plan != "plus" {
		t.Fatalf("tokens = %+v", tokens)
	}
	if _, err := engine.CompleteCodex(context.Background(), pending, "other#wrong-state"); err == nil {
		t.Fatal("a mismatched state must be refused")
	}

	refreshed, err := engine.Refresh(context.Background(), KindCodex, tokens.RefreshToken)
	if err != nil || refreshed.AccessToken != "access" {
		t.Fatalf("refresh = %+v, %v", refreshed, err)
	}
}

func TestClaudeRefreshRetriesAndStopsOnDeadToken(t *testing.T) {
	attempts := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	engine, err := NewEngine(context.Background(), Endpoints{
		ClaudeTokenURL: server.URL + "/v1/oauth/token",
	}, live)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := engine.Refresh(ctx, KindClaude, "rt-dead"); err == nil {
		t.Fatal("a dead refresh token must fail")
	}
	if attempts != 1 {
		t.Fatalf("terminal attempts = %d, want 1 (no doomed retries)", attempts)
	}
	if !isTerminalRefreshFailure(errors.New("wrapped: HTTP 400")) && !isTerminalRefreshFailure(&oauthHTTPError{status: 400, body: "invalid_grant"}) {
		t.Fatal("invalid_grant must be terminal")
	}
}
