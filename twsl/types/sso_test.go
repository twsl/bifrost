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
