// Package sso implements the edition's OpenID Connect relying party: metadata
// discovery, the authorization-code flow with PKCE, token exchange and ID-token
// validation. It is plain net/http plus the OSS SSRF-guarded dialer, so a
// self-hosted IdP on a private network works only when its network is listed in
// trusted_networks.
package sso

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/maximhq/bifrost/core/network"
	"github.com/twsl/bifrost/twsl/types"
)

const (
	httpTimeout = 15 * time.Second
	// maxBody caps a discovery, JWKS or token response.
	maxBody = 1 << 20
	// clockSkew is the leeway accepted on exp/nbf/iat.
	clockSkew = 60 * time.Second
)

// Client talks to one OIDC provider. It is built per request from the stored
// settings, so a saved change applies to the next login without a restart.
type Client struct {
	issuer   string
	clientID string
	secret   string
	audience string
	http     *http.Client
}

// NewClient builds a client for an issuer. trustedNetworks relaxes the SSRF
// guard for a private IdP; an empty list only reaches public addresses.
func NewClient(issuer, clientID, secret, audience string, trustedNetworks []string) (*Client, error) {
	allow, err := network.ValidatePrivateTargetAllowlist(trustedNetworks)
	if err != nil {
		return nil, fmt.Errorf("trusted_networks: %w", err)
	}
	dial := network.AllowlistedPrivateDialContext(10*time.Second, func() *network.Allowlist { return allow })
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &Client{
		issuer:   strings.TrimRight(issuer, "/"),
		clientID: clientID,
		secret:   secret,
		audience: audience,
		http:     &http.Client{Timeout: httpTimeout, Transport: transport},
	}, nil
}

// Discovery fetches and validates the issuer's metadata document.
func (c *Client) Discovery(ctx context.Context) (*types.SSODiscovery, error) {
	endpoint := c.issuer + "/.well-known/openid-configuration"
	var doc types.SSODiscovery
	if err := c.getJSON(ctx, endpoint, &doc); err != nil {
		return nil, fmt.Errorf("discover %s: %w", c.issuer, err)
	}
	if strings.TrimRight(doc.Issuer, "/") != c.issuer {
		return nil, fmt.Errorf("discovery issuer %q does not match configured issuer %q", doc.Issuer, c.issuer)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" || doc.JWKSURI == "" {
		return nil, errors.New("discovery document is missing authorization_endpoint, token_endpoint or jwks_uri")
	}
	return &doc, nil
}

// DiscoveryFromURL fetches a discovery document without requiring the issuer
// to match, for the admin "discover endpoints" preview. The caller has already
// validated the URL.
func DiscoveryFromURL(ctx context.Context, issuerURL string, trustedNetworks []string) (*types.SSODiscovery, error) {
	issuerURL = strings.TrimRight(strings.TrimSpace(issuerURL), "/")
	u, err := url.Parse(issuerURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("issuer URL must be an absolute http(s) URL")
	}
	allow, err := network.ValidatePrivateTargetAllowlist(trustedNetworks)
	if err != nil {
		return nil, fmt.Errorf("trusted_networks: %w", err)
	}
	dial := network.AllowlistedPrivateDialContext(10*time.Second, func() *network.Allowlist { return allow })
	client := &http.Client{
		Timeout: httpTimeout,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         dial,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
	// A user may paste either the issuer or its discovery document.
	endpoint := issuerURL
	if !strings.HasSuffix(endpoint, "/.well-known/openid-configuration") {
		endpoint += "/.well-known/openid-configuration"
	}
	var doc types.SSODiscovery
	if err := getJSONWith(ctx, client, endpoint, &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// AuthRequest is everything one authorization redirect needs.
type AuthRequest struct {
	URL          string
	State        string
	Nonce        string
	CodeVerifier string
}

// OAuth2Discovery builds the endpoints of a plain OAuth 2.0 provider, which
// publishes no discovery document. It has no issuer and no JWKS.
func OAuth2Discovery(authorizationURL, tokenURL, userInfoURL string) *types.SSODiscovery {
	return &types.SSODiscovery{
		AuthorizationEndpoint: authorizationURL,
		TokenEndpoint:         tokenURL,
		UserinfoEndpoint:      userInfoURL,
	}
}

// NewAuthRequest builds the authorization URL with PKCE S256 and a random
// state. The nonce is generated and sent only when withNonce is true, which
// OIDC needs for ID-token replay protection and OAuth 2.0 does not use. The
// scope parameter is omitted when scopes is empty. redirectURL is the callback
// the IdP will hit.
func (c *Client) NewAuthRequest(discovery *types.SSODiscovery, redirectURL string, scopes []string, withNonce bool) (*AuthRequest, error) {
	state, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	var nonce string
	if withNonce {
		nonce, err = randomToken(32)
		if err != nil {
			return nil, err
		}
	}
	verifier, err := randomToken(48)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	u, err := url.Parse(discovery.AuthorizationEndpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid authorization_endpoint: %w", err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.clientID)
	q.Set("redirect_uri", redirectURL)
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	q.Set("state", state)
	if withNonce {
		q.Set("nonce", nonce)
	}
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if c.audience != "" {
		q.Set("audience", c.audience)
	}
	u.RawQuery = q.Encode()
	return &AuthRequest{URL: u.String(), State: state, Nonce: nonce, CodeVerifier: verifier}, nil
}

// TokenSet is one token-endpoint response.
type TokenSet struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	TokenType    string
	ExpiresIn    int64
}

// Exchange swaps an authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, discovery *types.SSODiscovery, code, redirectURL, codeVerifier string) (*TokenSet, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURL)
	form.Set("code_verifier", codeVerifier)
	form.Set("client_id", c.clientID)
	if c.secret != "" {
		form.Set("client_secret", c.secret)
	}
	return c.token(ctx, discovery.TokenEndpoint, form)
}

// Refresh exchanges a refresh token for a fresh token set.
func (c *Client) Refresh(ctx context.Context, discovery *types.SSODiscovery, refreshToken string) (*TokenSet, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", c.clientID)
	if c.secret != "" {
		form.Set("client_secret", c.secret)
	}
	return c.token(ctx, discovery.TokenEndpoint, form)
}

func (c *Client) token(ctx context.Context, endpoint string, form url.Values) (*TokenSet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("token endpoint answered %d: %s", resp.StatusCode, tokenError(body))
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("invalid token response: %w", err)
	}
	if payload.AccessToken == "" {
		return nil, errors.New("token response carried no access_token")
	}
	return &TokenSet{
		AccessToken:  payload.AccessToken,
		RefreshToken: payload.RefreshToken,
		IDToken:      payload.IDToken,
		TokenType:    payload.TokenType,
		ExpiresIn:    payload.ExpiresIn,
	}, nil
}

// tokenError keeps an IdP's error description but never echoes tokens.
func tokenError(body []byte) string {
	var payload struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "invalid token response"
	}
	if payload.Description != "" {
		return payload.Error + ": " + payload.Description
	}
	if payload.Error != "" {
		return payload.Error
	}
	return "invalid token response"
}

// Claims is the validated identity carried by an ID token.
type Claims struct {
	Subject  string
	Email    string
	Name     string
	Username string
	Groups   []string
	Raw      map[string]any
}

// ValidateIDToken verifies the signature against the issuer's JWKS and checks
// issuer, audience, expiry and nonce. It returns the mapped identity claims.
func (c *Client) ValidateIDToken(ctx context.Context, discovery *types.SSODiscovery, idToken, expectedNonce string, mapping types.SSOClaimsMapping) (*Claims, error) {
	return c.validateIDToken(ctx, discovery, idToken, expectedNonce, mapping, false)
}

// ValidateRefreshedIDToken is ValidateIDToken for a token obtained with a
// refresh grant, which carries no nonce.
func (c *Client) ValidateRefreshedIDToken(ctx context.Context, discovery *types.SSODiscovery, idToken string, mapping types.SSOClaimsMapping) (*Claims, error) {
	return c.validateIDToken(ctx, discovery, idToken, "", mapping, true)
}

func (c *Client) validateIDToken(ctx context.Context, discovery *types.SSODiscovery, idToken, expectedNonce string, mapping types.SSOClaimsMapping, skipNonce bool) (*Claims, error) {
	if idToken == "" {
		return nil, errors.New("token response carried no id_token")
	}
	keys, err := c.fetchKeys(ctx, discovery.JWKSURI)
	if err != nil {
		return nil, err
	}
	// The ID token's audience is always this client; the configured audience is
	// an API resource sent on the authorization request, not an ID-token claim.
	opts := []jwt.ParserOption{
		jwt.WithValidMethods([]string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512"}),
		jwt.WithIssuer(c.issuer),
		jwt.WithAudience(c.clientID),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(clockSkew),
	}

	token, err := jwt.Parse(idToken, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		for _, key := range keys {
			if kid == "" || key.kid == kid {
				return key.publicKey, nil
			}
		}
		return nil, fmt.Errorf("no signing key matches kid %q", kid)
	}, opts...)
	if err != nil {
		return nil, fmt.Errorf("invalid id_token: %w", err)
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, errors.New("invalid id_token claims")
	}
	nonce, _ := claims["nonce"].(string)
	if !skipNonce && (expectedNonce == "" || nonce != expectedNonce) {
		return nil, errors.New("id_token nonce does not match the authorization request")
	}
	raw := map[string]any(claims)
	return &Claims{
		Subject:  stringClaim(raw, mapping.Subject, "sub"),
		Email:    stringClaim(raw, mapping.Email, "email"),
		Name:     stringClaim(raw, mapping.Name, "name"),
		Username: stringClaim(raw, mapping.Username, "preferred_username"),
		Groups:   stringSliceClaim(raw, mapping.Groups, "groups"),
		Raw:      raw,
	}, nil
}

// UserInfo fetches the userinfo endpoint with the access token and maps its
// JSON object to identity claims. It is the identity source for OAuth 2.0
// providers, which issue no ID token.
func (c *Client) UserInfo(ctx context.Context, discovery *types.SSODiscovery, accessToken string, mapping types.SSOClaimsMapping) (*Claims, error) {
	if discovery == nil || discovery.UserinfoEndpoint == "" {
		return nil, errors.New("userinfo endpoint is not configured")
	}
	if accessToken == "" {
		return nil, errors.New("access token is required for the userinfo request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discovery.UserinfoEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	// GitHub rejects API requests that carry no User-Agent.
	req.Header.Set("User-Agent", "bifrost-sso")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("userinfo request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read userinfo response: %w", err)
	}
	if len(body) > maxBody {
		return nil, errors.New("userinfo response is too large")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo endpoint answered %d", resp.StatusCode)
	}
	// Numeric subjects must keep their exact digits: decoding into float64
	// would collapse distinct ids above 2^53 into one provisioned account.
	var raw map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil || raw == nil {
		return nil, errors.New("userinfo response is not a JSON object")
	}
	return &Claims{
		Subject:  stringClaimChain(raw, mapping.Subject, "sub", "id"),
		Email:    stringClaimChain(raw, mapping.Email, "email"),
		Name:     stringClaimChain(raw, mapping.Name, "name"),
		Username: stringClaimChain(raw, mapping.Username, "preferred_username", "login", "username"),
		Groups:   stringSliceClaim(raw, mapping.Groups, "groups"),
		Raw:      raw,
	}, nil
}

// UserInfoEmail reads the email from a userinfo response, for IdPs that omit
// it from the ID token. best-effort: a failure returns "".
func (c *Client) UserInfoEmail(ctx context.Context, discovery *types.SSODiscovery, accessToken string) string {
	if discovery.UserinfoEndpoint == "" || accessToken == "" {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discovery.UserinfoEndpoint, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := c.http.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&payload); err != nil {
		return ""
	}
	return payload.Email
}

type jwkKey struct {
	kid       string
	publicKey crypto.PublicKey
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (c *Client) fetchKeys(ctx context.Context, jwksURI string) ([]jwkKey, error) {
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := c.getJSON(ctx, jwksURI, &set); err != nil {
		return nil, fmt.Errorf("fetch JWKS: %w", err)
	}
	keys := make([]jwkKey, 0, len(set.Keys))
	for _, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := k.publicKey()
		if err != nil {
			continue
		}
		keys = append(keys, jwkKey{kid: k.Kid, publicKey: pub})
	}
	if len(keys) == 0 {
		return nil, errors.New("issuer JWKS holds no usable signing key")
	}
	return keys, nil
}

func (k jwk) publicKey() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		n, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, err
		}
		e, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, err
		}
		var exp int
		for _, b := range e {
			exp = exp<<8 + int(b)
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exp}, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported curve %q", k.Crv)
		}
		x, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, err
		}
		y, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, err
		}
		return &ecdsa.PublicKey{Curve: curve, X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
	default:
		return nil, fmt.Errorf("unsupported key type %q", k.Kty)
	}
}

func (c *Client) getJSON(ctx context.Context, endpoint string, out any) error {
	return getJSONWith(ctx, c.http, endpoint, out)
}

func getJSONWith(ctx context.Context, client *http.Client, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s answered %d", endpoint, resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func randomToken(bytes int) (string, error) {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func stringClaim(claims map[string]any, configured, fallback string) string {
	name := strings.TrimSpace(configured)
	if name == "" {
		name = fallback
	}
	return claimString(claims[name])
}

// stringClaimChain returns the first non-empty claim among the configured name
// and then each fallback, in order.
func stringClaimChain(claims map[string]any, configured string, fallbacks ...string) string {
	names := make([]string, 0, len(fallbacks)+1)
	if name := strings.TrimSpace(configured); name != "" {
		names = append(names, name)
	}
	names = append(names, fallbacks...)
	for _, name := range names {
		if value := claimString(claims[name]); value != "" {
			return value
		}
	}
	return ""
}

// claimString renders a scalar claim as text. Numbers that are whole are
// written without a decimal point, so a numeric GitHub id reads as "12345".
func claimString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	}
	return ""
}

func stringSliceClaim(claims map[string]any, configured, fallback string) []string {
	name := strings.TrimSpace(configured)
	if name == "" {
		name = fallback
	}
	switch value := claims[name].(type) {
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return value
	case string:
		if value == "" {
			return nil
		}
		return []string{value}
	}
	return nil
}

// NormalizeIssuer trims a configured issuer for storage comparisons.
func NormalizeIssuer(issuer string) string { return strings.TrimRight(strings.TrimSpace(issuer), "/") }

// RedirectURL derives the callback from the request when the settings do not
// name one: <scheme>://<host><base path>/api/sso/callback.
func RedirectURL(configured, baseURL string) string {
	if configured != "" {
		return configured
	}
	return strings.TrimRight(baseURL, "/") + "/api/sso/callback"
}
