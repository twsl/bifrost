# twsl-plugins

Pure plugins for the twsl edition: code that could run on an **unmodified**
Bifrost.

A plugin belongs here when it:

- depends only on `core/` and `framework/` packages (the plugin interfaces and
  the stores or helpers it needs), never on `transports/`;
- implements a plugin hook interface (`LLMPlugin`, `MCPPlugin`, `A2APlugin`,
  `RelayPlugin`, `HTTPTransportPlugin`, `ObservabilityPlugin`);
- needs no OSS edit, no route and no edition server.

Anything that needs the edition server, a private route, a config-store table,
a migration, auth wiring or a handler belongs in the sibling
[`twsl`](../twsl) module instead.

No OSS module imports this module. The edition composition root
(`twsl/cmd/bifrost-http`) imports it and registers each plugin's factory on the
OSS server through the plugin factory seam.

## Plugins

- `opencodesession` — an `LLMPlugin` that gives requests routed to the built-in
  `opencode-go`/`opencode-zen` providers a stable per-conversation identity,
  which the OpenCode provider sends upstream as `x-opencode-session`.
- `plugins/modelsdevpricing` — a background-only plugin that writes datasheet
  pricing overrides from the models.dev catalog for the models the configured
  providers can serve. It is enabled by default; `twsl/boot` registers it and
  the server's catalog-changed hook asks it to re-sync after admin changes.
