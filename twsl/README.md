# twsl

The thin edition layer over the OSS Bifrost server.

- `cmd/bifrost-http` is the composition root: it builds the OSS server and
  registers edition behaviour through the exported seams.
- `config` loads `twsl.json` next to `config.json` (override with `TWSL_CONFIG`):
  edition-only settings, decoded per section. They are never added to OSS
  `lib.Config` or `transports/config.schema.json`.
- `boot` holds the load-time registrations (plugin factories, route
  registrars), the Go counterpart of `ui/app/twsl/lib/registrations/*`.

Pure plugins live in the sibling [`twsl-plugins`](../twsl-plugins) module. A
feature that needs the edition server, a private route, a table, a migration
or auth wiring lives here. `plugins/cliproxyapi` is one such feature: it serves
CLIProxyAPI management routes from governance state: `boot.New` registers its
plugin factory and `boot.Edition.RegisterRoutes` installs its endpoints.
`plugins/circuitbreaker` watches provider response headers and reroutes a
provider/model pair to its fallback while its circuit is open. Its seed
policies come from the `circuit_breaker` section of `twsl.json`; the admin API
then owns the document in the edition's config-store table.

Rules:

- No OSS module imports this module.
- OSS edits are seams only: a hook with a no-op default and a test proving OSS
  behaviour is unchanged.
- Do not set `BifrostContextKeyIsEnterprise` unless the edition replaces the
  OSS governance, prompts and auth stack; it disables those OSS plugins.

## SSO and user provisioning (OIDC)

The edition signs users in through any OpenID Connect provider (Logto, Keycloak,
Okta, Entra ID, ...) and provisions a dashboard user for each identity. The
settings are one document in the `sso_config` table; `twsl.json` seeds it on a
fresh database and the admin API (`/api/sso/config`) owns it afterwards.

```json
{
	"sso": {
		"enabled": true,
		"issuer_url": "https://your-tenant.logto.app/oidc",
		"client_id": "your-web-app-id",
		"client_secret": "env.BIFROST_SSO_CLIENT_SECRET",
		"scopes": ["openid", "profile", "email", "offline_access"],
		"trusted_networks": ["10.0.0.0/8"],
		"claims": { "groups": "roles" },
		"admin_roles": ["bifrost-admin"],
		"default_role": "member",
		"auto_provision": true,
		"allow_password_login": true
	}
}
```

- Register `https://<dashboard>/api/sso/callback` as the redirect URI on the
  provider (or set `redirect_url` to the exact registered value). The default is
  derived from the request, including `server.base_path`.
- `offline_access` makes the provider issue a refresh token; the dashboard
  refreshes the IdP session behind a live dashboard session with
  `POST /api/sso/refresh`.
- A private/self-hosted IdP is reachable only when its network is listed in
  `trusted_networks`; metadata and link-local addresses stay blocked.
- The callback validates the ID token against the provider's JWKS, checks the
  issuer, audience, expiry and nonce, and then creates the same OSS dashboard
  session the password login creates, so the existing auth middleware accepts it
  unchanged.
- `allow_password_login` defaults to true, so a provider outage cannot lock the
  administrator out.
- The authenticated user directory is `/api/users` (list), `/api/users/{id}`
  (get, patch, delete) and `/api/users/me`. Deactivating or deleting a user
  revokes their dashboard sessions.
- Roles are enforced on the edition's SSO and user endpoints. The OSS
  management API still accepts any valid dashboard session, so a member can
  reach it until the RBAC matrix replaces that check.

The UI lives in `ui/app/twsl`: `components/scim/scimView.tsx` is the provider
settings page and `components/user-groups/usersView.tsx` the user directory.
Build the edition UI with `BIFROST_UI_EDITION=twsl` set for Vite, e.g.
`cd ui && BIFROST_UI_EDITION=twsl bunx vite build`.
