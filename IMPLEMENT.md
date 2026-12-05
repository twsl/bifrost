# IMPLEMENT.md — twsl OSS-style edition layer

Status: **design / implementation plan**. Nothing in this document has been applied to the tree yet.

This document explains how to carry the frontend's "inject one enterprise folder" model over to the Go
side, so that all twsl-owned features and local changes live in **one folder**, are registered like
internal plugins, and leave the OSS build unchanged when that folder is absent.

---

## 1. Goal and invariants

1. **One injected folder.** All twsl/enterprise Go code lives in a single directory at the repo root
   (this document calls it `twsl/`). It is a leaf Go module, not a set of edits scattered through
   `core/`, `framework/`, `transports/`, and `plugins/`.
2. **OSS stays compilable and behaviourally identical.** The OSS tree may contain only *seams*
   (interfaces, hook variables, exported fields, registries) and their **no-op defaults**. No OSS
   file may import `twsl/`.
3. **Registration, not forking.** twsl features register themselves at boot, the same way the
   frontend's `@enterprise/lib/registrations/*` side-effect modules call `register*` at module load.
4. **Plugins for request-path behaviour.** Self-contained features are ordinary in-process Go
   plugins (`schemas.BasePlugin` + hook interfaces), not `.so` files.
5. **Explicit seams for everything else.** Routes, database tables/migrations, auth middleware,
   handler resolvers, and the UI shell go through the exported server seams, not through plugins.
6. **Cost rule still applies.** A hook added to the request path ships with a `Benchmark*` run with
   `-benchmem` and must add only a nil/empty check to requests that do not use the feature.

---

## 2. What the code shows today

### 2.1 The frontend pattern (the thing to copy)

The frontend combines three mechanisms:

- **Injected folder / alias.** `ui/app/enterprise` is a symlink to the external `bifrost-enterprise`
  checkout. Build mode is decided by `fs.existsSync(app/enterprise)` in `ui/vite.config.mts:11`.
  `@enterprise/*` resolves to `app/enterprise/*` first, then `app/_fallbacks/enterprise/*`
  (`ui/tsconfig.json:18-20`, `ui/vite.config.mts:37-45`, `ui/vitest.config.ts:6,13`). Vite uses
  `preserveSymlinks: true` so dependencies keep resolving against the OSS `node_modules`.
- **No-op fallbacks.** `ui/app/_fallbacks/enterprise/lib/registrations/*.ts` are empty side-effect
  modules (`export {}`), and the component fallbacks are placeholder views/reducers/RBAC stubs.
- **Runtime registries.** `ui/lib/registries/*.tsx` own a typed contract plus `registerX`/`getX`
  with a safe default: `userPicker.tsx:38`, `modelLimitScopes.tsx:94`, `entityGovernance.tsx:38`,
  `logs.tsx:23`, `dashboard.tsx:33`, `liveNotices.tsx:39`, `mcpClientAccessGrants.tsx:44`.
  OSS consumers side-effect-import `@enterprise/lib/registrations/<name>` and read through the
  getter. Enterprise replaces the registration module, which calls `register*` at module load.
- `process.env.BIFROST_IS_ENTERPRISE` (`ui/vite.config.mts:49`) is the compile-time edition flag.

The three portable ideas are: **narrow typed seam with safe default**, **registration at boot before
first use**, and **all implementations in one injected folder**.

### 2.2 Go already has most of the seams

The Go code was clearly written with a downstream edition in mind:

| Concern | Where |
|---|---|
| Edition flag | `core/schemas/bifrost.go:389` `BifrostContextKeyIsEnterprise`; checked in `transports/bifrost-http/server/plugins.go:277,302` and `server/server.go:3939,4033`. Enterprise replaces prompts/governance/auth. |
| Enterprise plugin skip list | `server/server.go:73-78` (`datadog`, `bigquery`, `pubsub`, `kafka`), used at `plugins.go:418-421`. This is the existing optional connector pattern via `.so`. |
| Plugin creation | `plugins.go:49` `InstantiatePlugin`, `plugins.go:99-213` name→constructor switch, `plugins.go:258-385` fixed load order, `lib/config.go:9715` `ReloadPlugin`, `lib/config.go:9787` `SetPluginOrderInfo`. |
| Plugin contracts | `core/schemas/plugin.go:312` `BasePlugin`, `:322-517` LLM/MCP/A2A/Relay/HTTPTransport, `:574` `ConfigMarshallerPlugin`, `:601` `ObservabilityPlugin`, `:536-544` placement, `plugin_native.go:21` short-circuits. |
| Route overrides | `server/server.go:83` `Managers`, `:97-99` `GovernanceRouteOverridesProvider`; `handlers/governance.go:334,1921` `GovernanceRouteOverrides` / `RegisterRoutesWithOverrides`. |
| Edition wiring fields | `server/server.go:143` `ShellRewriter`, `:171` auth middleware, `:181-220` OAuth2 extensions, quota/assignee/business-unit/Warp resolvers. |
| Cross-cutting hooks | `core/schemas/vault.go:14-36` vault hooks; `notification.go:72-83` publisher/resolver; `modelcaps.go:18` `SetCapabilityResolver`; `core/schemas/visibility.go` `VisibilityFilterProvider`; `framework/featureflags/registry.go:21-46` `EnterpriseOnly`/`EnterpriseDefault`; `framework/configstore/migrations.go:128` `RunSingleMigration`; `core/schemas/bifrost.go:306,432,435,440,465-484,516` enterprise-set context keys. |
| UI/MCP spec seams | `handlers/ui.go:23` `ShellRewriter`; `handlers/bifrostmcp.go:43,486` served-spec seam. |
| Modules | No `go.work` is committed. `Makefile:1913-1943` generates it from `./cli ./core ./framework ./transports`, every `plugins/*/go.mod`, and `tests/cmd/*/go.mod`; builds use `GOWORK=off` unless `LOCAL=1`. |

### 2.3 Why the frontend trick cannot be copied literally

- Go has no import alias with fallback and no runtime module substitution.
- `go build ./...` does not reliably walk symlinked package directories.
- A build-tag stub pair would mean maintaining two copies of every exported symbol.
- `internal/` packages cannot be imported from a separate module (that is why
  `core/network/proxytest/proxytest.go:12` was moved out of `internal/` "so bifrost-enterprise can
  reuse it").

The Go equivalent is therefore: **a leaf module + explicit registration from its `init()`/main**,
with OSS-side no-op defaults. That preserves all three frontend invariants and adds compile-time
safety.

---

## 3. Target layout

```
<repo>/
├── core/ framework/ transports/ plugins/ ui/     # untouched OSS (except the seams in §4)
├── Makefile                                       # + optional twsl workspace injection (§4.3)
└── twsl/                                          # THE injected folder (separate Go module)
    ├── go.mod
    ├── cmd/bifrost-http/main.go                   # composition root
    ├── boot/
    │   └── registrations.go                       # init(): wire every seam, register plugin factories
    ├── plugins/
    │   ├── registry.go                            # RegisterPluginFactory(...) calls
    │   ├── guardrails/
    │   ├── loadbalancer/
    │   ├── <feature>/
    │   └── connectors/                            # datadog, bigquery, pubsub, kafka (.so if optional)
    ├── handlers/                                  # twsl-only routes / route overrides
    ├── tables/  migrations/                       # config-store tables + gormigrate migrations
    ├── auth/                                      # SCIM, RBAC, SSO, OAuth2Extensions
    └── enterprise-ui/                             # the existing ui/app/enterprise symlink target
```

Naming: `twsl/` is the folder; module path is a placeholder — use something like
`github.com/twsl/bifrost/twsl` or `github.com/maximhq/bifrost/twsl` and keep it consistent in
`go.mod`, `go.work`, and imports.

---

## 4. OSS-side changes (keep this list small)

### 4.1 Internal plugin factory registry — new file `transports/bifrost-http/server/pluginfactory.go`

```go
package server

import (
    "context"
    "fmt"
    "sync"

    "github.com/maximhq/bifrost/core/schemas"
    "github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// PluginFactory builds a plugin that is compiled into this binary. Downstream
// editions register factories at init time; the OSS build registers none.
type PluginFactory func(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error)

type pluginFactoryEntry struct {
    factory   PluginFactory
    placement schemas.PluginPlacement
    order     int
}

var (
    pluginFactoriesMu sync.RWMutex
    pluginFactories   = map[string]pluginFactoryEntry{}
)

// RegisterPluginFactory makes name available to built-in plugin loading.
// Registration must happen before BifrostHTTPServer.Bootstrap.
func RegisterPluginFactory(name string, f PluginFactory, placement schemas.PluginPlacement, order int) error {
    if name == "" || f == nil {
        return fmt.Errorf("plugin factory requires a name and a factory")
    }
    pluginFactoriesMu.Lock()
    defer pluginFactoriesMu.Unlock()
    if _, exists := pluginFactories[name]; exists {
        return fmt.Errorf("plugin factory %q already registered", name)
    }
    pluginFactories[name] = pluginFactoryEntry{factory: f, placement: placement, order: order}
    return nil
}

func lookupPluginFactory(name string) (pluginFactoryEntry, bool) {
    pluginFactoriesMu.RLock()
    defer pluginFactoriesMu.RUnlock()
    e, ok := pluginFactories[name]
    return e, ok
}
```

Change `transports/bifrost-http/server/plugins.go:loadBuiltinPlugin` to consult the registry **first**:

```go
func loadBuiltinPlugin(ctx context.Context, name string, pluginConfig any, bifrostConfig *lib.Config) (schemas.BasePlugin, error) {
    if entry, ok := lookupPluginFactory(name); ok {
        return entry.factory(ctx, bifrostConfig)
    }
    switch name {
    // ... existing cases unchanged ...
    }
}
```

Two details matter:

- **Config plumbing.** `loadBuiltinPlugins` currently builds configs by hand for OSS built-ins.
  Keep those unchanged. For twsl factories, either read `s.getPluginConfig(name).Config` in the
  factory itself, or add a small `func (s *BifrostHTTPServer) getPluginConfig(name)`-based helper
  and pass the decoded config into the factory. Do not require a `path` — that would drag `.so`
  loading into the compiled-in path.
- **Order and status.** In `loadBuiltinPlugins`, register twsl factories with the placement/order
  recorded at `RegisterPluginFactory` (call `SetPluginOrderInfo` there), so
  `SortAndRebuildPlugins` (`plugins.go:237`) can place them before/after built-ins deterministically.
  Use `pre_builtin` only for plugins that must run before governance/routing; everything else is
  `post_builtin` (the default).

No change to `core/` is needed: `bifrost.Init` already receives the sorted plugin slices from
`server.Bootstrap` (`server.go:3841-3844`).

### 4.2 Boot composition hook — `transports/bifrost-http/server/server.go`

`Bootstrap` (`server.go:3692`) is monolithic: it loads plugins (`3782`), builds `bifrost.Init`
(`3837`), decides auth (`3939`), and calls `RegisterAPIRoutes(ctx, s, ...)` (`4008`). A downstream
main therefore cannot inject its own `Managers` implementation (needed for
`GovernanceRouteOverridesProvider`) or register plugins at the exact right moment.

Add an explicit option seam:

```go
type BootstrapOption func(*bootstrapOptions)

type bootstrapOptions struct {
    managers      Managers
    beforePlugins func(ctx context.Context, s *BifrostHTTPServer) error
    afterPlugins  func(ctx context.Context, s *BifrostHTTPServer) error
}

func WithManagers(m Managers) BootstrapOption { ... }
func WithBeforePlugins(f func(context.Context, *BifrostHTTPServer) error) BootstrapOption { ... }
func WithAfterPlugins(f func(context.Context, *BifrostHTTPServer) error) BootstrapOption { ... }

func (s *BifrostHTTPServer) BootstrapWith(ctx context.Context, opts ...BootstrapOption) error {
    // apply opts into local vars, then run the existing Bootstrap body with:
    //   opts.beforePlugins before s.LoadPlugins(ctx)
    //   opts.afterPlugins  after s.LoadPlugins(ctx), before bifrost.Init
    //   managers = opts.managers ?? s  at s.RegisterAPIRoutes(...)
    return s.bootstrap(ctx, options)
}
```

Keep `Bootstrap(ctx)` as a thin wrapper with no options, so OSS behaviour and every existing test
stay unchanged. Registration of factories/resolvers is still done from `init()`; the options only
handle *ordering* and *substitution* that cannot be expressed with `init()` alone.

### 4.3 Workspace injection — `Makefile`

Extend `setup-workspace` (around `Makefile:1913-1943`) with the same auto-discovery used for plugins:

```make
@if [ -f ./twsl/go.mod ]; then \
    $(ECHO) "  Adding twsl edition module..."; \
    go work use ./twsl; \
fi
```

Also add `twsl` to `cleanup-enterprise`-style targets as appropriate — but **do not delete source**;
the injection is a checkout symlink/copy, not a generated file. Keep `GOWORK=off` builds working:
they must not reference `twsl`.

### 4.4 Keep the existing no-op defaults

Do not change these when adding twsl code — they are the OSS half of the contract:

- `enterprisePlugins` skip list (`server.go:73`) and the silent skip at `plugins.go:418`.
- `BifrostContextKeyIsEnterprise` gates at `plugins.go:277,302` and `server.go:3939,4033`.
- nil hook variables in `core/schemas/vault.go`, `notification.go`, `modelcaps.go`, and the
  `EnterpriseOnly` flag behaviour in `framework/featureflags`.
- fixed built-in lists at `lib/config.go:145-185`.

If a new seam is needed, add it with a nil/empty default and a test proving OSS behaviour is
unchanged. That is the Go analogue of `export {};`.

---

## 5. The twsl module

### 5.1 `twsl/go.mod`

```go
module github.com/twsl/bifrost/twsl

go 1.27.4

require (
    github.com/maximhq/bifrost/core v1.x
    github.com/maximhq/bifrost/framework v1.x
    github.com/maximhq/bifrost/transports/v2 v2.x
)
```

Add the matching `require github.com/twsl/bifrost/twsl v0.0.0` only where something must depend on
it (normally nothing in OSS does). With `go.work` present, resolution is local; without it, the
twsl module is simply not built.

### 5.2 `twsl/cmd/bifrost-http/main.go`

Mirror `transports/bifrost-http/main.go:106-167`:

```go
func main() {
    flag.Parse()
    // same flags/logger setup as OSS main
    ctx := context.WithValue(context.Background(), schemas.BifrostContextKeyIsEnterprise, true)

    s := bifrostServer.NewBifrostHTTPServer(version, uiContent)
    // wire edition fields:
    //   s.ShellRewriter = branding.Rewrite
    //   s.OAuth2Extensions = auth.NewOAuth2Extensions(...)
    //   s.<Resolver fields> = resolvers.New...
    //   s.<Warp reader fields> = warp.New...
    _ = twslboot.Register() // or rely on blank import below

    err := s.BootstrapWith(ctx,
        bifrostServer.WithManagers(twslboot.NewManagers(s)),
        bifrostServer.WithAfterPlugins(func(ctx context.Context, s *bifrostServer.BifrostHTTPServer) error {
            return nil // any post-plugin, pre-bifrost.Init wiring
        }),
    )
    if err != nil { /* log, exit */ }
    if err := s.Start(); err != nil { /* log, exit */ }
}
```

Blank-import `twsl/boot` for its `init()` side effects. The rule from the frontend registries
applies exactly: **all registration happens once, at load time, before any request is served**.

### 5.3 `twsl/boot/registrations.go` — the Go equivalent of `@enterprise/lib/registrations/*`

```go
package boot

func init() {
    // Feature flags: framework/featureflags.MustRegister with EnterpriseOnly/EnterpriseDefault
    // Cross-cutting hooks from core/schemas and framework:
    //   schemas.VaultResolveHook = vault.ResolveString
    //   schemas.VaultStoreHook = vault.StoreString
    //   schemas.VaultRemoveHook = vault.Remove
    //   schemas.VaultPrefixHook = func() string { return cfg.VaultPrefix }
    //   schemas.SetCapabilityResolver(catalog.CapabilitiesFor)
    //   schemas.NotificationPublisher / NotificationResolver wiring is done on s.Config at boot
    // Plugin factories (see §5.4)
    //   server.RegisterPluginFactory("twsl-guardrails", guardrails.New, schemas.PluginPlacementPostBuiltin, 10)
    // Route overrides, resolvers and Managers are wired in main via BootstrapWith.
}
```

Register each seam in exactly one place. Keep a short comment per registration naming the OSS seam
it fills; that is how the frontend fallback comments document their contract.

### 5.4 Internal plugins — ordinary Go packages, no `.so`

Skeleton for `twsl/plugins/<feature>/plugin.go`:

```go
package guardrails

type Plugin struct {
    schemas.MCPPluginNoOpHooks // if only some hooks are needed
    // dependencies captured at construction (store handles, config), no per-request state
}

func New(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error) {
    return &Plugin{ /* ... */ }, nil
}

func (p *Plugin) GetName() string { return "twsl-guardrails" }
func (p *Plugin) Cleanup() error  { return nil }

func (p *Plugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
    return nil // routing-phase work
}

func (p *Plugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (
    *schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error,
) {
    // short-circuit with LLMPluginShortCircuit when the feature decides to block
    return req, nil, nil
}

func (p *Plugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, err *schemas.BifrostError) (
    *schemas.BifrostResponse, *schemas.BifrostError, error,
) {
    return resp, err, nil
}
```

Rules for these packages:

- Pick the narrowest interface that reaches the feature. Use `HTTPTransportPlugin` for
  header/body/auth translation, `LLMPlugin` for inference behaviour, `MCPPlugin`/`A2APlugin`/
  `RelayPlugin` for those surfaces, `ObservabilityPlugin` for async export.
- `PluginPlacement`: `pre_builtin` only when the feature must precede governance/routing;
  otherwise `post_builtin`. Register with an explicit order so it is deterministic.
- No `.so` for features compiled into the binary. Keep `.so` only for optionally loaded connectors;
  those stay in `enterprisePlugins` (`server.go:73`) and use `PluginConfig.Path` with the loader at
  `framework/plugins/soloader.go:70`.
- Never put stream-sized state in `BifrostContext`; store an ID and keep buffers in a manager keyed
  by `RequestID` (same rule as `framework/streaming.Accumulator`).
- Every request-path hook needs `Benchmark*` with `-benchmem` in the feature's `_test.go`, and the
  disabled path must be a nil/empty check only.

### 5.5 Routes and handlers

Plugins cannot register routes. For twsl-only endpoints:

- Extend `handlers.GovernanceRouteOverrides` / implement the route registrar passed through
  `GovernanceRouteOverridesProvider` (`server.go:97`) to replace governance route families where
  twsl's model differs (teams, customers, access profiles, users).
- Add genuinely new routes in `twsl/handlers/` and register them in the composition root through a
  `BootstrapOption` (`WithRouteRegistrar`), using `lib.ChainMiddlewares` and the same
  `apiMiddlewares`/`inferenceMiddlewares` chains OSS uses. Never duplicate a method/path that OSS
  already registers.
- Handlers must follow the repo's handler/manager split: handlers do DB work, managers make the live
  store follow it, constructors return `(handler, error)` and refuse missing dependencies.
- Config-JSON sections used by twsl must exist in `transports/config.schema.json` (source of truth)
  even if OSS does not act on them; see the `enterprise-only` fields list maintained by
  `.claude/skills/schemasync/main.go:68-90`.

### 5.6 Database tables and migrations

- Define twsl tables in `twsl/tables/` and migrations in `twsl/migrations/`; register them through
  the downstream-migration seam `framework/configstore/migrations.go:128` `RunSingleMigration` and
  the retry options in `framework/configstore/storeoptions.go` `MigrationLockRetryOptions`.
- Do not write configuration to the database from live-store contents; a partial update merges onto
  a database read.
- Every write path that re-reads after commit needs a test where the re-read fails, asserting the
  `saved_not_applied` answer (`lib.SavedNotAppliedError` / `handlers.SendReloadFailure`).
- Audit changes are recorded right after commit and before any step that can fail.

### 5.7 Auth, identity, and row visibility

- Supply twsl auth through `Bootstrap`. `BifrostContextKeyIsEnterprise` already suppresses the OSS
  setup lock (`server.go:3939`) and OSS inference auth (`server.go:4033`); the enterprise main is
  expected to install its own chain.
- Wire `s.OAuth2Extensions`, the resolver fields at `server.go:181-220`, and
  `core/schemas/visibility.go` `VisibilityFilterProvider` from `boot`/`main`, not from a plugin.
- Supply `WarpUserGovernanceReader`, `WarpCallerRestrictionResolver`, `ExternalQuotaBudgetResolver`,
  etc., only when the corresponding twsl feature exists; leave them nil otherwise so OSS read
  paths keep their current answer.

### 5.8 UI

Keep the existing frontend model unchanged: `ui/app/enterprise` symlinks to `twsl/enterprise-ui/`;
`ui/lib/registries/*` stay in OSS; `twsl/enterprise-ui/lib/registrations/*` call `register*`;
`ui/app/_fallbacks/enterprise/lib/registrations/*` stay as no-ops. Do not import enterprise
components directly from OSS pages except through the alias. Run `npm run i18n:check` and
`npm run format:changed` in `ui/` after any UI change.

---

## 6. Feature → mechanism decision table

| Feature kind | Mechanism | Live in |
|---|---|---|
| Guardrails, PII redaction, prompt injection defence | `LLMPlugin` hooks + short-circuit | `twsl/plugins/<feature>` |
| Header/body translation, credential supply | `HTTPTransportPlugin` (`PreAuth` vs `Pre`) | `twsl/plugins/<feature>` |
| Custom routing / load balancing | `LLMPlugin.PreRequestHook` + context keys (`RoutingAllowedProviders`, `LoadBalancerAttempt`) | `twsl/plugins/<feature>` |
| MCP / A2A / Relay policy | `MCPPlugin`, `A2APlugin`, `RelayPlugin` | `twsl/plugins/<feature>` |
| Async export (Datadog, BigQuery, …) | `ObservabilityPlugin.Inject` or `.so` connector | `twsl/plugins/connectors` |
| New admin endpoints | Route registrar / `GovernanceRouteOverrides` | `twsl/handlers` |
| New config entities | Tables + migrations + manager refresh | `twsl/tables`, `twsl/migrations` |
| RBAC / SCIM / SSO | `Bootstrap` auth chain, `OAuth2Extensions`, resolvers | `twsl/auth` |
| Feature flags | `framework/featureflags.MustRegister` with `EnterpriseOnly` | `twsl/boot` |
| Vault | `schemas.Vault*Hook` | `twsl/boot` |
| Branded shell | `ShellRewriter` | `twsl/boot` |
| Row-level visibility | `VisibilityFilterProvider` on context | `twsl/auth` |
| UI pages / pickers | `@enterprise` alias + registries | `twsl/enterprise-ui` |

---

## 7. Migration checklist (do this order)

1. [ ] Add `server/pluginfactory.go` and the `lookupPluginFactory` branch in `plugins.go:loadBuiltinPlugin`; add tests that OSS registration list is empty and behaviour unchanged.
2. [ ] Add `BootstrapWith` / `BootstrapOption` and make `Bootstrap` a wrapper; add a test asserting the old path still registers all routes.
3. [ ] Add `twsl/go.mod` and the `go work use ./twsl` block in `Makefile:setup-workspace`; verify a clean `make build` (GOWORK=off) still succeeds with no `twsl/` folder present.
4. [ ] Create `twsl/cmd/bifrost-http/main.go` mirroring OSS main; set `BifrostContextKeyIsEnterprise`; wire one trivial seam (e.g. `ShellRewriter`) end-to-end as a smoke test.
5. [ ] Create `twsl/boot/registrations.go`; move feature flags and cross-cutting hooks there first.
6. [ ] Move each existing private change into `twsl/plugins/<feature>/` and register its factory; delete the corresponding OSS edit, keeping only the seam if one was added.
7. [ ] Move enterprise-only handlers/routes into `twsl/handlers/`; replace forked OSS handler code with `GovernanceRouteOverrides` wherever possible.
8. [ ] Move tables/migrations into `twsl/tables/`/`twsl/migrations/`.
9. [ ] Move auth/identity wiring into `twsl/auth/`.
10. [ ] Verify the UI symlink and registries still work; run `npm run i18n:check` and `npm run format:changed`.
11. [ ] Run the Go test targets that touch changed code (`make test-core`, `make test-plugins`, relevant transport tests) and add the wire-visible cases each change needs (provider harness / MCP harness / routing harness / semantic cache suite as appropriate).

---

## 8. Tests and quality gates

- **Every change ships with regression tests** in the *existing* test file for the package; do not
  create a new `_test.go` for a package that already has one.
- **Bug fixes: red before green.** Add the failing test first, confirm it fails for the right reason,
  then implement.
- **Wire-visible changes** need a provider-harness case in
  `tests/e2e/api/collections/provider-harness.json` (MCP behaviour → MCP harness; routing → routing
  harness; semantic cache → semantic cache wiring suite). Never skip an error status in a harness
  script; assert exact statuses and include `pm.response.text()`.
- **Request-path changes** need `Benchmark*` with `-benchmem` and a before/after allocs/op and ns/op
  note. A feature that is off by default must add zero allocations to other requests.
- **Handlers/managers split** and live-store write rules stay in force; run
  `cd tests/managersplit && GOWORK=off go test -count=1 ./...` and
  `cd tests/rawmaps && GOWORK=off go test -count=1 ./...` if you add state or write paths.
- **UI:** `npm run i18n:check`, `npm run format:changed`, `npm run build` from `ui/`.

---

## 9. Constraints and gotchas

- `go.work` is generated, not committed. Any new module must be added in `setup-workspace`, and
  `GOWORK=off` builds must never import it.
- Cross-module imports cannot reach Go `internal/` packages. Anything twsl needs from OSS must be
  exported and outside `internal/`.
- `.so` plugins have an exact exported-symbol ABI (`GetName`, `Cleanup`, optional hooks) and require
  matching toolchain/module versions; prefer compiled-in plugins.
- Plugin order is load-bearing: pre-hooks run in registration order, post-hooks in reverse. A
  fallback re-runs the whole pipeline.
- `BifrostContextKeyIsEnterprise` is set by the enterprise bootstrap before `Bootstrap`; OSS code
  checks it during plugin loading and auth setup, so setting it later has no effect.
- Do not change `transports/config.schema.json` casually — it is the source of truth, and the
  enterprise-only fields are already enumerated by the schema-sync skill.
- Context keys reserved by Bifrost are silently dropped when `BlockRestrictedWrites()` is active;
  plugin-private data must use its own key type.
- Any new self-referencing URL must go through `lib.WithBasePath`/`BuildBaseURL` or the UI
  `withBasePath()` helpers; never hard-code a root-relative path.

---

## 10. Appendix — seam inventory (quick reference)

- `core/schemas/bifrost.go`: context keys (389 and enterprise-set keys at 306, 387, 432, 435, 440, 465-484, 516).
- `core/schemas/plugin.go`: plugin interfaces 312-638, placement 536-544.
- `core/schemas/plugin_native.go`: short-circuit types 21-47.
- `core/schemas/vault.go`: vault hooks 14-36; `notification.go`: publisher/resolver 72-83;
  `modelcaps.go`: capability resolver 18; `visibility.go`: visibility provider.
- `framework/featureflags/registry.go`: `FlagDef` 21-46, `Register`/`MustRegister` 69-91.
- `framework/configstore/migrations.go:128`, `storeoptions.go`: downstream migration support.
- `framework/plugins/soloader.go:70`, `loader.go:6`: `.so` loader and contract.
- `transports/bifrost-http/server/plugins.go`: `InstantiatePlugin` 49, `loadBuiltinPlugin` 99,
  `loadBuiltinPlugins` 258, enterprise skip 418.
- `transports/bifrost-http/server/server.go`: `enterprisePlugins` 73, `Managers` 83,
  `GovernanceRouteOverridesProvider` 97, `ShellRewriter` 143, resolver fields 181-220,
  `Bootstrap` 3692, `bifrost.Init` 3837, auth gates 3939/4033, `RegisterAPIRoutes` 4008.
- `transports/bifrost-http/lib/config.go`: built-in name lists 145-185, `ReloadPlugin` 9715,
  `SetPluginOrderInfo` 9787.
- `transports/bifrost-http/handlers/governance.go`: overrides 334, `RegisterRoutesWithOverrides` 1921;
  `ui.go:23` shell rewriter; `bifrostmcp.go:43` served spec.
- `Makefile:102` (`cleanup-enterprise`), `Makefile:1913` (`setup-workspace`).
- Frontend: `ui/tsconfig.json:18`, `ui/vite.config.mts:11,37,49`, `ui/lib/registries/*`,
  `ui/app/_fallbacks/enterprise/lib/registrations/*`.
