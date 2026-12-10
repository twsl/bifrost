package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func enabledConfig() *SSOConfig {
	return &SSOConfig{
		Enabled:      true,
		IssuerURL:    "https://logto.example.com/oidc/",
		ClientID:     "client",
		ClientSecret: "secret",
		AdminRoles:   []string{"bifrost-admin"},
		DefaultRole:  RoleMember,
	}
}

func TestValidateSSOConfig(t *testing.T) {
	cfg := enabledConfig()
	require.NoError(t, ValidateSSOConfig(cfg))
	// The issuer is stored without a trailing slash so it compares equal to
	// the discovery document's issuer.
	require.Equal(t, "https://logto.example.com/oidc", cfg.IssuerURL)

	missing := enabledConfig()
	missing.ClientSecret = ""
	require.ErrorContains(t, ValidateSSOConfig(missing), "client_secret")

	badIssuer := enabledConfig()
	badIssuer.IssuerURL = "logto.example.com"
	require.ErrorContains(t, ValidateSSOConfig(badIssuer), "issuer_url")

	badNetwork := enabledConfig()
	badNetwork.TrustedNetworks = []string{"169.254.169.254/32"}
	require.ErrorContains(t, ValidateSSOConfig(badNetwork), "trusted_networks")

	// A disabled document may be incomplete: that is how a deployment turns
	// SSO off again.
	disabled := &SSOConfig{}
	require.NoError(t, ValidateSSOConfig(disabled))
}

func TestEffectiveRole(t *testing.T) {
	cfg := &SSOConfig{AdminRoles: []string{"Platform-Admins"}, DefaultRole: RoleViewer}
	require.Equal(t, RoleAdmin, cfg.EffectiveRole([]string{"users", "platform-admins"}))
	require.Equal(t, RoleViewer, cfg.EffectiveRole([]string{"users"}))

	// No default role means member, never admin.
	empty := &SSOConfig{}
	require.Equal(t, RoleMember, empty.EffectiveRole(nil))
}

func TestEffectiveRoleDefaultsToMember(t *testing.T) {
	require.Equal(t, RoleMember, (&SSOConfig{}).EffectiveRole(nil))
}

func TestRedactedSecretRoundTrip(t *testing.T) {
	stored := enabledConfig()
	redacted := stored.Redacted()
	require.Equal(t, RedactedSecret, redacted.ClientSecret)
	require.Equal(t, "secret", stored.ClientSecret, "redaction must not mutate the stored copy")

	// A UI write echoing the marker keeps the stored secret.
	write := enabledConfig()
	write.ClientSecret = RedactedSecret
	write.KeepRedactedSecret(stored)
	require.Equal(t, "secret", write.ClientSecret)

	// A real new secret replaces it.
	write.ClientSecret = "rotated"
	write.KeepRedactedSecret(stored)
	require.Equal(t, "rotated", write.ClientSecret)
}

func TestPasswordLoginAllowedDefaultsTrue(t *testing.T) {
	require.True(t, (&SSOConfig{}).PasswordLoginAllowed())
	denied := false
	require.False(t, (&SSOConfig{AllowPasswordLogin: &denied}).PasswordLoginAllowed())
	allowed := true
	require.True(t, (&SSOConfig{AllowPasswordLogin: &allowed}).PasswordLoginAllowed())
}

func TestEffectiveScopes(t *testing.T) {
	require.Equal(t, DefaultSSOScopes, (&SSOConfig{}).EffectiveScopes())
	cfg := &SSOConfig{Scopes: []string{"openid", "email"}}
	require.Equal(t, []string{"openid", "email"}, cfg.EffectiveScopes())
}

func TestResolvedClientSecret(t *testing.T) {
	cfg := &SSOConfig{ClientSecret: "plain"}
	secret, err := cfg.ResolvedClientSecret()
	require.NoError(t, err)
	require.Equal(t, "plain", secret)

	t.Setenv("SSO_TEST_SECRET", "from-env")
	cfg.ClientSecret = "env.SSO_TEST_SECRET"
	secret, err = cfg.ResolvedClientSecret()
	require.NoError(t, err)
	require.Equal(t, "from-env", secret)

	cfg.ClientSecret = "env.SSO_TEST_MISSING"
	_, err = cfg.ResolvedClientSecret()
	require.ErrorContains(t, err, "SSO_TEST_MISSING")
}

func TestSSOConfigJSON(t *testing.T) {
	cfg := enabledConfig()
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	var back SSOConfig
	require.NoError(t, json.Unmarshal(data, &back))
	require.Equal(t, cfg.IssuerURL, back.IssuerURL)
	require.Equal(t, cfg.AdminRoles, back.AdminRoles)
}

func oauth2Config() *SSOConfig {
	return &SSOConfig{
		Enabled:          true,
		Protocol:         "oauth2",
		AuthorizationURL: "https://github.com/login/oauth/authorize",
		TokenURL:         "https://github.com/login/oauth/access_token",
		UserInfoURL:      "https://api.github.com/user",
		ClientID:         "client",
		ClientSecret:     "secret",
	}
}

func TestEffectiveProtocol(t *testing.T) {
	var nilConfig *SSOConfig
	require.Equal(t, SSOProtocolOIDC, nilConfig.EffectiveProtocol())
	require.Equal(t, SSOProtocolOIDC, (&SSOConfig{}).EffectiveProtocol())
	require.Equal(t, SSOProtocolOIDC, (&SSOConfig{Protocol: "oidc"}).EffectiveProtocol())
	require.Equal(t, SSOProtocolOIDC, (&SSOConfig{Protocol: "saml"}).EffectiveProtocol())
	require.Equal(t, SSOProtocolOAuth2, (&SSOConfig{Protocol: "oauth2"}).EffectiveProtocol())
	require.Equal(t, SSOProtocolOAuth2, (&SSOConfig{Protocol: " OAuth2 "}).EffectiveProtocol())
}

func TestIdentityIssuer(t *testing.T) {
	var nilConfig *SSOConfig
	require.Empty(t, nilConfig.IdentityIssuer())

	oidc := enabledConfig()
	require.Equal(t, "https://logto.example.com/oidc", oidc.IdentityIssuer())

	withIssuer := oauth2Config()
	withIssuer.IssuerURL = "https://ghe.example.com/"
	require.Equal(t, "https://ghe.example.com", withIssuer.IdentityIssuer())

	fromAuthorization := oauth2Config()
	fromAuthorization.AuthorizationURL = "https://github.com/login/oauth/authorize?x=1"
	require.Equal(t, "https://github.com", fromAuthorization.IdentityIssuer())

	relative := oauth2Config()
	relative.AuthorizationURL = "/authorize"
	require.Empty(t, relative.IdentityIssuer())

	unparsable := oauth2Config()
	unparsable.AuthorizationURL = "://bad"
	require.Empty(t, unparsable.IdentityIssuer())

	stored := oauth2Config()
	stored.AuthorizationURL = "https://github.com/login/oauth/authorize"
	stored.IdentityNamespace = "https://logto.example.com/oidc"
	require.Equal(t, "https://logto.example.com/oidc", stored.IdentityIssuer(), "a saved namespace survives a protocol switch")

	unsaved := oauth2Config()
	unsaved.EnsureIdentityNamespace()
	require.Equal(t, "https://github.com", unsaved.IdentityNamespace)
	unsaved.Protocol = SSOProtocolOIDC
	unsaved.IssuerURL = ""
	require.Equal(t, "https://github.com", unsaved.IdentityIssuer())
}

func TestEffectiveScopesOAuth2(t *testing.T) {
	require.Nil(t, oauth2Config().EffectiveScopes(), "OIDC defaults must not apply to OAuth 2.0")
	cfg := oauth2Config()
	cfg.Scopes = []string{"read:user"}
	require.Equal(t, []string{"read:user"}, cfg.EffectiveScopes())
}

func TestValidateSSOConfigProtocol(t *testing.T) {
	cfg := enabledConfig()
	cfg.Protocol = "saml"
	require.EqualError(t, ValidateSSOConfig(cfg), `protocol must be "oidc" or "oauth2"`)

	// A disabled document still checks the protocol value.
	disabled := &SSOConfig{Protocol: "ldap"}
	require.Error(t, ValidateSSOConfig(disabled))

	normalized := &SSOConfig{Protocol: " OAuth2 "}
	require.NoError(t, ValidateSSOConfig(normalized))
	require.Equal(t, SSOProtocolOAuth2, normalized.Protocol)

	empty := &SSOConfig{}
	require.NoError(t, ValidateSSOConfig(empty))
	require.Empty(t, empty.Protocol)
}

func TestValidateSSOConfigOAuth2(t *testing.T) {
	require.NoError(t, ValidateSSOConfig(oauth2Config()), "issuer_url is optional for OAuth 2.0")

	withIssuer := oauth2Config()
	withIssuer.IssuerURL = "https://ghe.example.com/"
	require.NoError(t, ValidateSSOConfig(withIssuer))
	require.Equal(t, "https://ghe.example.com", withIssuer.IssuerURL)

	noAuthorization := oauth2Config()
	noAuthorization.AuthorizationURL = ""
	require.ErrorContains(t, ValidateSSOConfig(noAuthorization), "authorization_url is required when OAuth 2.0 SSO is enabled")

	noToken := oauth2Config()
	noToken.TokenURL = ""
	require.ErrorContains(t, ValidateSSOConfig(noToken), "token_url is required when OAuth 2.0 SSO is enabled")

	noUserInfo := oauth2Config()
	noUserInfo.UserInfoURL = ""
	require.ErrorContains(t, ValidateSSOConfig(noUserInfo), "userinfo_url is required when OAuth 2.0 SSO is enabled")

	noSecret := oauth2Config()
	noSecret.ClientSecret = ""
	require.ErrorContains(t, ValidateSSOConfig(noSecret), "client_secret")

	noClient := oauth2Config()
	noClient.ClientID = " "
	require.ErrorContains(t, ValidateSSOConfig(noClient), "client_id")

	badToken := oauth2Config()
	badToken.TokenURL = "ftp://github.com/token"
	require.ErrorContains(t, ValidateSSOConfig(badToken), "token_url must be an absolute http(s) URL")

	relativeUserInfo := oauth2Config()
	relativeUserInfo.UserInfoURL = "/user"
	require.ErrorContains(t, ValidateSSOConfig(relativeUserInfo), "userinfo_url must be an absolute http(s) URL")

	badAuthorization := oauth2Config()
	badAuthorization.AuthorizationURL = "github.com/authorize"
	require.ErrorContains(t, ValidateSSOConfig(badAuthorization), "authorization_url must be an absolute http(s) URL")

	// A disabled OAuth 2.0 document may leave its endpoints empty.
	disabled := &SSOConfig{Protocol: "oauth2"}
	require.NoError(t, ValidateSSOConfig(disabled))
}

func TestValidateSSOConfigOIDCStillRequiresIssuer(t *testing.T) {
	cfg := enabledConfig()
	cfg.IssuerURL = ""
	require.ErrorContains(t, ValidateSSOConfig(cfg), "issuer_url is required when SSO is enabled")
}
