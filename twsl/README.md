# twsl

The thin edition layer over the OSS Bifrost server.

- `cmd/bifrost-http` is the composition root: it builds the OSS server and
  registers edition behaviour through the exported seams.
- Both editions read the same `config.json`. Edition plugins take their
  settings from their own plugin entries there, through `lib.Config`; there is
  no separate edition config file.
- `boot` holds the load-time registrations (plugin factories, route
  registrars), the Go counterpart of `ui/app/twsl/lib/registrations/*`.

Pure plugins live in the sibling [`twsl-plugins`](../twsl-plugins) module.
`twsl-plugins/modelsdevpricing` is a background sync that writes
datasheet pricing overrides from the models.dev catalog; `boot` registers it,
and the OSS server's catalog-changed hook asks it to re-sync after an admin
changes the live model catalog. A feature that needs the edition server, a
private route, a table, a migration or auth wiring lives here. `plugins/cliproxyapi` is one such feature: it serves
CLIProxyAPI management routes from governance state: `boot.New` registers its
plugin factory and `boot.Edition.RegisterRoutes` installs its endpoints.
`plugins/circuitbreaker` watches provider response headers and reroutes a
provider/model pair to its fallback while its circuit is open. Its seed
policies come from the `circuit-breaker` entry in `config.json`; the admin API
then owns the document in the edition's config-store table.

`plugins/authproviders` adds subscription authorization for the `anthropic`
and `openai` providers, using dario's login logic for both. A `claude` login
uses PKCE with dario's copy-and-paste redirect
(`https://platform.claude.com/oauth/code/callback`); a `codex` login uses
dario's Codex CLI PKCE authorization code with the loopback redirect URI. Both
let the browser be on a different machine from the gateway. State and verifier
are 32 random bytes, Claude refreshes carry only the grant/token/client id,
and a refresh runs 30 minutes before expiry with dario's three attempts, 2s/4s
backoff, 60s cooldown after failure and fail-fast on 401/403/`invalid_grant`.
A failed refresh keeps serving the current token. Tokens and rotating refresh
tokens live in the edition's `auth_accounts` table; refreshes are single-flight
per token so a peer holding the same credential cannot invalidate it. This could not be a pure
`twsl-plugins` plugin: a sign-in needs edition-owned routes and a config-store
table, which only the `twsl` composition root can register. The OAuth engine
itself has no transport dependency and is tested against fake endpoints.

An operator normally signs in from the provider key form, like Copilot's
"Sign in with GitHub": on an `anthropic` or `openai` key (including custom
providers built on them) the form shows a subscription sign-in section. Both
flows show the authorization link and a field for the pasted `code#state`
(Claude renders the code on its page; Codex leaves it in the browser address
bar). The paste field accepts `code#state`, a bare code, or the whole validation
URL copied from the address bar. On success the form records
a `twsl-auth:<account-id>` marker as the key's value (and the account's email
as its name when unnamed), so saving the form creates an ordinary provider key
that references the server-side account instead of carrying a token that would
expire within hours. The same flows are available through the management API:

| Method and path | Body | Result |
|---|---|---|
| `POST /api/auth-providers/{claude\|anthropic}/sign-in` | none | `authorize_url`, `state` (open the URL, paste `code#state` into complete) |
| `POST /api/auth-providers/{claude\|anthropic}/sign-in/complete` | `{"state","code"}` | the saved account, never its tokens |
| `POST /api/auth-providers/{codex\|openai}/sign-in` | none | `authorize_url`, `state` (paste `code#state` into complete) |
| `POST /api/auth-providers/{codex\|openai}/sign-in/complete` | `{"state","code"}` | the saved account, never its tokens |
| `GET /api/auth-providers/{provider}/accounts` | none | credential-free account list |
| `PATCH`, `DELETE /api/auth-providers/{provider}/accounts/{id}` | `{"enabled":bool}` for PATCH | enable/disable or remove an account |

At inference time a request uses a subscription account when the caller pins
one (`x-bf-auth-account: <id>`, or `x-bf-auth-kind: claude|codex` for the first
enabled account of that kind), when it pins the subscription provider key
(`x-bf-api-key-id` / `x-bf-api-key-name` naming the key the sign-in created),
or when every enabled key of the provider is a subscription reference to one
account. A mixed key pool therefore keeps serving its plain API keys to
callers that do not pin the subscription key, and pinning an API key always
wins over a subscription. A Claude account is injected as an OAuth bearer
with dario's Claude Code identity headers: the forced `oauth-2025-04-20` beta,
`x-app: cli`, `anthropic-version`, `x-claude-code-session-id` (stable per
account) and a fresh `x-client-request-id` per attempt. A Codex
account is injected as a direct key whose bearer token the `openai` provider
sends. Codex needs the OpenAI provider pointed at its backend, for example a
custom provider `codex` with `base_provider_type: openai` and
`network_config.base_url: https://chatgpt.com/backend-api/codex`; set
`codex_provider: "codex"` in this plugin's `config.json` entry when using one.

```json
{
  "plugins": [
    {
      "name": "auth-providers",
      "enabled": true,
      "config": {
        "claude_provider": "anthropic",
        "codex_provider": "openai"
      }
    }
  ]
}
```

The entry is optional and an absent entry leaves the plugin on; a config store
and live store are required. `enabled: false` or a gateway with no config store
skips it. Tokens are stored in the config-store database and are never returned
by the API; the account list exposes only identity and expiry. A failed refresh
keeps the previous token and marks the account
`refresh_failed` with a redacted error, so an operator can re-authenticate.

`twsl-plugins/opencodesession` supplies a per-conversation identity for the
built-in `opencode-go` and `opencode-zen` providers, including requests that
fall back to them. Bifrost's OpenCode provider turns that identity into the
upstream `x-opencode-session` header. Clients that do not send a stable session
header (for example VS Code GitHub Copilot Chat) get an identity derived from
the first system prompt, the first user message, the sorted tool definitions
(name, description and parameters) and model; later turns, history trimming
and tool ordering leave it unchanged. The derived identity is not a request
session ID, so it never activates session affinity (provider/key pinning); it
is only used for the upstream `x-opencode-session` header. An explicit
`x-bf-session-id`, harness session header or client-sent `x-opencode-session`
always wins. Two requests identical in system prompt, first user message,
tools and model derive the same session by design — with no conversation
identifier there is nothing to tell them apart.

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

The plugin loads by default; a `plugins` entry with `"enabled": false` turns it
off. Optional policies go in its `config.json` entry.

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

Provider policies are defaults. A key policy replaces its provider default.
Providers with a built-in source (OpenCode, DeepSeek, Perplexity, GitHub Copilot)
or a `config.json` policy show a **Usage-synced budgets & limits** switch at the top
of the provider's **Governance** tab. It is on by default for a configured
provider whose source is usable, unless a provider preference or its
`config.json` policy turns it off. While it is on, every key of the provider is
on by default; the
**Usage-synced budget** switch after **Content logging** in the key editor and
the add-key dialog turns one key off. While the provider switch is off, the key
switch is disabled and no key has a budget. Switching needs a config store.
Open the provider's configuration and select **Budgets** to see its key budgets.
Preferences saved on one node apply immediately there and load on other nodes at
boot.

The edition reports per-window usage, limits, reset times, and provider status.
OpenCode rolling, weekly, and monthly quotas are supported. DeepSeek uses its
balance endpoint. Perplexity requires a console session cookie configured as an
environment reference such as `env.PERPLEXITY_SESSION_COOKIE`: the console balance
endpoint and the `www.perplexity.ai/rest/rate-limit/all` consumer quotas both
take that session cookie, and neither accepts the provider API key (the key is
ignored by the www endpoint and refused by the console), so an API-key-only
Perplexity provider has no polled source. The www fetch resolves the session's
user id from `/api/auth/session` and sends it as `x-pplx-account` with the
versioned `x-app-apiclient`/`x-app-apiversion` headers; without the account
header that endpoint answers the anonymous quotas (every remaining count zero).
Enterprise organizations can instead configure the Analytics API key
(`analytics_api_key`, e.g. `env.PERPLEXITY_ANALYTICS_API_KEY` — the separate
org-scoped analytics key, never the standard provider key, which it refuses):
the plugin then also reads organization credit and query usage for the last
seven complete days, with the per-model credit breakdown. Analytics reports
usage only, never remaining limits, so those windows are informational unless a
local `remaining`/`prepaid` policy consumes them. Its usage-tier limits are
likewise not exposed by any endpoint; they are enforced from its responses
instead (below).
For a generic source, configure `source: "generic"` and an operator-trusted
`endpoint` returning a JSON `windows` array. The plugin sends the provider key to
that endpoint. A generic prepaid balance can use a window named `balance` with
`used` holding the current balance, a currency or quota unit, and a zero or
omitted `limit`.

On every completed attempt of an enabled budget the plugin also saves what the
provider's response headers say, per provider key: the rate-limit windows
(`x-ratelimit-limit`/`-remaining`/`-used`/`-reset` and the `-requests`/`-tokens`
and Anthropic spellings, with resets as Unix seconds, RFC 3339 times, or
durations) merge into the key's snapshot, fresher than the polled reading, and a
refusal's wait — the retry hint core stamped on the error, else `retry-after-ms`,
else `Retry-After` seconds or an HTTP date, clamped to 1s–24h — is saved as a
cooldown. A quota refusal parks the key for every model; a rate-limit refusal
parks it only for the refused model; a successful response whose remaining count
is zero parks it until the window's reset. While a cooldown runs the key is
exhausted: direct requests are refused with a fallback-eligible 429 and virtual
providers leave it out of rotation. The status API reports the active cooldown
as `cooldown` with its `until`, `source` header, and scope. Cooldowns and
header windows are per-node live-store state, rebuilt from responses after a
restart, like the polled readings.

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
by polling after startup. The APIs are `GET /api/provider-usage-budgets` for the
list, `GET`, `PUT` or `DELETE /api/provider-usage-budgets/{keyID}` for a key
(`POST /api/provider-usage-budgets/{keyID}/refresh` fetches its usage now), and
`GET` or `PUT /api/provider-usage-budgets/providers/{provider}` for the provider switch.
The list covers every provider's keys, or only one provider's keys with
`?provider=...`. Add `enabled=true` to keep only the keys whose budget is on.
`DELETE` on a key turns its switch off, the same as a `PUT` with `enabled` set to
`false`. Each budget reports its provider, its resolved `source`, its
`refresh_interval_seconds` and `refresh_after_requests`, and `last_attempt_at` once
the first reading was fetched. Deleting a provider or a key removes the saved
switches for that provider or key, so a later key with the same ID starts from the
defaults.

## Virtual providers

A virtual provider is a named provider with no keys or network settings of its
own. It routes each request to a list of entries, and every entry points at real
providers. Register one from **Providers → Add provider → Virtual provider**: the
dialog asks only for a name and a blueprint, and the new provider starts with no
entries. Then add models from its page with **Add model**: each model is registered
with a name, like a key on a regular provider, and holds a named list of members,
each with its own provider, model, optional key and weight. On an auto provider,
the **Refresh model list** button beside it instead merges the catalog's current
proposal into the stored entries: a model now served by more than one provider
appears, while a disabled entry and edits on a surviving group are kept. Manual
providers have no refresh button.

The **auto blueprint** proposes the entries instead. The dialog previews the
proposal (`GET /api/virtual-providers/proposal?blueprint=auto`), which searches
the model catalog for model names served by more than one configured provider
once known provider prefixes are stripped — `gpt-4o` from OpenAI and
`openai/gpt-4o` from OpenRouter group together — and turns each serving model
into one ordered group entry per stripped name holding every provider that
serves it, each member answering only that name. A `-free` (or `:free`)
variant joins the group of its base name and is placed first in that group,
ahead of the paid models, and the group's ordered strategy keeps it there.
The proposed provider is named `auto` unless you choose another name, and its
strategy defaults to round-robin between the entries; pick another strategy
in the dialog or in the provider's settings to replace the default. Creating
it stores those entries like any other: edit or
delete them afterwards, and update the provider with `blueprint: "auto"` and
no entries to rebuild them from the current catalog. Providers the catalog
lists as virtual are never sources, so an auto provider cannot rotate into
itself.

Clients call it as `model: "<name>/<requested-model>"`, for example
`team-flash/gpt-4o`. A bare `model: "<name>"` also works. The
`rotation-groups` plugin, which lives in `plugins/rotation`, matches the request
and marks it as rotating, so session affinity and the circuit breaker treat every
member as a rotation target. Each name is registered as a known provider, so the
gateway splits `<name>/<model>` the same way it splits any other provider prefix.

```json
{
  "plugins": [
    {
      "name": "rotation-groups",
      "enabled": true,
      "config": {
        "providers": [
          {
            "name": "team-flash",
            "strategy": "ordered",
            "entries": [
              {
                "id": "e1",
                "type": "group",
                "name": "opencode-subscription",
                "weight": 0.9,
                "strategy": "ordered",
                "members": [
                  { "provider": "opencode-go", "model": "flash", "key_name": "sub-1", "weight": 1 },
                  { "provider": "opencode-go", "model": "flash", "key_name": "sub-2", "weight": 0.9 },
                  { "provider": "opencode-go", "model": "flash", "key_name": "sub-3", "weight": 0.8 }
                ]
              },
              {
                "id": "e2",
                "type": "group",
                "name": "deepseek-prepaid",
                "weight": 0.1,
                "strategy": "weighted",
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

The provider's `strategy` orders its entries; a group's `strategy` orders its
members. Both accept:

- `ordered`: the list order exactly as stored (the order you drag in the dashboard).
  Weights are ignored.
- `weighted`: a random primary drawn proportionally to weight, then the rest in
  descending weight order, ties in list order.
- `round-robin` (aliases `rr`, `roundrobin`): each request moves to the successor
  of the last target served, so eligible targets take turns. The cursor is
  keyed by virtual provider, requested model and level, is local to this gateway
  process, and resumes after a target leaves or re-enters the rotation.
- `weighted-round-robin` (aliases `wrr`, `weightedroundrobin`): smooth weighted
  round robin. Each target earns its weight on every request, the highest
  accumulated credit wins the next primary, and the winner is debited by the
  pool's total weight. It is proportional like `weighted` but makes no random
  draw, and credits are bounded at 32 times the pool's total weight.
- `fill-first` (aliases `ff`, `fillfirst`): the first available target is used
  until a limit takes it out of rotation, then the next one takes over. Weights
  are ignored. This is the CLIProxyAPI name for the `ordered` behaviour.

An empty strategy means `ordered`. Entries and members carry a `weight` that only
matters when their owner is `weighted` or `weighted-round-robin`; the dashboard
disables the weight column otherwise. The stateful cursors live in the live
store and reset when the provider document changes, since a settings edit
changes the candidate set and their weights.

A **model entry** names one provider and model, and may pin one key (`key_id`, the
key's UUID, or `key_name`, resolved against the provider's current keys on every
request). A **group entry** holds members, each with its own provider, model, key
and weight. An omitted key uses that provider's eligible key pool. The chosen
primary is the request's first attempt, and every other target becomes a fallback
in the resulting order. Session affinity keeps a conversation on the member that
served it, and the circuit breaker and usage budgets skip members whose key is
cooling down or exhausted. Circuit-breaker cooldowns are per gateway process; a
peer node learns a member is unhealthy only from its own failures.

**Limits.** A target that has reached a limit is left out of the rotation and
returns by itself once the limit clears. A weighted draw runs over the targets
that are left, so the share of a missing one is split by weight; a group keeps its
own weight while at least one member can serve. A limit is any of:

- a circuit-breaker cooldown, from a provider's quota or rate-limit answer or from
  a circuit-breaker policy;
- a spent usage budget on the member's key, or on every key of the provider for a
  member without a key;
- a spent budget or rate limit on the member's provider or provider and model,
  including the calling virtual key's provider config.

When every target is limited the full chain is kept, and the request fails with the
limit's own error. `GET /api/virtual-providers` reports this node's limited entries
under `limited`, and the dashboard marks them. Virtual-key limits depend on the
caller, so they do not show there.

**Deployments** are optional on any entry. Each maps a requested model to the
upstream model it runs, for example `{"fast": "gpt-4o-mini"}`. An entry with
deployments serves only the requested models it names; a group's mapping replaces
the model of every member. An entry without deployments serves any requested model
with its own configured model. A request whose model no entry serves gets no
rewritten chain.

**Model names.** A virtual provider lists the names it answers to, which are its
deployment names rather than upstream model names: each deployment key of an entry
that has deployments, the configured model of a model entry without them, and the
model of each member of a group. The names appear in the model catalog as models of
the virtual provider, marked `is_virtual`:

- `GET /api/models` and `GET /api/models/details` list them, and `provider=<name>`
  lists only that virtual provider's models. A virtual key that is not granted the
  provider does not see them.
- `GET /v1/models` lists them as `<name>/<model>` with `owned_by` set to the virtual
  provider's name. They appear on the first unfiltered page and with `provider=<name>`.

A virtual provider is reached only through its name: `<name>/<model>`, or the bare
`<name>` on its own. A bare model name such as `gpt-4o` never routes to one; it still
resolves to the real providers that serve it. Virtual providers hold no keys, so a
key filter does not narrow their models.

Documents written before this shape, with `rules` and `groups`, are converted when
they are read: each rule becomes a virtual provider, each group an entry sorted by
weight (highest first), and the old `*` rule is dropped.

This matches the "subscriptions first, prepaid second" pattern: the opencode
group is ordered first, and the deepseek group is weighted among its own keys and
reached only after the subscription members. To mix groups by weight instead of
in a fixed order, set the provider's `strategy` to `weighted` and tune each
group's `weight`.

### Validated setup: subscriptions first, prepaid second

[virtual-providers-config.json](examples/virtual-providers-config.json) is a complete,
tested `plugins` section for the case of three OpenCode subscription keys and two
prepaid DeepSeek keys across four `flash` and five `deepseek-*` models:

- `team-flash` is the virtual provider the client calls as `team-flash/<model>`.
- The **provider** is `ordered`: the OpenCode group is always tried before DeepSeek.
- The **OpenCode group** is `ordered`, so its three keys are used in list order for
  each model in turn. Change it to `weighted` with equal member weights to use all
  three keys equally instead.
- The **DeepSeek group** is `weighted`, so its two keys share traffic equally;
  change it to `ordered` to drain one key before the other.
- Setting the provider to `weighted` mixes the two **groups** by their weights while
  leaving each group's own member strategy intact.
- `circuit-breaker` policies cool a provider/model on a 429 or a quota/balance
  header and take the cooldown from the named `cooldown_header` (milliseconds,
  a duration, or a reset time), else `retry-after-ms`, else `Retry-After`
  (seconds or an HTTP date), else the rate-limit window resets, otherwise
  `default_cooldown` (30s); every hint is clamped to 24h. Several policies may
  share one provider/model route, and each is evaluated on its own. A policy
  may leave its fallback empty (both fields, never one): the open circuit then
  refuses the attempt with fallbacks allowed, so a virtual provider advances
  to its next target and the member is skipped while it cools. The automatic
  rotation path also cools a single key whenever a failed attempt reports
  `quota`, `rate_limit` or `timeout`, and parks the served key until its
  window reset when a response already reports zero remaining requests or
  tokens.
- `provider-usage-budget` entries register all five keys; exhausted prepaid or
  request budgets short-circuit that member with a fallback-eligible 429.

Copy the `plugins` array into `config.json` as a one-time seed, replace the
example key names and model IDs with yours, and restart. The stored document then
owns the virtual providers: use **Providers** in the dashboard to add, edit and
delete them without editing `config.json` or restarting, or call the API below.
A client sends `model: "team-flash/flash"` and reuses `x-bf-session-id` for a
conversation. `/api/plugins` does not reload this compiled-in plugin; the
virtual-providers endpoints are its only management surface.

### API

| Method and path | Body | Result |
|---|---|---|
| `GET /api/virtual-providers` | none | `{"providers": [...], "count": n, "limited": {"<name>": [{"entry_id", "limited", "total", "reason"}]}}` |
| `GET /api/virtual-providers/proposal?blueprint=auto&name=<name>` | none (`blueprint` defaults to `auto`, `name` to `auto`) | the provider the blueprint would create now, without storing it. `400` on an unknown blueprint, `501` without a model catalog |
| `POST /api/virtual-providers` | one virtual provider; `entries` may be empty. With `"blueprint": "auto"` and no entries, the entries are built from the catalog (round-robin over models shared under one stripped name) | the stored provider. `400` on a validation error, `409` when the name is taken by a virtual provider, a standard provider or a configured provider |
| `PUT /api/virtual-providers/{name}` | one virtual provider whose `name` equals the URL. `"blueprint": "auto"` with no entries rebuilds them from the catalog | the stored provider. `400` when the names differ or the body is invalid, `404` when it is missing |
| `DELETE /api/virtual-providers/{name}` | none | `{"status": "success"}`. `404` when it is missing |

Names match `^[A-Za-z0-9_-]+$`. Entry IDs are generated when omitted and must be
unique within their provider.

The document is one row, written with a versioned compare-and-swap: two nodes
editing at once cannot silently lose an update (the loser gets `409`). A write
reloads the plugin on the node that took it; peer nodes pick the change up on
their next restart, as there is no cluster gossip for this document in the OSS
build.

### Tests

Run the checks that pin this behaviour:

```bash
GOTOOLCHAIN=go1.27.4 go test ./twsl/plugins/rotation -count=1
GOTOOLCHAIN=go1.27.4 go test ./twsl/plugins/rotation -run TestValidatedSubscriptionFirstScenario -count=1
GOTOOLCHAIN=go1.27.4 go test ./twsl/plugins/circuitbreaker -run TestVirtualProviderChainCoolsAFailedMember -count=1
GOTOOLCHAIN=go1.27.4 go test ./twsl/handlers -run TestVirtualProvidersHandler -count=1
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

## SSO and user provisioning (OIDC and OAuth 2.0)

The edition signs users in through any OpenID Connect provider (Logto, Keycloak,
Okta, Entra ID, ...) or plain OAuth 2.0 provider (GitHub, ...) and provisions a
dashboard user for each identity. The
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

### OAuth 2.0 (GitHub example)

Set `protocol` to `"oauth2"` for a provider that publishes no discovery
document. The endpoints are named in the document instead of discovered:

```json
{
  "enabled": true,
  "protocol": "oauth2",
  "authorization_url": "https://github.com/login/oauth/authorize",
  "token_url": "https://github.com/login/oauth/access_token",
  "userinfo_url": "https://api.github.com/user",
  "client_id": "your-oauth-app-id",
  "client_secret": "env.BIFROST_SSO_CLIENT_SECRET",
  "scopes": ["read:user", "user:email"],
  "claims": { "subject": "id", "username": "login" },
  "auto_provision": true
}
```

- Identity comes from the userinfo endpoint, not an ID token: there is no ID
  token validation and no nonce. PKCE S256 is still sent.
- `issuer_url` is optional. It namespaces provisioned users and defaults to the
  scheme and host of `authorization_url` (`https://github.com` here).
- `identity_namespace` is the saved namespace provisioned users are keyed by.
  It is fixed on the first save, so switching `protocol` or changing the
  endpoints never re-provisions existing users under a new issuer. Omit it to
  keep the stored namespace; set it explicitly only when deliberately changing
  identity sources.
- OAuth 2.0 has no default scopes; the document must list the ones the userinfo
  endpoint needs.
- A refresh re-reads the userinfo endpoint with the new access token and
  requires the same subject, or the session ends.
- `/api/sso/discover` is OIDC-only; an OAuth 2.0 document is entered by hand.
- GitHub returns a null `email` when the user's email is private, so the
  provisioned row may have no email.

The UI lives in `ui/app/twsl`: `components/scim/scimView.tsx` is the provider
settings page and `components/user-groups/usersView.tsx` the user directory.
Build the edition binary with `make build-twsl`, which builds the UI into the
edition's embed directory.
