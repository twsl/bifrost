# twsl

The thin edition layer over the OSS Bifrost server.

- `cmd/bifrost-http` is the composition root: it builds the OSS server and
  registers edition behaviour through the exported seams.
- Both editions read the same `config.json`. Edition plugins take their
  settings from their own plugin entries there, through `lib.Config`; there is
  no separate edition config file.
- `boot` holds the load-time registrations (plugin factories, route
  registrars), the Go counterpart of `ui/app/twsl/lib/registrations/*`.

Pure plugins live in the sibling [`twsl-plugins`](../twsl-plugins) module. A
feature that needs the edition server, a private route, a table, a migration
or auth wiring lives here. `plugins/cliproxyapi` is one such feature: it serves
CLIProxyAPI management routes from governance state: `boot.New` registers its
plugin factory and `boot.Edition.RegisterRoutes` installs its endpoints.
`plugins/circuitbreaker` watches provider response headers and reroutes a
provider/model pair to its fallback while its circuit is open. Its seed
policies come from the `circuit-breaker` entry in `config.json`; the admin API
then owns the document in the edition's config-store table.

`twsl-plugins/opencodesession` supplies a per-conversation identity for the
built-in `opencode-go` and `opencode-zen` providers, including requests that
fall back to them. Bifrost's OpenCode provider turns that identity into the
upstream `x-opencode-session` header. Clients that do not send a stable session
header (for example VS Code GitHub Copilot Chat) get an identity derived from
the first user message, sorted tool names and model; later turns, history
trimming and tool ordering leave it unchanged. An explicit `x-bf-session-id`,
harness session header or client-sent `x-opencode-session` always wins.

The plugin is enabled by default and appears in the dashboard's Plugins page.
Boot seeds an enabled plugin row when none exists, so the toggle shows on;
disabling it there or with a `config.json` entry whose `enabled` is `false`
turns it off. Optional settings under `config`:

```json
{
  "plugins": [
    {
      "name": "opencode-session",
      "enabled": true,
      "config": {
        "prefix": "ses_",
        "max_anchor_len": 2048,
        "disable_derivation": false
      }
    }
  ]
}
```

Rules:

- No OSS module imports this module.
- OSS edits are seams only: a hook with a no-op default and a test proving OSS
  behaviour is unchanged.
- Do not set `BifrostContextKeyIsEnterprise` unless the edition replaces the
  OSS governance, prompts and auth stack; it disables those OSS plugins.

## Provider usage budgets

Run `make build-twsl` with the UI dependencies installed to build the edition
binary with its dashboard. API-only Go builds omit the dashboard assets.

Enable the edition plugin with a `plugins` entry in `config.json`.

```json
{
  "plugins": [
    {
      "name": "provider-usage-budget",
      "enabled": true,
      "config": {
        "providers": {
          "opencode-go": { "enabled": true, "refresh_interval_seconds": 60, "refresh_after_requests": 20 }
        },
        "keys": {
          "example-deepseek-key-id": { "enabled": true, "mode": "prepaid", "usage_type": "dollars" }
        }
      }
    }
  ]
}
```

Provider policies are defaults. A key policy replaces its provider default. With a
config store and a supported source, enable **Usage-synced budget** in the provider
key editor and save. Open the provider's configuration and select **Budgets** to
see its enabled key budgets. Disabling a key budget removes its entry. Key
preferences saved on one node apply immediately there and load on other nodes at boot.

The edition reports per-window usage, limits, reset times, and provider status.
OpenCode rolling, weekly, and monthly quotas are supported. DeepSeek uses its
balance endpoint. Perplexity requires a console session cookie configured as an
environment reference such as `env.PERPLEXITY_SESSION_COOKIE`. For a generic source,
configure `source: "generic"` and an operator-trusted `endpoint` returning a JSON
`windows` array. The plugin sends the provider key to that endpoint. A generic
prepaid balance can use a window named `balance` with `used` holding the current
balance, a currency or quota unit, and a zero or omitted `limit`.

The default `mirror` mode (also called `usage`) uses the provider's figures.
It schedules a refresh after a request, coalesced by the five-second polling
cycle. Set `refresh_after_requests` to refresh after a larger number of requests.
In `remaining` and `prepaid` modes, completed requests update the local estimate
as soon as they finish. These modes understand request counts, tokens, and USD
spend, and use all three when `usage_type` is omitted. Set `usage_type` to
`requests`, `tokens`, or `dollars` to track and enforce just that unit locally.
Prepaid limits have no time-based reset. Local estimates are reconciled on the
configured refresh interval, or at the optional request threshold. Failed
refreshes retain the last reading. The key stays eligible until its first
successful reading.

The edition can exclude exhausted keys from inference while preserving governance
key restrictions. Usage snapshots and local counters are held per node and rebuilt
by polling after startup. The APIs are `GET /api/provider-usage-budgets?provider=...`
for the list and `GET` or `PUT /api/provider-usage-budgets/{keyID}` for a key.

## Rotation groups

The `rotation-groups` plugin turns a model alias into a virtual provider backed by
nested groups of provider/model/key targets. It is an additive edition plugin: no
OSS routing rule is required. The alias is the `model` the caller sends, and the
plugin marks the request as rotating so session affinity and the TWSL health
gates treat every group member as a rotation target.

```json
{
  "plugins": [
    {
      "name": "rotation-groups",
      "enabled": true,
      "config": {
        "rules": [
          {
            "model": "team-flash",
            "strategy": "ordered",
            "groups": [
              {
                "name": "opencode-subscription",
                "strategy": "ordered",
                "weight": 0.9,
                "members": [
                  { "provider": "opencode-go", "model": "flash", "key_name": "sub-1", "weight": 1 },
                  { "provider": "opencode-go", "model": "flash", "key_name": "sub-2", "weight": 0.9 },
                  { "provider": "opencode-go", "model": "flash", "key_name": "sub-3", "weight": 0.8 }
                ]
              },
              {
                "name": "deepseek-prepaid",
                "strategy": "weighted",
                "weight": 0.1,
                "members": [
                  { "provider": "deepseek", "model": "deepseek-chat", "key_name": "prepaid-1", "weight": 1 },
                  { "provider": "deepseek", "model": "deepseek-reasoner", "key_name": "prepaid-2", "weight": 1 }
                ]
              }
            ]
          }
        ]
      }
    }
  ]
}
```

`strategy` at the rule level orders groups against one another; `strategy` on a
group orders its own members. Both accept `ordered` (always start from the
highest-weight member, ties resolved by provider/model/key ID) and `weighted`
(random primary proportional to weight, then the rest in descending weight
order). Omitting `strategy` means `ordered`. A rule with model `"*"` applies to
every rotating request that has no exact rule.

Each member names a real provider and model. Pin one key with `key_id` (its UUID)
or `key_name` (resolved against the provider's current keys on every request);
omit both to use that provider's eligible key pool. The chosen primary is the request's first
attempt; every other member becomes a fallback in the resulting order. Session
affinity keeps a conversation on the member that served it, and the circuit
breaker and usage budgets skip members whose key is cooling down or exhausted.
Circuit-breaker cooldowns are per gateway process; a peer node learns a member is
unhealthy only from its own failures.

This matches the "subscriptions first, prepaid second" pattern: the opencode
group is ordered first, and the deepseek group is weighted among its own keys and
reached only after the subscription members. To mix groups by weight instead of
in a fixed order, set the rule's `strategy` to `weighted` and tune each group's
`weight`.

### Validated setup: subscriptions first, prepaid second

[rotation-groups-config.json](examples/rotation-groups-config.json) is a complete,
tested `plugins` section for the case of three OpenCode subscription keys and two
prepaid DeepSeek keys across four `flash` and five `deepseek-*` models:

- `team-flash` is the virtual-model alias the client sends.
- The **rule** is `ordered`: the OpenCode group is always tried before DeepSeek.
- The **OpenCode group** is `ordered`, so its three keys are used in descending
  weight order (and the next model after them). Change it to `weighted` with
  equal member weights to use all three keys equally instead.
- The **DeepSeek group** is `weighted`, so its two keys share traffic equally;
  change it to `ordered` to drain one key before the other.
- Setting the rule to `weighted` mixes the two **groups** by their weights while
  leaving each group's own member strategy intact.
- `circuit-breaker` policies cool a provider/model on a 429 or a quota/balance
  header and take the cooldown from `retry-after-ms` when the upstream supplies
  it, otherwise `default_cooldown` (30s). The automatic rotation path also cools
  a single key whenever a failed attempt reports `quota` or `rate_limit`.
- `provider-usage-budget` entries register all five keys; exhausted prepaid or
  request budgets short-circuit that member with a fallback-eligible 429.

Copy the `plugins` array into `config.json` as a one-time seed, replace the
example key names and model IDs with yours, and restart. The stored document then
owns the rules: use **Models → Virtual Providers** in the dashboard to add, edit
and delete aliases without editing `config.json` or restarting, or call
`GET/POST /api/rotation-groups` and `PUT/DELETE /api/rotation-groups/{model}`.
A client sends `model: "team-flash"` and reuses `x-bf-session-id` for a
conversation. `/api/plugins` does not reload this compiled-in plugin; the
rotation-groups endpoints are its only management surface.

Run the checks that pin this setup:

```bash
GOTOOLCHAIN=go1.27.4 go test ./twsl/plugins/rotation -run TestValidatedSubscriptionFirstScenario -count=1
GOTOOLCHAIN=go1.27.4 go test ./twsl/plugins/circuitbreaker -run TestRotationGroupChainCoolsAFailedMember -count=1
```

The first test parses the example, checks the ordered/weighted strategies and
chain order; the second builds the group chain, cools one key through a reported
quota failure, and verifies the next member stays usable.

The example was also validated against a live gateway with a 429-scripted
upstream: the first request tried the OpenCode members before landing on a
DeepSeek key, a second request with the same session id stayed on that key, and a
fresh session skipped the cooled OpenCode members entirely. Quota and rejected
credential failures cool the key for **every model of that provider** (a charge
or account failure is not model-specific); rate limits cool only the model that
was refused. A key named in the budget plugin can also be keyed by name instead
of its generated ID, so the example's budgets are registered as written.

## SSO and user provisioning (OIDC)

The edition signs users in through any OpenID Connect provider (Logto, Keycloak,
Okta, Entra ID, ...) and provisions a dashboard user for each identity. The
settings are one document in the `sso_config` table; an `sso` entry in
`config.json` seeds it on a fresh database and the admin API (`/api/sso/config`)
owns it afterwards.

```json
{
  "plugins": [
    {
      "name": "sso",
      "enabled": true,
      "config": {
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
  ]
}
```

- The entry is a seed document, not a plugin: boot hides it from the plugin
  loader and only reads it when the `sso_config` row does not exist yet.
  `enabled: false` on the entry skips the seed; an existing document is never
  overwritten.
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
Build the edition binary with `make build-twsl`, which builds the UI into the
edition's embed directory.
