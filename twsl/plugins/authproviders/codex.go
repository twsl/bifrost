package authproviders

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// Dario's codex-oauth.ts uses the Codex CLI's public registration and its
	// loopback redirect URI. No callback server is needed here: dario's manual
	// paste flow is the primary path, so the browser shows the code in its
	// address bar and the operator copies it back.
	codexClientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	codexRedirectURI = "http://localhost:1455/auth/callback"
	codexScope       = "openid profile email offline_access"
)

// StartCodex begins dario's Codex authorization-code flow with PKCE.
func (e *Engine) StartCodex(ctx context.Context) (*Pending, *Start, error) {
	state, verifier := randomToken(32), randomToken(32)
	if state == "" || verifier == "" {
		return nil, nil, errors.New("could not generate PKCE parameters")
	}
	pending := &Pending{
		State:        state,
		CodeVerifier: verifier,
		Kind:         KindCodex,
		RedirectURI:  codexRedirectURI,
		ExpiresAt:    time.Now().Add(stateTTL).UTC(),
	}
	// Dario's buildCodexAuthorizeUrl sets these seven parameters, in this order.
	query := encodeOrdered(
		queryPair{"response_type", "code"},
		queryPair{"client_id", codexClientID},
		queryPair{"redirect_uri", codexRedirectURI},
		queryPair{"scope", codexScope},
		queryPair{"code_challenge", pkceChallenge(verifier)},
		queryPair{"code_challenge_method", "S256"},
		queryPair{"state", state},
	)
	authorizeURL := e.endpoint(e.endpoints.CodexAuthorizeURL, DefaultEndpoints().CodexAuthorizeURL) + "?" + query
	return pending, &Start{
		Kind:         KindCodex,
		Provider:     KindCodex.Provider(),
		Flow:         FlowCode,
		State:        state,
		AuthorizeURL: authorizeURL,
	}, nil
}

// CompleteCodex exchanges a pasted code for tokens. The paste is the bare code
// or "code#state" from the browser's address bar; a state, when present, must
// match the pending request.
func (e *Engine) CompleteCodex(ctx context.Context, pending *Pending, paste string) (*Tokens, error) {
	if pending == nil || pending.Kind != KindCodex {
		return nil, errors.New("no Codex sign-in is pending")
	}
	if time.Now().After(pending.ExpiresAt) {
		return nil, ErrExpired
	}
	code, state := ParsePaste(paste)
	if code == "" {
		return nil, errors.New("authorization code is required")
	}
	if state != "" && state != pending.State {
		return nil, errors.New("authorization state does not match this sign-in")
	}
	tokens, err := e.exchangeCodex(ctx, code, pending.CodeVerifier, pending.RedirectURI)
	if err != nil {
		return nil, fmt.Errorf("Codex rejected the sign-in: %w", err)
	}
	return tokens, nil
}

// exchangeCodex is dario's exchangeCodexAuthorizationCode with a caller-
// supplied redirect, so the same exchange serves the documented loopback URI.
func (e *Engine) exchangeCodex(ctx context.Context, code, verifier, redirectURI string) (*Tokens, error) {
	// Dario's exchangeCodexAuthorizationCode field order.
	form := encodeOrdered(
		queryPair{"grant_type", "authorization_code"},
		queryPair{"client_id", codexClientID},
		queryPair{"code", code},
		queryPair{"code_verifier", verifier},
		queryPair{"redirect_uri", redirectURI},
	)
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	tokenURL := e.endpoint(e.endpoints.CodexTokenURL, DefaultEndpoints().CodexTokenURL)
	if err := e.postFormOrdered(ctx, tokenURL, form, &response); err != nil {
		return nil, err
	}
	return parseCodexTokens(&response)
}

// parseCodexTokens applies dario's strict shape check: both tokens must be
// present and the lifetime positive; the ID token is optional identity data.
func parseCodexTokens(response *struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}) (*Tokens, error) {
	if response.AccessToken == "" || response.RefreshToken == "" || response.ExpiresIn <= 0 {
		return nil, errors.New("Codex token response missing required fields")
	}
	tokens := &Tokens{
		AccessToken:  response.AccessToken,
		RefreshToken: response.RefreshToken,
		IDToken:      response.IDToken,
		ExpiresAt:    time.Now().Add(time.Duration(response.ExpiresIn) * time.Second).UTC(),
		Scopes:       strings.Fields(codexScope),
	}
	if claims := parseIDToken(response.IDToken); claims != nil {
		tokens.Email = claims.email
		tokens.AccountID = claims.accountID
		tokens.Plan = claims.plan
	}
	return tokens, nil
}

func (e *Engine) refreshCodex(ctx context.Context, refreshToken string) (*Tokens, error) {
	// Dario sends exactly these three fields, in this order: no scope.
	form := encodeOrdered(
		queryPair{"grant_type", "refresh_token"},
		queryPair{"refresh_token", refreshToken},
		queryPair{"client_id", codexClientID},
	)
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	tokenURL := e.endpoint(e.endpoints.CodexTokenURL, DefaultEndpoints().CodexTokenURL)
	if err := e.postFormOrdered(ctx, tokenURL, form, &response); err != nil {
		return nil, err
	}
	return parseCodexTokens(&response)
}

type idClaims struct {
	email     string
	accountID string
	plan      string
}

// parseIDToken reads the identity claims Codex puts in its ID token. The token
// is never used for authentication here, so signature verification is not
// needed, matching dario's claim parsing.
func parseIDToken(token string) *idClaims {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims struct {
		Email            string `json:"email"`
		ChatgptAccountID string `json:"chatgpt_account_id"`
		Auth             struct {
			AccountID string `json:"chatgpt_account_id"`
			PlanType  string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(decoded, &claims) != nil {
		return nil
	}
	out := &idClaims{email: claims.Email, plan: claims.Auth.PlanType}
	out.accountID = claims.Auth.AccountID
	if out.accountID == "" {
		out.accountID = claims.ChatgptAccountID
	}
	return out
}
