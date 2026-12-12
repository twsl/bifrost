# Changelog

## 0.1.0

- Models.dev pricing overrides now ship as an edition plugin in `twsl-plugins/plugins/modelsdevpricing`, registered from `boot`. The OSS server exposes a catalog-changed hook, so the sync runs as soon as an admin action changes the live model catalog instead of waiting for its interval.
- CLIProxyAPI v0/v8 management adapter served from Bifrost governance data: virtual keys as credentials, allowed models, budget-derived quota probes and explicit unsupported reset responses. Registered as a compiled-in edition plugin with edition-owned routes.
- Header-signal circuit breaker plugin with per-model policies, key-level sub-circuits, AND/OR signal conditions and cooldown control. Seed policies come from the `circuit-breaker` plugin entry in `config.json`; an edition admin API manages the stored document.
- Circuit breaker response-status signals (exact code or inclusive range), selectable primary keys from the provider's configured keys, and header-name suggestions from response headers recently observed for the policy's provider and model.
- Circuit breaker `usage_budget_reached` and `governance_limit_reached` signals: the circuit follows the exhausted budget or limit and closes as soon as capacity returns, without a cooldown.
