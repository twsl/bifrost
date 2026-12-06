package handlers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/twsl/bifrost/twsl/types"
	"github.com/valyala/fasthttp"
)

func newSSOHandlerTest(t *testing.T) (*SSOHandler, configstore.ConfigStore) {
	t.Helper()
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	require.NoError(t, migrations.RegisterSSOTables(ctx, store.DB(), migrations.NoopLogger()))
	h, err := NewSSOHandler(store)
	require.NoError(t, err)
	return h, store
}

func ssoCtx(method, path, body string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.Header.SetMethod(method)
	req.Header.SetHost("bifrost.example.com")
	req.SetRequestURI(path)
	req.SetBodyString(body)
	ctx := &fasthttp.RequestCtx{}
	ctx.Init(&req, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}, nil)
	return ctx
}

func TestSSOStatus(t *testing.T) {
	h, store := newSSOHandlerTest(t)

	ctx := ssoCtx("GET", "/api/sso/status", "")
	h.status(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var status types.SSOStatus
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &status))
	require.False(t, status.Enabled)

	require.NoError(t, editionstore.SetSSOConfig(context.Background(), store, &types.SSOConfig{
		Enabled:      true,
		IssuerURL:    "https://logto.example.com/oidc",
		ClientID:     "client",
		ClientSecret: "secret",
		ButtonLabel:  "Continue with Logto",
	}))
	ctx = ssoCtx("GET", "/api/sso/status", "")
	h.status(ctx)
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &status))
	require.True(t, status.Enabled)
	require.Equal(t, "Continue with Logto", status.ButtonLabel)
	// Password login stays allowed by default, but no OSS password is set in
	// this store, so the form is not offered.
	require.True(t, status.AllowPasswordLogin)
	require.False(t, status.PasswordLoginAvailable)
}

func TestSSOConfigRedactsSecretAndKeepsItOnWrite(t *testing.T) {
	h, store := newSSOHandlerTest(t)
	ctx := context.Background()
	require.NoError(t, editionstore.SetSSOConfig(ctx, store, &types.SSOConfig{
		Enabled: true, IssuerURL: "https://logto.example.com/oidc", ClientID: "client", ClientSecret: "secret",
	}))

	get := ssoCtx("GET", "/api/sso/config", "")
	h.getConfig(get)
	require.Equal(t, fasthttp.StatusOK, get.Response.StatusCode(), string(get.Response.Body()))
	var shown types.SSOConfig
	require.NoError(t, json.Unmarshal(get.Response.Body(), &shown))
	require.Equal(t, types.RedactedSecret, shown.ClientSecret)

	// Echoing the marker back keeps the stored secret.
	update := ssoCtx("PUT", "/api/sso/config", `{
		"enabled": true,
		"issuer_url": "https://logto.example.com/oidc",
		"client_id": "client",
		"client_secret": "`+types.RedactedSecret+`",
		"button_label": "Sign in"
	}`)
	h.updateConfig(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	stored, err := editionstore.GetSSOConfig(ctx, store)
	require.NoError(t, err)
	require.Equal(t, "secret", stored.ClientSecret)
	require.Equal(t, "Sign in", stored.ButtonLabel)
}

func TestSSOConfigRejectsUnknownField(t *testing.T) {
	h, _ := newSSOHandlerTest(t)
	ctx := ssoCtx("PUT", "/api/sso/config", `{"enabled": false, "typo_field": true}`)
	h.updateConfig(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode())
}

func TestRequireAdminRoles(t *testing.T) {
	h, store := newSSOHandlerTest(t)
	ctx := context.Background()
	token := "session-token"
	user, err := editionstore.UpsertUser(ctx, store, &tables.TableSSOUser{
		Issuer: "https://idp", Subject: "sub", Email: "u@example.com", Role: types.RoleMember, Active: true, Source: types.UserSourceIDP,
	})
	require.NoError(t, err)
	require.NoError(t, editionstore.CreateSessionLink(ctx, store, encrypt.HashSHA256(token), user.ID, "", time.Now().Add(time.Hour)))

	request := func() *fasthttp.RequestCtx {
		req := ssoCtx("GET", "/api/users", "")
		req.SetUserValue(schemas.BifrostContextKeySessionToken, token)
		return req
	}

	member := request()
	require.False(t, h.requireAdmin(member))
	require.Equal(t, fasthttp.StatusForbidden, member.Response.StatusCode())

	_, err = editionstore.UpdateUser(ctx, store, user.ID, map[string]any{"role": types.RoleAdmin})
	require.NoError(t, err)
	require.True(t, h.requireAdmin(request()))

	// A password admin session has no SSO link and stays admin.
	password := ssoCtx("GET", "/api/users", "")
	password.SetUserValue(schemas.BifrostContextKeySessionToken, "password-session")
	require.True(t, h.requireAdmin(password))

	// With dashboard auth disabled the request is the local admin.
	bypassed := ssoCtx("GET", "/api/users", "")
	bypassed.SetUserValue(schemas.BifrostContextKeyAuthBypassed, true)
	require.True(t, h.requireAdmin(bypassed))
}

func TestUserDirectoryAPI(t *testing.T) {
	h, store := newSSOHandlerTest(t)
	ctx := context.Background()
	user, err := editionstore.UpsertUser(ctx, store, &tables.TableSSOUser{
		Issuer: "https://idp", Subject: "sub", Email: "u@example.com", Role: types.RoleMember, Active: true, Source: types.UserSourceIDP,
	})
	require.NoError(t, err)

	list := ssoCtx("GET", "/api/users", "")
	h.listUsers(list)
	require.Equal(t, fasthttp.StatusOK, list.Response.StatusCode(), string(list.Response.Body()))
	var listed struct {
		Users []types.SSOUser `json:"users"`
		Count int             `json:"count"`
	}
	require.NoError(t, json.Unmarshal(list.Response.Body(), &listed))
	require.Equal(t, 1, listed.Count)
	require.Equal(t, "u@example.com", listed.Users[0].Email)

	get := ssoCtx("GET", "/api/users/1", "")
	get.SetUserValue("id", "1")
	h.getUser(get)
	require.Equal(t, fasthttp.StatusOK, get.Response.StatusCode())

	update := ssoCtx("PATCH", "/api/users/1", `{"role": "admin", "name": "Admin User"}`)
	update.SetUserValue("id", "1")
	h.updateUser(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	saved, err := editionstore.GetUser(ctx, store, user.ID)
	require.NoError(t, err)
	require.Equal(t, types.RoleAdmin, saved.Role)
	require.Equal(t, "Admin User", saved.Name)
	require.Equal(t, types.UserSourceAdmin, saved.Source)

	del := ssoCtx("DELETE", "/api/users/1", "")
	del.SetUserValue("id", "1")
	h.deleteUser(del)
	require.Equal(t, fasthttp.StatusOK, del.Response.StatusCode(), string(del.Response.Body()))
	_, err = editionstore.GetUser(ctx, store, user.ID)
	require.Error(t, err)
}

func TestLocalRedirect(t *testing.T) {
	require.Equal(t, "/workspace/logs", localRedirect("/workspace/logs"))
	require.Equal(t, "", localRedirect("https://evil.example.com"))
	require.Equal(t, "", localRedirect("//evil.example.com"))
	require.Equal(t, "", localRedirect("/\\evil.example.com"))
	require.Equal(t, "", localRedirect(""))
}

// fakeOIDCIssuer serves discovery, JWKS and a token endpoint that returns an
// ID token for the nonce the login request asked for.
type fakeOIDCIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	nonce  string
}

func newFakeOIDCIssuer(t *testing.T) *fakeOIDCIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	issuer := &fakeOIDCIssuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 issuer.server.URL,
			"authorization_endpoint": issuer.server.URL + "/auth",
			"token_endpoint":         issuer.server.URL + "/token",
			"jwks_uri":               issuer.server.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		pub := key.PublicKey
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		claims := jwt.MapClaims{
			"iss": issuer.server.URL, "aud": "client", "sub": "user-1",
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"nonce": issuer.nonce, "email": "user@example.com", "name": "User One",
			"groups": []string{"admins"},
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = "k1"
		signed, err := token.SignedString(key)
		require.NoError(t, err)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access", "token_type": "Bearer", "expires_in": 3600,
			"refresh_token": "refresh", "id_token": signed,
		})
	})
	issuer.server = httptest.NewServer(mux)
	t.Cleanup(issuer.server.Close)
	return issuer
}

func TestSSOLoginCallbackFlow(t *testing.T) {
	h, store := newSSOHandlerTest(t)
	issuer := newFakeOIDCIssuer(t)
	ctx := context.Background()
	allowed := true
	require.NoError(t, editionstore.SetSSOConfig(ctx, store, &types.SSOConfig{
		Enabled:            true,
		IssuerURL:          issuer.server.URL,
		ClientID:           "client",
		ClientSecret:       "secret",
		TrustedNetworks:    []string{"127.0.0.1/32"},
		AutoProvision:      true,
		AdminRoles:         []string{"admins"},
		AllowPasswordLogin: &allowed,
	}))

	start := ssoCtx("GET", "/api/sso/login?redirect=%2Fworkspace", "")
	h.startLogin(start)
	require.Equal(t, fasthttp.StatusFound, start.Response.StatusCode(), string(start.Response.Body()))
	location, err := url.Parse(string(start.Response.Header.Peek("Location")))
	require.NoError(t, err)
	state := location.Query().Get("state")
	require.NotEmpty(t, state)
	require.Equal(t, "S256", location.Query().Get("code_challenge_method"))
	issuer.nonce = location.Query().Get("nonce")

	// A state that does not match the cookie is refused before any exchange.
	bad := ssoCtx("GET", "/api/sso/callback?state=other&code=code-1", "")
	bad.Request.Header.SetCookie("bifrost_sso_state", state)
	h.callback(bad)
	require.Equal(t, fasthttp.StatusFound, bad.Response.StatusCode())
	require.Contains(t, string(bad.Response.Header.Peek("Location")), "sso_error=")

	callback := ssoCtx("GET", "/api/sso/callback?state="+state+"&code=code-1", "")
	callback.Request.Header.SetCookie("bifrost_sso_state", state)
	h.callback(callback)
	require.Equal(t, fasthttp.StatusFound, callback.Response.StatusCode(), string(callback.Response.Body()))
	require.Equal(t, "http://bifrost.example.com/workspace", string(callback.Response.Header.Peek("Location")))
	rawCookie := string(callback.Response.Header.PeekCookie("token"))
	sessionToken := strings.TrimPrefix(strings.SplitN(rawCookie, ";", 2)[0], "token=")
	require.NotEmpty(t, sessionToken)

	// The OSS session and the user link exist, so AuthMiddleware accepts the
	// cookie and the user directory knows who it is.
	session, err := store.GetSession(ctx, sessionToken)
	require.NoError(t, err)
	require.NotNil(t, session)
	link, err := editionstore.GetSessionLink(ctx, store, encrypt.HashSHA256(sessionToken))
	require.NoError(t, err)
	user, err := editionstore.GetUser(ctx, store, link.UserID)
	require.NoError(t, err)
	require.Equal(t, "user@example.com", user.Email)
	require.Equal(t, types.RoleAdmin, user.Role)
	require.Equal(t, "refresh", link.RefreshToken)

	// The state is single use.
	replay := ssoCtx("GET", "/api/sso/callback?state="+state+"&code=code-1", "")
	replay.Request.Header.SetCookie("bifrost_sso_state", state)
	h.callback(replay)
	require.Contains(t, string(replay.Response.Header.Peek("Location")), "sso_error=")
}
