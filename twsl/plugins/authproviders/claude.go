package authproviders

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// Claude uses Claude Code's own client registration. Anthropic rotates this
	// value occasionally; these are the values dario and CLIProxyAPI ship.
	claudeClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	// The manual redirect makes Anthropic render the code for copy-and-paste.
	// A gateway cannot rely on a localhost callback on the browser's machine.
	claudeRedirectURI = "https://platform.claude.com/oauth/code/callback"
	claudeScopes      = "org:create_api_key user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
)

// StartClaude begins a PKCE authorization-code login. The returned URL is safe
// to open on any machine: Anthropic shows the code on a copy page instead of
// redirecting to a localhost callback.
func (e *Engine) StartClaude(ctx context.Context) (*Pending, *Start, error) {
	// Dario derives both from 32 random bytes: 43-character base64url state
	// (Anthropic rejects shorter states) and a 43-character PKCE verifier.
	state, verifier := randomToken(32), randomToken(32)
	if state == "" || verifier == "" {
		return nil, nil, errors.New("could not generate PKCE parameters")
	}
	pending := &Pending{
		State:        state,
		CodeVerifier: verifier,
		Kind:         KindClaude,
		RedirectURI:  claudeRedirectURI,
		ExpiresAt:    time.Now().Add(stateTTL).UTC(),
	}
	// Dario's buildManualAuthorizeUrl emits these parameters in this order.
	query := encodeOrdered(
		queryPair{"code", "true"},
		queryPair{"client_id", claudeClientID},
		queryPair{"response_type", "code"},
		queryPair{"redirect_uri", claudeRedirectURI},
		queryPair{"scope", claudeScopes},
		queryPair{"code_challenge", pkceChallenge(verifier)},
		queryPair{"code_challenge_method", "S256"},
		queryPair{"state", state},
	)
	authorizeURL := e.endpoint(e.endpoints.ClaudeAuthorizeURL, DefaultEndpoints().ClaudeAuthorizeURL) + "?" + query
	return pending, &Start{
		Kind:         KindClaude,
		Provider:     KindClaude.Provider(),
		Flow:         FlowCode,
		State:        state,
		AuthorizeURL: authorizeURL,
	}, nil
}

// CompleteClaude exchanges a pasted code for tokens. The paste is either the
// bare code or the "code#state" form Anthropic renders. When state is supplied
// it must match the pending request.
func (e *Engine) CompleteClaude(ctx context.Context, pending *Pending, paste string) (*Tokens, error) {
	if pending == nil || pending.Kind != KindClaude {
		return nil, errors.New("no Claude sign-in is pending")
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
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
		Account      struct {
			UUID         string `json:"uuid"`
			EmailAddress string `json:"email_address"`
		} `json:"account"`
		Organization struct {
			UUID string `json:"uuid"`
			Name string `json:"name"`
		} `json:"organization"`
	}
	body := struct {
		GrantType    string `json:"grant_type"`
		ClientID     string `json:"client_id"`
		Code         string `json:"code"`
		RedirectURI  string `json:"redirect_uri"`
		CodeVerifier string `json:"code_verifier"`
		State        string `json:"state"`
	}{
		GrantType:    "authorization_code",
		ClientID:     claudeClientID,
		Code:         code,
		RedirectURI:  pending.RedirectURI,
		CodeVerifier: pending.CodeVerifier,
		State:        pending.State,
	}
	tokenURL := e.endpoint(e.endpoints.ClaudeTokenURL, DefaultEndpoints().ClaudeTokenURL)
	if err := e.postJSON(ctx, tokenURL, body, &response); err != nil {
		return nil, fmt.Errorf("Claude rejected the sign-in: %w", err)
	}
	if response.AccessToken == "" || response.RefreshToken == "" {
		return nil, errors.New("Claude did not return a complete token set")
	}
	tokens := &Tokens{
		AccessToken:    response.AccessToken,
		RefreshToken:   response.RefreshToken,
		ExpiresAt:      time.Now().Add(time.Duration(response.ExpiresIn) * time.Second).UTC(),
		Email:          response.Account.EmailAddress,
		AccountID:      response.Account.UUID,
		OrganizationID: response.Organization.UUID,
		Scopes:         tokenScopes(response.Scope),
	}
	// The profile is only a display label; a failed lookup must not discard a
	// successful login.
	profileEmail, profileAccount, profileOrg := e.claudeProfile(ctx, response.AccessToken)
	if profileEmail != "" {
		tokens.Email = profileEmail
	}
	if profileAccount != "" {
		tokens.AccountID = profileAccount
	}
	if profileOrg != "" {
		tokens.OrganizationID = profileOrg
	}
	return tokens, nil
}

func (e *Engine) claudeProfile(ctx context.Context, accessToken string) (email, account, org string) {
	profileURL := e.endpoint(e.endpoints.ClaudeProfileURL, DefaultEndpoints().ClaudeProfileURL)
	var response struct {
		Account struct {
			UUID  string `json:"uuid"`
			Email string `json:"email"`
		} `json:"account"`
		Organization struct {
			UUID string `json:"uuid"`
		} `json:"organization"`
	}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	if err := e.getJSON(probeCtx, profileURL, accessToken, map[string]string{"anthropic-beta": ClaudeOAuthBeta}, &response); err != nil {
		return "", "", ""
	}
	return response.Account.Email, response.Account.UUID, response.Organization.UUID
}

func (e *Engine) refreshClaude(ctx context.Context, refreshToken string) (*Tokens, error) {
	// Dario's refresh body order: grant_type, refresh_token, client_id.
	form := encodeOrdered(
		queryPair{"grant_type", "refresh_token"},
		queryPair{"refresh_token", refreshToken},
		queryPair{"client_id", claudeClientID},
	)
	tokenURL := e.endpoint(e.endpoints.ClaudeTokenURL, DefaultEndpoints().ClaudeTokenURL)
	for attempt := 0; attempt < refreshAttempts; attempt++ {
		if attempt > 0 {
			// Dario sleeps 1000 * 2^attempt ms before retries two and three.
			delay := time.Duration(1<<attempt) * time.Second
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, claudeRefreshTimeout)
		var response struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
			Scope        string `json:"scope"`
		}
		err := e.postFormOrdered(attemptCtx, tokenURL, form, &response)
		cancel()
		if err != nil {
			// A 401/403 or invalid_grant is conclusive: the token is revoked or
			// already rotated out, so retrying would only burn a dead grant.
			if isTerminalRefreshFailure(err) {
				return nil, fmt.Errorf("Claude refresh token is invalid or revoked: %w", err)
			}
			continue
		}
		if response.AccessToken == "" {
			return nil, errors.New("Claude refresh returned no access token")
		}
		// Anthropic rotates the refresh token; keep the old one if an answer
		// omits it rather than dropping the only credential we have.
		next := refreshToken
		if response.RefreshToken != "" {
			next = response.RefreshToken
		}
		tokens := &Tokens{
			AccessToken:  response.AccessToken,
			RefreshToken: next,
			ExpiresAt:    time.Now().Add(time.Duration(response.ExpiresIn) * time.Second).UTC(),
			Scopes:       tokenScopes(response.Scope),
		}
		profileEmail, profileAccount, profileOrg := e.claudeProfile(ctx, response.AccessToken)
		if profileEmail != "" {
			tokens.Email = profileEmail
		}
		if profileAccount != "" {
			tokens.AccountID = profileAccount
		}
		if profileOrg != "" {
			tokens.OrganizationID = profileOrg
		}
		return tokens, nil
	}
	return nil, errors.New("Claude token refresh failed after 3 attempts")
}
