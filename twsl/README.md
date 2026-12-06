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

Provider policies are defaults. A key policy replaces its provider default. When a
config store is available and the provider appears in the plugin's `config.providers`,
the provider key form saves an explicit opt-in or
opt-out in the edition's preference table. That choice takes precedence over the
policy's `enabled` setting. Key preferences saved on one node apply immediately
on that node and load on other nodes at boot.

The edition reports per-window usage, limits, reset times, and provider status
in the key editor. OpenCode rolling, weekly, and monthly quotas are supported.
DeepSeek uses its balance endpoint. Perplexity requires a console session cookie
configured as an environment reference such as `env.PERPLEXITY_SESSION_COOKIE`.
For a generic source, configure `source: "generic"` and an operator-trusted
`endpoint` returning a JSON `windows` array. The plugin sends the provider key
to the configured endpoint.

The default mode mirrors provider usage. For `remaining` and `prepaid`, the
plugin also estimates local usage after the last refresh when the window units
match `usage_type`. Dollar estimates apply to USD windows. Prepaid limits have
no time-based reset. Refresh checks run every five seconds and fetch at most once
per key per check. Until the first successful fetch, a key remains eligible.
Fetch failures retain the previous reading and are shown in the key editor.

Usage snapshots and local counters are held per node and rebuilt by polling after
startup. The edition can exclude exhausted keys from inference while preserving
the key restrictions set by governance. These windows are managed in the key
editor and through `/api/provider-usage-budgets/{keyID}`.
