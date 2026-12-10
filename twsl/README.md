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
or auth wiring lives here.

Rules:

- No OSS module imports this module.
- OSS edits are seams only: a hook with a no-op default and a test proving OSS
  behaviour is unchanged.
- Do not set `BifrostContextKeyIsEnterprise` unless the edition replaces the
  OSS governance, prompts and auth stack; it disables those OSS plugins.
