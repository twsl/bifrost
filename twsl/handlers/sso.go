// This file contains the SSO endpoints: the public login bootstrap, the OIDC
// callback, silent refresh, and the admin settings API. Settings are one small
// document, so every write replaces the whole document.
package handlers

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/fasthttp/router"
	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configtables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/encrypt"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	twslsso "github.com/twsl/bifrost/twsl/sso"
	editionstore "github.com/twsl/bifrost/twsl/store"
	twsltables "github.com/twsl/bifrost/twsl/tables"
	"github.com/twsl/bifrost/twsl/types"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
)

const (
	// ssoStateCookie carries the authorization request's state value. The
	// nonce and PKCE verifier stay server-side in the config store.
	ssoStateCookie = "bifrost_sso_state"
	// ssoStateTTL bounds how long a started login may take at the IdP.
	ssoStateTTL = 10 * time.Minute
	// dashboardSessionTTL matches the OSS password login.
	dashboardSessionTTL = 30 * 24 * time.Hour
)

// SSOHandler serves the SSO login flow, its settings API and the provisioned
// user directory.
type SSOHandler struct {
	configStore configstore.ConfigStore
}

// NewSSOHandler refuses a missing store: every route needs it.
func NewSSOHandler(store configstore.ConfigStore) (*SSOHandler, error) {
	if store == nil {
		return nil, ossHandlers.MissingDependency("sso", "configStore")
	}
	return &SSOHandler{configStore: store}, nil
}

// RegisterRoutes adds the public auth bootstrap and the admin settings and
// user routes. The bootstrap routes are registered outside the auth chain
// instead of being added to the OSS whitelist: the edition owns them, so the
// OSS middleware stays untouched.
func (h *SSOHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	authed := func(method, path string, fn fasthttp.RequestHandler) {
		r.Handle(method, path, lib.ChainMiddlewares(fn, middlewares...))
	}
	public := func(method, path string, fn fasthttp.RequestHandler) {
		r.Handle(method, path, fn)
	}
	// Public: the login page needs these before a session exists. The callback
	// is protected by the state cookie plus the server-side authorization
	// request, not by a dashboard session.
	public(fasthttp.MethodGet, "/api/sso/status", h.status)
	public(fasthttp.MethodGet, "/api/sso/login", h.startLogin)
	public(fasthttp.MethodGet, "/api/sso/callback", h.callback)
	// Authenticated: refresh needs the dashboard session cookie.
	authed(fasthttp.MethodPost, "/api/sso/refresh", h.refresh)
	// Admin settings.
	authed(fasthttp.MethodGet, "/api/sso/config", h.getConfig)
	authed(fasthttp.MethodPut, "/api/sso/config", h.updateConfig)
	authed(fasthttp.MethodPost, "/api/sso/discover", h.discover)
	// Provisioned users.
	authed(fasthttp.MethodGet, "/api/users", h.listUsers)
	authed(fasthttp.MethodGet, "/api/users/me", h.currentUser)
	authed(fasthttp.MethodGet, "/api/users/{id}", h.getUser)
	authed(fasthttp.MethodPatch, "/api/users/{id}", h.updateUser)
	authed(fasthttp.MethodDelete, "/api/users/{id}", h.deleteUser)
}

// config reads the current SSO settings. A gateway without a config store has
// no SSO.
func (h *SSOHandler) config(ctx context.Context) (*types.SSOConfig, error) {
	if h.configStore == nil {
		return &types.SSOConfig{}, nil
	}
	return editionstore.GetSSOConfig(ctx, h.configStore)
}

// authEnabled reports whether the OSS dashboard password is configured.
func (h *SSOHandler) authEnabled(ctx context.Context) bool {
	if h.configStore == nil {
		return false
	}
	authConfig, err := h.configStore.GetAuthConfig(ctx)
	return err == nil && authConfig != nil && authConfig.IsEnabled
}

// client builds the OIDC client from the stored settings, resolving the
// client secret's env reference only at use time.
func (h *SSOHandler) client(cfg *types.SSOConfig) (*twslsso.Client, error) {
	secret, err := cfg.ResolvedClientSecret()
	if err != nil {
		return nil, err
	}
	return twslsso.NewClient(cfg.IssuerURL, cfg.ClientID, secret, cfg.Audience, cfg.TrustedNetworks)
}

// discovery returns the endpoints for the configured protocol. An OAuth 2.0
// document names its endpoints; an OIDC document fetches its discovery metadata.
func (h *SSOHandler) discovery(ctx context.Context, cfg *types.SSOConfig, client *twslsso.Client) (*types.SSODiscovery, error) {
	if cfg.EffectiveProtocol() == types.SSOProtocolOAuth2 {
		return twslsso.OAuth2Discovery(cfg.AuthorizationURL, cfg.TokenURL, cfg.UserInfoURL), nil
	}
	return client.Discovery(ctx)
}

func (h *SSOHandler) status(ctx *fasthttp.RequestCtx) {
	cfg, err := h.config(ctx)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read SSO config: %v", err))
		return
	}
	password := h.authEnabled(ctx)
	ossHandlers.SendJSON(ctx, &types.SSOStatus{
		Enabled:                cfg.Enabled,
		Protocol:               cfg.EffectiveProtocol(),
		ButtonLabel:            cfg.ButtonLabel,
		AllowPasswordLogin:     cfg.PasswordLoginAllowed(),
		PasswordLoginAvailable: password && cfg.PasswordLoginAllowed(),
	})
}

// localRedirect accepts only an in-app path, so a crafted redirect parameter
// cannot turn the callback into an open redirect.
func localRedirect(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.HasPrefix(value, "/\\") {
		return ""
	}
	if u, err := url.Parse(value); err != nil || u.Host != "" {
		return ""
	}
	return value
}

func (h *SSOHandler) startLogin(ctx *fasthttp.RequestCtx) {
	cfg, err := h.config(ctx)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read SSO config: %v", err))
		return
	}
	if !cfg.Enabled {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, "SSO is not enabled")
		return
	}
	client, err := h.client(cfg)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to build SSO client: %v", err))
		return
	}
	discovery, err := h.discovery(ctx, cfg, client)
	if err != nil {
		logger.Error("SSO discovery failed: %v", err)
		ossHandlers.SendError(ctx, fasthttp.StatusBadGateway, "failed to reach the identity provider")
		return
	}
	redirectURL := twslsso.RedirectURL(cfg.RedirectURL, lib.BuildBaseURL(ctx, ""))
	authReq, err := client.NewAuthRequest(discovery, redirectURL, cfg.EffectiveScopes(), cfg.EffectiveProtocol() == types.SSOProtocolOIDC)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "failed to start SSO login")
		return
	}
	state := &types.SSOAuthState{
		State:        authReq.State,
		Nonce:        authReq.Nonce,
		CodeVerifier: authReq.CodeVerifier,
		RedirectTo:   localRedirect(string(ctx.QueryArgs().Peek("redirect"))),
		ExpiresAt:    time.Now().Add(ssoStateTTL).UTC().Format(time.RFC3339),
	}
	if err := editionstore.PurgeExpiredAuthStates(ctx, h.configStore); err != nil {
		logger.Warn("failed to purge expired SSO states: %v", err)
	}
	if err := editionstore.CreateAuthState(ctx, h.configStore, state); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to store SSO state: %v", err))
		return
	}
	setStateCookie(ctx, authReq.State)
	ctx.Redirect(authReq.URL, fasthttp.StatusFound)
}

func (h *SSOHandler) callback(ctx *fasthttp.RequestCtx) {
	cfg, err := h.config(ctx)
	if err != nil || !cfg.Enabled {
		h.loginError(ctx, "SSO is not enabled")
		return
	}
	query := ctx.QueryArgs()
	state := string(query.Peek("state"))
	cookieState := string(ctx.Request.Header.Cookie(ssoStateCookie))
	clearStateCookie(ctx)
	if state == "" || cookieState == "" || subtle.ConstantTimeCompare([]byte(state), []byte(cookieState)) != 1 {
		h.loginError(ctx, "The sign-in response did not match the request that started it")
		return
	}
	if idpError := string(query.Peek("error")); idpError != "" {
		description := string(query.Peek("error_description"))
		h.loginError(ctx, strings.TrimSpace(idpError+" "+description))
		return
	}
	code := string(query.Peek("code"))
	if code == "" {
		h.loginError(ctx, "The identity provider returned no authorization code")
		return
	}
	authState, err := editionstore.ConsumeAuthState(ctx, h.configStore, state)
	if err != nil {
		h.loginError(ctx, "The sign-in request expired; start again")
		return
	}
	client, err := h.client(cfg)
	if err != nil {
		h.loginError(ctx, "SSO is misconfigured")
		return
	}
	discovery, err := h.discovery(ctx, cfg, client)
	if err != nil {
		logger.Error("SSO discovery failed during callback: %v", err)
		h.loginError(ctx, "The identity provider could not be reached")
		return
	}
	redirectURL := twslsso.RedirectURL(cfg.RedirectURL, lib.BuildBaseURL(ctx, ""))
	tokens, err := client.Exchange(ctx, discovery, code, redirectURL, authState.CodeVerifier)
	if err != nil {
		logger.Error("SSO token exchange failed: %v", err)
		h.loginError(ctx, "The identity provider refused the sign-in")
		return
	}
	oauth2 := cfg.EffectiveProtocol() == types.SSOProtocolOAuth2
	var claims *twslsso.Claims
	if oauth2 {
		// OAuth 2.0 issues no ID token: the identity is the userinfo response.
		claims, err = client.UserInfo(ctx, discovery, tokens.AccessToken, cfg.Claims)
		if err != nil {
			logger.Error("SSO userinfo request failed: %v", err)
			h.loginError(ctx, "The identity provider's user profile could not be read")
			return
		}
	} else {
		claims, err = client.ValidateIDToken(ctx, discovery, tokens.IDToken, authState.Nonce, cfg.Claims)
		if err != nil {
			logger.Error("SSO id_token validation failed: %v", err)
			h.loginError(ctx, "The identity provider's response could not be verified")
			return
		}
	}
	if claims.Subject == "" {
		h.loginError(ctx, "The identity provider returned no subject claim")
		return
	}
	if !oauth2 && claims.Email == "" {
		claims.Email = client.UserInfoEmail(ctx, discovery, tokens.AccessToken)
	}
	user, ok := h.provision(ctx, cfg, claims)
	if !ok {
		return
	}
	if err := h.mintSession(ctx, user, tokens.RefreshToken); err != nil {
		logger.Error("failed to create dashboard session: %v", err)
		h.loginError(ctx, "The dashboard session could not be created")
		return
	}
	target := authState.RedirectTo
	if target == "" {
		target = lib.WithBasePath("/")
	}
	ctx.Redirect(target, fasthttp.StatusFound)
}

// provision maps claims to a stored user, creating one on first login when the
// settings allow it. A refusal is already written to the response.
func (h *SSOHandler) provision(ctx *fasthttp.RequestCtx, cfg *types.SSOConfig, claims *twslsso.Claims) (*twsltables.TableSSOUser, bool) {
	existing, err := editionstore.FindUserBySubject(ctx, h.configStore, cfg.IdentityIssuer(), claims.Subject)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		if !cfg.AutoProvision {
			h.loginError(ctx, "Your account has not been provisioned. Ask an administrator for access.")
			return nil, false
		}
	case err != nil:
		logger.Error("failed to look up SSO user: %v", err)
		h.loginError(ctx, "The user directory could not be read")
		return nil, false
	case !existing.Active:
		h.loginError(ctx, "Your account is deactivated")
		return nil, false
	}
	now := time.Now().UTC()
	user, err := editionstore.UpsertUser(ctx, h.configStore, &twsltables.TableSSOUser{
		Issuer:      cfg.IdentityIssuer(),
		Subject:     claims.Subject,
		Email:       claims.Email,
		Name:        claims.Name,
		Username:    claims.Username,
		Role:        cfg.EffectiveRole(claims.Groups),
		Active:      true,
		Source:      types.UserSourceIDP,
		LastLoginAt: &now,
	})
	if err != nil {
		logger.Error("failed to upsert SSO user: %v", err)
		h.loginError(ctx, "The user directory could not be updated")
		return nil, false
	}
	if !user.Active {
		h.loginError(ctx, "Your account is deactivated")
		return nil, false
	}
	return user, true
}

// mintSession creates the OSS dashboard session (so AuthMiddleware accepts
// the cookie unchanged) and links it to the provisioned user.
func (h *SSOHandler) mintSession(ctx *fasthttp.RequestCtx, user *twsltables.TableSSOUser, refreshToken string) error {
	token := uuid.New().String()
	expires := time.Now().Add(dashboardSessionTTL)
	session := &configtables.SessionsTable{
		Token:     token,
		ExpiresAt: expires,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := h.configStore.CreateSession(ctx, session); err != nil {
		return err
	}
	if err := editionstore.CreateSessionLink(ctx, h.configStore, encrypt.HashSHA256(token), user.ID, refreshToken, expires); err != nil {
		_ = h.configStore.DeleteSession(ctx, token)
		return err
	}
	setDashboardSessionCookie(ctx, token, expires)
	return nil
}

// refresh renews the IdP token set behind a live dashboard session. A password
// admin session has no link and is reported as not refreshed.
func (h *SSOHandler) refresh(ctx *fasthttp.RequestCtx) {
	token := sessionTokenFromRequest(ctx)
	if token == "" || h.configStore == nil {
		ossHandlers.SendError(ctx, fasthttp.StatusUnauthorized, "Unauthorized")
		return
	}
	link, err := editionstore.GetSessionLink(ctx, h.configStore, encrypt.HashSHA256(token))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		ossHandlers.SendJSON(ctx, map[string]any{"refreshed": false})
		return
	}
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "failed to read the session")
		return
	}
	user, err := editionstore.GetUser(ctx, h.configStore, link.UserID)
	if err != nil || !user.Active {
		ossHandlers.SendError(ctx, fasthttp.StatusUnauthorized, "Unauthorized")
		return
	}
	if link.RefreshToken == "" {
		ossHandlers.SendJSON(ctx, map[string]any{"refreshed": false})
		return
	}
	cfg, err := h.config(ctx)
	if err != nil || !cfg.Enabled {
		ossHandlers.SendJSON(ctx, map[string]any{"refreshed": false})
		return
	}
	client, err := h.client(cfg)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "SSO is misconfigured")
		return
	}
	discovery, err := h.discovery(ctx, cfg, client)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusBadGateway, "failed to reach the identity provider")
		return
	}
	tokens, err := client.Refresh(ctx, discovery, link.RefreshToken)
	if err != nil {
		logger.Warn("SSO refresh failed: %v", err)
		ossHandlers.SendError(ctx, fasthttp.StatusUnauthorized, "The identity provider session expired")
		return
	}
	if cfg.EffectiveProtocol() == types.SSOProtocolOAuth2 {
		// The refreshed access token must still belong to the same user.
		profile, err := client.UserInfo(ctx, discovery, tokens.AccessToken, cfg.Claims)
		if err != nil {
			logger.Warn("SSO userinfo refresh failed: %v", err)
			ossHandlers.SendError(ctx, fasthttp.StatusUnauthorized, "The identity provider session expired")
			return
		}
		if profile.Subject != user.Subject {
			ossHandlers.SendError(ctx, fasthttp.StatusUnauthorized, "Unauthorized")
			return
		}
	} else if tokens.IDToken != "" {
		if _, err := client.ValidateRefreshedIDToken(ctx, discovery, tokens.IDToken, cfg.Claims); err != nil {
			logger.Error("refreshed id_token validation failed: %v", err)
			ossHandlers.SendError(ctx, fasthttp.StatusUnauthorized, "The identity provider's response could not be verified")
			return
		}
	}
	refreshToken := tokens.RefreshToken
	if refreshToken == "" {
		refreshToken = link.RefreshToken
	}
	if err := editionstore.UpdateSessionRefreshToken(ctx, h.configStore, encrypt.HashSHA256(token), refreshToken, link.ExpiresAt); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "failed to save the refreshed session")
		return
	}
	ossHandlers.SendJSON(ctx, map[string]any{"refreshed": true})
}

func (h *SSOHandler) getConfig(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	cfg, err := h.config(ctx)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read SSO config: %v", err))
		return
	}
	ossHandlers.SendJSON(ctx, cfg.Redacted())
}

func (h *SSOHandler) updateConfig(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	var incoming types.SSOConfig
	if !decodeStrictJSON(ctx, &incoming) {
		return
	}
	stored, err := h.config(ctx)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read SSO config: %v", err))
		return
	}
	incoming.KeepRedactedSecret(stored)
	// A protocol or endpoint edit must not move provisioned users to a new
	// namespace. An omitted namespace keeps the stored one; an explicit one is
	// honoured so an administrator can deliberately change identity sources.
	if strings.TrimSpace(incoming.IdentityNamespace) == "" {
		incoming.IdentityNamespace = stored.IdentityIssuer()
	}
	if err := types.ValidateSSOConfig(&incoming); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	incoming.EnsureIdentityNamespace()
	if err := editionstore.SetSSOConfig(ctx, h.configStore, &incoming); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to save SSO config: %v", err))
		return
	}
	rec := lib.RecordAuditChange(ctx, "sso_config.updated", "sso_config", "sso", "SSO settings", stored.Redacted(), incoming.Redacted())
	saved, err := editionstore.GetSSOConfig(ctx, h.configStore)
	if err != nil {
		sendReadBackFailure(ctx, err, "SSO settings updated", func(err error) {
			ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to get SSO config: %v", err))
		})
		return
	}
	rec.SetAfter(saved.Redacted())
	ossHandlers.SendJSON(ctx, saved.Redacted())
}

// discover fetches an issuer's metadata for the admin wizard without saving
// anything. The client is built from the pasted issuer and trusted networks.
func (h *SSOHandler) discover(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	var payload struct {
		IssuerURL       string   `json:"issuer_url"`
		TrustedNetworks []string `json:"trusted_networks"`
	}
	if !decodeStrictJSON(ctx, &payload) {
		return
	}
	doc, err := twslsso.DiscoveryFromURL(ctx, payload.IssuerURL, payload.TrustedNetworks)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusBadGateway, fmt.Sprintf("failed to discover the identity provider: %v", err))
		return
	}
	ossHandlers.SendJSON(ctx, doc)
}

// requireAdmin lets a password admin or an SSO user with the admin role
// through, and answers 403 otherwise. With dashboard auth disabled everyone is
// the local admin, matching OSS.
func (h *SSOHandler) requireAdmin(ctx *fasthttp.RequestCtx) bool {
	if bypassed, _ := ctx.UserValue(schemas.BifrostContextKeyAuthBypassed).(bool); bypassed {
		return true
	}
	user, ok, err := h.currentUserRecord(ctx)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "failed to read the session user")
		return false
	}
	if !ok {
		// No SSO link: an OSS password admin session.
		return true
	}
	if user.Role != types.RoleAdmin {
		ossHandlers.SendError(ctx, fasthttp.StatusForbidden, "This action requires the admin role")
		return false
	}
	return true
}

// currentUserRecord resolves the provisioned user behind the request's
// dashboard session. ok is false for a password admin session or auth bypass.
func (h *SSOHandler) currentUserRecord(ctx *fasthttp.RequestCtx) (*twsltables.TableSSOUser, bool, error) {
	if h.configStore == nil || boolValue(ctx.UserValue(schemas.BifrostContextKeyAuthBypassed)) {
		return nil, false, nil
	}
	token := sessionTokenFromRequest(ctx)
	if token == "" {
		return nil, false, nil
	}
	link, err := editionstore.GetSessionLink(ctx, h.configStore, encrypt.HashSHA256(token))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	user, err := editionstore.GetUser(ctx, h.configStore, link.UserID)
	if err != nil {
		return nil, false, err
	}
	return user, true, nil
}

func (h *SSOHandler) currentUser(ctx *fasthttp.RequestCtx) {
	user, ok, err := h.currentUserRecord(ctx)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "failed to read the session user")
		return
	}
	if !ok {
		// A password admin session has no provisioned row.
		ossHandlers.SendJSON(ctx, map[string]any{"role": types.RoleAdmin, "source": types.UserSourceAdmin, "active": true})
		return
	}
	ossHandlers.SendJSON(ctx, userResponse(user))
}

// loginError sends the browser back to the login page with a message the UI
// can show, rather than a bare JSON error on a full-page redirect.
func (h *SSOHandler) loginError(ctx *fasthttp.RequestCtx, message string) {
	target := lib.WithBasePath("/login") + "?sso_error=" + url.QueryEscape(message)
	ctx.Redirect(target, fasthttp.StatusFound)
}

func setStateCookie(ctx *fasthttp.RequestCtx, value string) {
	cookie := fasthttp.AcquireCookie()
	defer fasthttp.ReleaseCookie(cookie)
	cookie.SetKey(ssoStateCookie)
	cookie.SetValue(value)
	cookie.SetExpire(time.Now().Add(ssoStateTTL))
	cookie.SetPath("/")
	cookie.SetHTTPOnly(true)
	cookie.SetSameSite(fasthttp.CookieSameSiteLaxMode)
	if lib.RequestIsHTTPS(ctx) {
		cookie.SetSecure(true)
	}
	ctx.Response.Header.SetCookie(cookie)
}

func clearStateCookie(ctx *fasthttp.RequestCtx) {
	cookie := fasthttp.AcquireCookie()
	defer fasthttp.ReleaseCookie(cookie)
	cookie.SetKey(ssoStateCookie)
	cookie.SetValue("")
	cookie.SetExpire(time.Now().Add(-time.Hour))
	cookie.SetPath("/")
	cookie.SetHTTPOnly(true)
	cookie.SetSameSite(fasthttp.CookieSameSiteLaxMode)
	ctx.Response.Header.SetCookie(cookie)
}

// setDashboardSessionCookie mirrors the OSS password login cookie so
// AuthMiddleware accepts both logins identically.
func setDashboardSessionCookie(ctx *fasthttp.RequestCtx, value string, expires time.Time) {
	cookie := fasthttp.AcquireCookie()
	defer fasthttp.ReleaseCookie(cookie)
	cookie.SetKey("token")
	cookie.SetValue(value)
	cookie.SetExpire(expires)
	cookie.SetPath("/")
	cookie.SetHTTPOnly(true)
	cookie.SetSameSite(fasthttp.CookieSameSiteLaxMode)
	if lib.RequestIsHTTPS(ctx) {
		cookie.SetSecure(true)
	}
	ctx.Response.Header.SetCookie(cookie)
}

// sessionTokenFromRequest reads the dashboard token the auth middleware
// validated: its context value when set, else the cookie.
func sessionTokenFromRequest(ctx *fasthttp.RequestCtx) string {
	if token, ok := ctx.UserValue(schemas.BifrostContextKeySessionToken).(string); ok && token != "" {
		return token
	}
	return string(ctx.Request.Header.Cookie("token"))
}

func boolValue(value any) bool {
	b, _ := value.(bool)
	return b
}

// userResponse renders a stored user for the API.
func userResponse(user *twsltables.TableSSOUser) *types.SSOUser {
	out := &types.SSOUser{
		ID:        user.ID,
		Subject:   user.Subject,
		Issuer:    user.Issuer,
		Email:     user.Email,
		Name:      user.Name,
		Username:  user.Username,
		Role:      user.Role,
		Active:    user.Active,
		Source:    user.Source,
		CreatedAt: user.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt: user.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if user.LastLoginAt != nil {
		out.LastLoginAt = user.LastLoginAt.UTC().Format(time.RFC3339)
	}
	return out
}

func (h *SSOHandler) listUsers(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	users, err := editionstore.ListUsers(ctx, h.configStore)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to list users: %v", err))
		return
	}
	out := make([]*types.SSOUser, 0, len(users))
	for i := range users {
		out = append(out, userResponse(&users[i]))
	}
	ossHandlers.SendJSON(ctx, map[string]any{"users": out, "count": len(out)})
}

func (h *SSOHandler) getUser(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	id, ok := parseUserID(ctx)
	if !ok {
		return
	}
	user, err := editionstore.GetUser(ctx, h.configStore, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, "User not found")
		return
	}
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to get user: %v", err))
		return
	}
	ossHandlers.SendJSON(ctx, userResponse(user))
}

func (h *SSOHandler) updateUser(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	id, ok := parseUserID(ctx)
	if !ok {
		return
	}
	var payload struct {
		Role   *string `json:"role"`
		Active *bool   `json:"active"`
		Name   *string `json:"name"`
	}
	if !decodeStrictJSON(ctx, &payload) {
		return
	}
	updates := map[string]any{}
	if payload.Role != nil {
		role := strings.TrimSpace(*payload.Role)
		if role != types.RoleAdmin && role != types.RoleMember && role != types.RoleViewer {
			ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, "role must be admin, member or viewer")
			return
		}
		updates["role"] = role
		updates["source"] = types.UserSourceAdmin
	}
	if payload.Name != nil {
		updates["name"] = strings.TrimSpace(*payload.Name)
	}
	deactivating := false
	if payload.Active != nil {
		updates["active"] = *payload.Active
		deactivating = !*payload.Active
	}
	if len(updates) == 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, "No fields to update")
		return
	}
	before, err := editionstore.GetUser(ctx, h.configStore, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, "User not found")
		return
	}
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to get user: %v", err))
		return
	}
	rec := lib.RecordAuditChange(ctx, "user.updated", "user", fmt.Sprintf("%d", id), before.Email, userResponse(before), nil)
	user, err := editionstore.UpdateUser(ctx, h.configStore, id, updates)
	if err != nil {
		rec.Discard()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to update user: %v", err))
		return
	}
	rec.SetAfter(userResponse(user))
	if deactivating {
		if err := editionstore.RevokeUserSessions(ctx, h.configStore, id); err != nil {
			logger.Error("failed to revoke sessions for deactivated user %d: %v", id, err)
			ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, "User updated, but its sessions could not be revoked")
			return
		}
	}
	ossHandlers.SendJSON(ctx, userResponse(user))
}

func (h *SSOHandler) deleteUser(ctx *fasthttp.RequestCtx) {
	if !h.requireAdmin(ctx) {
		return
	}
	id, ok := parseUserID(ctx)
	if !ok {
		return
	}
	before, err := editionstore.GetUser(ctx, h.configStore, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, "User not found")
		return
	}
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to get user: %v", err))
		return
	}
	rec := lib.RecordAuditChange(ctx, "user.deleted", "user", fmt.Sprintf("%d", id), before.Email, userResponse(before), nil)
	if err := editionstore.DeleteUser(ctx, h.configStore, id); err != nil {
		rec.Discard()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to delete user: %v", err))
		return
	}
	rec.SetAfter(nil)
	ossHandlers.SendJSON(ctx, map[string]any{"message": "User deleted"})
}

func parseUserID(ctx *fasthttp.RequestCtx) (uint, bool) {
	id, err := strconv.ParseUint(pathID(ctx, "id"), 10, 64)
	if err != nil || id == 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, "Invalid user id")
		return 0, false
	}
	return uint(id), true
}
