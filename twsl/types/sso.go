// Package types holds the wire contracts shared by the SSO handler, the OIDC
// client and the edition's config-store tables. The SSO settings seed the
// stored document from config.json; the admin API then owns it.
package types

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/maximhq/bifrost/core/network"
)

// ErrSSOConfigUnreadable marks a stored SSO document this version cannot run.
var ErrSSOConfigUnreadable = errors.New("stored SSO config is unreadable")

// Roles the edition knows. A role is a coarse capability level; access
// profiles stay an OSS governance concept.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
	RoleViewer = "viewer"
)

// Protocols the SSO document can select. An empty protocol means OIDC.
const (
	SSOProtocolOIDC   = "oidc"
	SSOProtocolOAuth2 = "oauth2"
)

// DefaultSSOScopes is what an OIDC login asks for when the document names no
// scopes. offline_access is what makes the IdP issue a refresh token.
var DefaultSSOScopes = []string{"openid", "profile", "email", "offline_access"}

// SSOClaimsMapping names the ID-token claims a deployment's IdP actually
// emits. Empty fields fall back to the standard OIDC claim names.
type SSOClaimsMapping struct {
	Subject  string `json:"subject,omitempty"`
	Email    string `json:"email,omitempty"`
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
	Groups   string `json:"groups,omitempty"`
}

// SSOConfig is the stored single-document SSO settings.
type SSOConfig struct {
	Enabled   bool   `json:"enabled"`
	IssuerURL string `json:"issuer_url"`
	// IdentityNamespace is the stable namespace provisioned users are keyed by.
	// It is fixed on the first save so switching protocol or endpoints never
	// re-provisions existing users under a different issuer.
	IdentityNamespace string `json:"identity_namespace,omitempty"`
	// Protocol is "oidc" or "oauth2". Empty means oidc.
	Protocol string `json:"protocol,omitempty"`
	// AuthorizationURL, TokenURL and UserInfoURL are the OAuth 2.0 endpoints,
	// used instead of discovery.
	AuthorizationURL string `json:"authorization_url,omitempty"`
	TokenURL         string `json:"token_url,omitempty"`
	UserInfoURL      string `json:"userinfo_url,omitempty"`
	ClientID         string `json:"client_id"`
	ClientSecret     string `json:"client_secret,omitempty"`
	// RedirectURL overrides the callback URL derived from the request. It must
	// be registered on the IdP; empty means <dashboard>/login.
	RedirectURL string   `json:"redirect_url,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
	Audience    string   `json:"audience,omitempty"`
	// TrustedNetworks allows a self-hosted IdP on a private address. Entries
	// are IP/CIDR pairs or hostnames, validated by the OSS SSRF allowlist.
	TrustedNetworks []string         `json:"trusted_networks,omitempty"`
	Claims          SSOClaimsMapping `json:"claims,omitempty"`
	// DefaultRole is assigned when no admin role claim matches.
	DefaultRole string `json:"default_role,omitempty"`
	// AdminRoles lists role claim values that grant admin.
	AdminRoles []string `json:"admin_roles,omitempty"`
	// AllowPasswordLogin keeps the OSS admin password form available next to
	// SSO. Unset means true, which protects against an IdP lockout.
	AllowPasswordLogin *bool `json:"allow_password_login,omitempty"`
	// AutoProvision creates a user row on first successful login. When false
	// an unknown subject is refused.
	AutoProvision bool `json:"auto_provision"`
	// ButtonLabel is what the login page shows on the SSO button.
	ButtonLabel string `json:"button_label,omitempty"`
}

// Redacted returns a copy safe to send to an admin UI: the client secret is
// replaced by a marker that keeps "is one set" visible.
func (c *SSOConfig) Redacted() *SSOConfig {
	if c == nil {
		return nil
	}
	out := *c
	if out.ClientSecret != "" {
		out.ClientSecret = RedactedSecret
	}
	return &out
}

// RedactedSecret is the placeholder an admin API returns in place of a stored
// client secret. A write carrying it keeps the stored value.
const RedactedSecret = "••••••••"

// KeepRedactedSecret replaces a redacted write value with the stored secret.
func (c *SSOConfig) KeepRedactedSecret(stored *SSOConfig) {
	if c != nil && stored != nil && c.ClientSecret == RedactedSecret {
		c.ClientSecret = stored.ClientSecret
	}
}

// EffectiveProtocol returns SSOProtocolOAuth2 for an OAuth 2.0 document and
// SSOProtocolOIDC otherwise, including for a nil document.
func (c *SSOConfig) EffectiveProtocol() string {
	if c != nil && strings.ToLower(strings.TrimSpace(c.Protocol)) == SSOProtocolOAuth2 {
		return SSOProtocolOAuth2
	}
	return SSOProtocolOIDC
}

// IdentityIssuer returns the namespace stored as the issuer of provisioned
// users. A stored namespace wins; a document not yet saved uses issuer_url for
// OIDC and the authorization endpoint's origin for OAuth 2.0. It returns ""
// when neither yields a usable namespace.
func (c *SSOConfig) IdentityIssuer() string {
	if c == nil {
		return ""
	}
	if namespace := strings.TrimSpace(c.IdentityNamespace); namespace != "" {
		return strings.TrimRight(namespace, "/")
	}
	if c.EffectiveProtocol() == SSOProtocolOIDC || c.IssuerURL != "" {
		return strings.TrimRight(c.IssuerURL, "/")
	}
	u, err := url.Parse(c.AuthorizationURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// EnsureIdentityNamespace fixes the namespace of a document that has not got
// one yet. Call it before saving settings, never on a read: a saved namespace
// must survive later protocol and endpoint edits.
func (c *SSOConfig) EnsureIdentityNamespace() {
	if c == nil || strings.TrimSpace(c.IdentityNamespace) != "" {
		return
	}
	c.IdentityNamespace = c.IdentityIssuer()
}

// EffectiveScopes returns the configured scopes or the default set. An OAuth 2.0
// document with no configured scopes gets none: the OIDC defaults do not apply.
func (c *SSOConfig) EffectiveScopes() []string {
	if c == nil || len(c.Scopes) == 0 {
		if c.EffectiveProtocol() == SSOProtocolOAuth2 {
			return nil
		}
		return append([]string(nil), DefaultSSOScopes...)
	}
	return append([]string(nil), c.Scopes...)
}

// PasswordLoginAllowed reports whether the OSS password form stays. An unset
// field means allowed, so an old document cannot lock the admin out.
func (c *SSOConfig) PasswordLoginAllowed() bool {
	return c == nil || c.AllowPasswordLogin == nil || *c.AllowPasswordLogin
}

// ResolvedClientSecret returns the client secret, resolving an env.NAME
// reference at use time so the secret itself is never stored.
func (c *SSOConfig) ResolvedClientSecret() (string, error) {
	if c == nil {
		return "", errors.New("SSO config is required")
	}
	ref := strings.TrimSpace(c.ClientSecret)
	if name, ok := strings.CutPrefix(ref, "env."); ok {
		value := os.Getenv(name)
		if value == "" {
			return "", fmt.Errorf("SSO client secret env var %s is not set", name)
		}
		return value, nil
	}
	return ref, nil
}

// EffectiveRole returns the role for a set of group/role claim values.
func (c *SSOConfig) EffectiveRole(groups []string) string {
	admin := map[string]struct{}{}
	for _, role := range c.AdminRoles {
		if role = strings.TrimSpace(role); role != "" {
			admin[strings.ToLower(role)] = struct{}{}
		}
	}
	for _, group := range groups {
		if _, ok := admin[strings.ToLower(strings.TrimSpace(group))]; ok {
			return RoleAdmin
		}
	}
	if role := strings.TrimSpace(c.DefaultRole); role != "" {
		return role
	}
	return RoleMember
}

// ValidateSSOConfig checks everything a running SSO login needs. A disabled
// document may be incomplete, so it is only shape-checked.
func ValidateSSOConfig(c *SSOConfig) error {
	if c == nil {
		return errors.New("SSO config is required")
	}
	protocol := strings.ToLower(strings.TrimSpace(c.Protocol))
	if protocol != "" && protocol != SSOProtocolOIDC && protocol != SSOProtocolOAuth2 {
		return errors.New(`protocol must be "oidc" or "oauth2"`)
	}
	c.Protocol = protocol
	if c.IssuerURL != "" {
		u, err := url.Parse(c.IssuerURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("issuer_url must be an absolute http(s) URL")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return errors.New("issuer_url must not carry a query or fragment")
		}
		c.IssuerURL = strings.TrimRight(c.IssuerURL, "/")
	}
	if c.RedirectURL != "" {
		u, err := url.Parse(c.RedirectURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("redirect_url must be an absolute http(s) URL")
		}
	}
	for _, endpoint := range []struct{ name, value string }{
		{"authorization_url", c.AuthorizationURL},
		{"token_url", c.TokenURL},
		{"userinfo_url", c.UserInfoURL},
	} {
		if err := validateEndpointURL(endpoint.name, endpoint.value); err != nil {
			return err
		}
	}
	if _, err := network.ValidatePrivateTargetAllowlist(c.TrustedNetworks); err != nil {
		return fmt.Errorf("trusted_networks: %w", err)
	}
	if role := strings.TrimSpace(c.DefaultRole); role != "" && role != RoleAdmin && role != RoleMember && role != RoleViewer {
		return fmt.Errorf("default_role must be one of %q, %q, %q", RoleAdmin, RoleMember, RoleViewer)
	}
	if !c.Enabled {
		return nil
	}
	if c.EffectiveProtocol() == SSOProtocolOAuth2 {
		if c.AuthorizationURL == "" {
			return errors.New("authorization_url is required when OAuth 2.0 SSO is enabled")
		}
		if c.TokenURL == "" {
			return errors.New("token_url is required when OAuth 2.0 SSO is enabled")
		}
		if c.UserInfoURL == "" {
			return errors.New("userinfo_url is required when OAuth 2.0 SSO is enabled")
		}
	} else if c.IssuerURL == "" {
		return errors.New("issuer_url is required when SSO is enabled")
	}
	if strings.TrimSpace(c.ClientID) == "" {
		return errors.New("client_id is required when SSO is enabled")
	}
	if c.ClientSecret == "" {
		return errors.New("client_secret is required when SSO is enabled")
	}
	return nil
}

// validateEndpointURL accepts an empty endpoint, which the protocol check
// reports when it is required, and otherwise an absolute http(s) URL.
func validateEndpointURL(name, value string) error {
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%s must be an absolute http(s) URL", name)
	}
	return nil
}

// SSOStatus is the public login-page contract. It never carries a secret.
type SSOStatus struct {
	Enabled            bool   `json:"enabled"`
	Protocol           string `json:"protocol"`
	ButtonLabel        string `json:"button_label,omitempty"`
	AllowPasswordLogin bool   `json:"allow_password_login"`
	// PasswordLoginAvailable is AllowPasswordLogin and an OSS admin password
	// being configured.
	PasswordLoginAvailable bool `json:"password_login_available"`
}

// SSODiscovery is the subset of an OIDC discovery document the admin UI shows
// and the login flow uses.
type SSODiscovery struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	UserinfoEndpoint              string   `json:"userinfo_endpoint,omitempty"`
	JWKSURI                       string   `json:"jwks_uri"`
	EndSessionEndpoint            string   `json:"end_session_endpoint,omitempty"`
	ScopesSupported               []string `json:"scopes_supported,omitempty"`
	ClaimsSupported               []string `json:"claims_supported,omitempty"`
	ResponseTypesSupported        []string `json:"response_types_supported,omitempty"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported,omitempty"`
}

// SSOUser is one provisioned dashboard user.
type SSOUser struct {
	ID          uint   `json:"id"`
	Subject     string `json:"subject"`
	Issuer      string `json:"issuer"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	Username    string `json:"username"`
	Role        string `json:"role"`
	Active      bool   `json:"active"`
	Source      string `json:"source"`
	LastLoginAt string `json:"last_login_at,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// User sources: where a row came from. An IdP-synced row may be refreshed by a
// later login; an admin-managed row keeps its role and membership.
const (
	UserSourceIDP   = "idp"
	UserSourceAdmin = "admin"
)

// SSOAuthState is one in-flight authorization request, stored server-side so
// the callback works on any node.
type SSOAuthState struct {
	State        string `json:"state"`
	Nonce        string `json:"nonce"`
	CodeVerifier string `json:"code_verifier"`
	RedirectTo   string `json:"redirect_to"`
	ExpiresAt    string `json:"expires_at"`
}
