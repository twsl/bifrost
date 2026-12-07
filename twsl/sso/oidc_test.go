package sso

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/types"
)

type testIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
}

// newTestIssuer serves a discovery document and JWKS on loopback.
func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	ti := &testIssuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 ti.server.URL,
			"authorization_endpoint": ti.server.URL + "/auth",
			"token_endpoint":         ti.server.URL + "/token",
			"jwks_uri":               ti.server.URL + "/jwks",
			"userinfo_endpoint":      ti.server.URL + "/userinfo",
			"scopes_supported":       []string{"openid", "email"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		pub := key.PublicKey
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": "test-key",
				"use": "sig",
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"email": "userinfo@example.com"})
	})
	ti.server = httptest.NewServer(mux)
	t.Cleanup(ti.server.Close)
	return ti
}

func (ti *testIssuer) idToken(t *testing.T, nonce string, claims map[string]any) string {
	t.Helper()
	base := jwt.MapClaims{
		"iss":   ti.server.URL,
		"aud":   "client",
		"sub":   "user-1",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"iat":   time.Now().Unix(),
		"nonce": nonce,
		"email": "user@example.com",
		"name":  "User One",
		"roles": []string{"bifrost-admin"},
	}
	for k, v := range claims {
		base[k] = v
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, base)
	token.Header["kid"] = "test-key"
	signed, err := token.SignedString(ti.key)
	require.NoError(t, err)
	return signed
}

func TestDiscoveryRejectsPrivateIssuerWithoutAllowlist(t *testing.T) {
	ti := newTestIssuer(t)
	client, err := NewClient(ti.server.URL, "client", "secret", "", nil)
	require.NoError(t, err)
	_, err = client.Discovery(context.Background())
	require.Error(t, err, "loopback issuer must be blocked without trusted_networks")

	client, err = NewClient(ti.server.URL, "client", "secret", "", []string{"127.0.0.1/32"})
	require.NoError(t, err)
	doc, err := client.Discovery(context.Background())
	require.NoError(t, err)
	require.Equal(t, ti.server.URL, doc.Issuer)
}

func TestDiscoveryRejectsIssuerMismatch(t *testing.T) {
	ti := newTestIssuer(t)
	client, err := NewClient(ti.server.URL+"/other", "client", "secret", "", []string{"127.0.0.1/32"})
	require.NoError(t, err)
	_, err = client.Discovery(context.Background())
	require.Error(t, err)
}

func TestNewAuthRequestUsesPKCE(t *testing.T) {
	ti := newTestIssuer(t)
	client, err := NewClient(ti.server.URL, "client", "secret", "api-audience", []string{"127.0.0.1/32"})
	require.NoError(t, err)
	doc, err := client.Discovery(context.Background())
	require.NoError(t, err)
	req, err := client.NewAuthRequest(doc, "https://bifrost.example.com/api/sso/callback", []string{"openid", "email"})
	require.NoError(t, err)
	require.Contains(t, req.URL, "code_challenge_method=S256")
	require.Contains(t, req.URL, "client_id=client")
	require.Contains(t, req.URL, "audience=api-audience")
	require.Contains(t, req.URL, "redirect_uri=https%3A%2F%2Fbifrost.example.com%2Fapi%2Fsso%2Fcallback")
	require.NotEmpty(t, req.State)
	require.NotEmpty(t, req.Nonce)
	require.NotEmpty(t, req.CodeVerifier)
}

func TestValidateIDToken(t *testing.T) {
	ti := newTestIssuer(t)
	client, err := NewClient(ti.server.URL, "client", "secret", "", []string{"127.0.0.1/32"})
	require.NoError(t, err)
	doc, err := client.Discovery(context.Background())
	require.NoError(t, err)

	token := ti.idToken(t, "nonce-1", nil)
	claims, err := client.ValidateIDToken(context.Background(), doc, token, "nonce-1", types.SSOClaimsMapping{Groups: "roles"})
	require.NoError(t, err)
	require.Equal(t, "user-1", claims.Subject)
	require.Equal(t, "user@example.com", claims.Email)
	require.Equal(t, []string{"bifrost-admin"}, claims.Groups)

	_, err = client.ValidateIDToken(context.Background(), doc, token, "wrong-nonce", types.SSOClaimsMapping{})
	require.ErrorContains(t, err, "nonce")

	// A refresh token has no nonce and must still validate.
	claims, err = client.ValidateRefreshedIDToken(context.Background(), doc, token, types.SSOClaimsMapping{})
	require.NoError(t, err)
	require.Equal(t, "user-1", claims.Subject)
}

func TestValidateIDTokenRejectsWrongAudienceAndExpiry(t *testing.T) {
	ti := newTestIssuer(t)
	client, err := NewClient(ti.server.URL, "client", "secret", "", []string{"127.0.0.1/32"})
	require.NoError(t, err)
	doc, err := client.Discovery(context.Background())
	require.NoError(t, err)

	wrongAud := ti.idToken(t, "n", map[string]any{"aud": "someone-else"})
	_, err = client.ValidateIDToken(context.Background(), doc, wrongAud, "n", types.SSOClaimsMapping{})
	require.Error(t, err)

	expired := ti.idToken(t, "n", map[string]any{"exp": time.Now().Add(-time.Hour).Unix()})
	_, err = client.ValidateIDToken(context.Background(), doc, expired, "n", types.SSOClaimsMapping{})
	require.Error(t, err)
}

func TestValidateIDTokenRejectsUnknownKey(t *testing.T) {
	ti := newTestIssuer(t)
	client, err := NewClient(ti.server.URL, "client", "secret", "", []string{"127.0.0.1/32"})
	require.NoError(t, err)
	doc, err := client.Discovery(context.Background())
	require.NoError(t, err)

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": ti.server.URL, "aud": "client", "sub": "x", "exp": time.Now().Add(time.Hour).Unix(), "nonce": "n",
	})
	token.Header["kid"] = "unknown"
	signed, err := token.SignedString(other)
	require.NoError(t, err)
	_, err = client.ValidateIDToken(context.Background(), doc, signed, "n", types.SSOClaimsMapping{})
	require.Error(t, err)
}

func TestTokenError(t *testing.T) {
	require.Equal(t, "invalid_grant: code expired", tokenError([]byte(`{"error":"invalid_grant","error_description":"code expired"}`)))
	require.Equal(t, "invalid token response", tokenError([]byte(`not json`)))
}

func TestRedirectURL(t *testing.T) {
	require.Equal(t, "https://example.com/base/api/sso/callback", RedirectURL("", "https://example.com/base/"))
	require.Equal(t, "https://idp.example.com/cb", RedirectURL("https://idp.example.com/cb", "https://example.com"))
}

func TestNormalizeIssuer(t *testing.T) {
	require.Equal(t, "https://logto.app/oidc", NormalizeIssuer(" https://logto.app/oidc/ "))
	require.True(t, strings.HasPrefix(NormalizeIssuer("https://x"), "https://"))
}
