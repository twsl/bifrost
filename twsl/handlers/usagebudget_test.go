package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
)

type testUsageBudgetManager struct {
	enabled         bool
	providerEnabled bool
	unsupported     bool
	unavailable     bool
	refreshFailed   bool
	refreshed       []string
	budgets         []usagebudget.RegisteredBudget
}

func (m *testUsageBudgetManager) List(provider schemas.ModelProvider) []usagebudget.RegisteredBudget {
	var out []usagebudget.RegisteredBudget
	for _, budget := range m.budgets {
		if budget.Provider == string(provider) {
			out = append(out, budget)
		}
	}
	return out
}

func (m *testUsageBudgetManager) ListAll(onlyEnabled bool) []usagebudget.RegisteredBudget {
	out := []usagebudget.RegisteredBudget{}
	for _, budget := range m.budgets {
		if !onlyEnabled || budget.Enabled {
			out = append(out, budget)
		}
	}
	return out
}

func (m *testUsageBudgetManager) Status(id string) (usagebudget.Status, bool) {
	return usagebudget.Status{Available: true, Enabled: m.enabled, ProviderEnabled: m.providerEnabled}, id == "key"
}

func (m *testUsageBudgetManager) Refresh(_ context.Context, id string) (usagebudget.Status, bool) {
	m.refreshed = append(m.refreshed, id)
	return usagebudget.Status{Available: true, Enabled: m.enabled, RefreshFailed: m.refreshFailed}, id == "key"
}

func (m *testUsageBudgetManager) ProviderStatus(provider schemas.ModelProvider) usagebudget.ProviderStatus {
	return usagebudget.ProviderStatus{Provider: string(provider), Supported: !m.unsupported, Available: !m.unsupported && !m.unavailable, Enabled: m.providerEnabled}
}

func (m *testUsageBudgetManager) SetProviderPreference(_ string, enabled bool) {
	m.providerEnabled = enabled
}

func (*testUsageBudgetManager) Preview(string, schemas.ModelProvider) usagebudget.Status {
	return usagebudget.Status{}
}

func (m *testUsageBudgetManager) SetPreference(_ string, enabled bool) {
	m.enabled = enabled
}

func TestUsageBudgetPreferenceSavedBeforeReload(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	manager := &testUsageBudgetManager{providerEnabled: true}
	h, err := NewUsageBudgetHandler(manager, db)
	require.NoError(t, err)

	ctx := circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("keyID", "key")
	var failRead bool
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:usage_budget_read", func(tx *gorm.DB) {
		if failRead && tx.Statement.Table == (tables.UsageBudgetPreference{}).TableName() {
			_ = tx.AddError(errors.New("read unavailable"))
		}
	}))
	failRead = true
	h.put(ctx)
	require.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "saved_not_applied")
	require.False(t, manager.enabled)

	failRead = false
	var row tables.UsageBudgetPreference
	require.NoError(t, db.Take(&row, "key_id = ?", "key").Error)
	require.True(t, row.Enabled)

	ctx = circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("keyID", "key")
	h.put(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.True(t, manager.enabled)
}

func TestUsageBudgetKeyEnableRequiresProviderEnabled(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	manager := &testUsageBudgetManager{}
	h, err := NewUsageBudgetHandler(manager, db)
	require.NoError(t, err)

	ctx := circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("keyID", "key")
	h.put(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "Enable usage-synced budgets for the provider first")
	require.False(t, manager.enabled)

	manager.providerEnabled = true
	ctx = circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("keyID", "key")
	h.put(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.True(t, manager.enabled)

	manager.providerEnabled = false
	ctx = circuitBreakerCtx(`{"enabled":false}`, "")
	ctx.SetUserValue("keyID", "key")
	h.put(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.False(t, manager.enabled)
}

func TestUsageBudgetProviderPreferenceRequiresConfigStore(t *testing.T) {
	h, err := NewUsageBudgetHandler(&testUsageBudgetManager{}, nil)
	require.NoError(t, err)
	ctx := circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("provider", "opencode-go")
	h.putProvider(ctx)
	require.Equal(t, fasthttp.StatusConflict, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "Usage budget preferences require a config store")
}

func TestUsageBudgetProviderPreferenceValidation(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	manager := &testUsageBudgetManager{unsupported: true}
	h, err := NewUsageBudgetHandler(manager, db)
	require.NoError(t, err)

	for _, body := range []string{`{}`, `{"enabled":"yes"}`, `not json`} {
		ctx := circuitBreakerCtx(body, "")
		ctx.SetUserValue("provider", "opencode-go")
		h.putProvider(ctx)
		require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), body)
		require.Contains(t, string(ctx.Response.Body()), "Expected an enabled boolean")
	}

	ctx := circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("provider", "openai")
	h.putProvider(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "Provider has no usage source")
	require.False(t, manager.providerEnabled)
}

// Enabling a provider whose usage source is not configured (perplexity
// without a session cookie) must be refused, like enabling a key without a
// source. Otherwise the switch saves successfully and every key sits
// enabled with a budget that can never refresh.
func TestUsageBudgetProviderEnableRequiresAvailableSource(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	manager := &testUsageBudgetManager{unavailable: true}
	h, err := NewUsageBudgetHandler(manager, db)
	require.NoError(t, err)

	ctx := circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("provider", "perplexity")
	h.putProvider(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "No usage source configured for this provider")
	require.False(t, manager.providerEnabled)

	var count int64
	require.NoError(t, db.Model(&tables.UsageBudgetProviderPreference{}).Where("provider = ?", "perplexity").Count(&count).Error)
	require.Zero(t, count)

	// Turning the switch off stays allowed.
	manager.providerEnabled = true
	ctx = circuitBreakerCtx(`{"enabled":false}`, "")
	ctx.SetUserValue("provider", "perplexity")
	h.putProvider(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.False(t, manager.providerEnabled)
}

func TestUsageBudgetProviderPreferenceSavedBeforeReload(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	manager := &testUsageBudgetManager{}
	h, err := NewUsageBudgetHandler(manager, db)
	require.NoError(t, err)

	var failRead bool
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:usage_budget_provider_read", func(tx *gorm.DB) {
		if failRead && tx.Statement.Table == (tables.UsageBudgetProviderPreference{}).TableName() {
			_ = tx.AddError(errors.New("read unavailable"))
		}
	}))
	ctx := circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("provider", "opencode-go")
	failRead = true
	h.putProvider(ctx)
	require.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "saved_not_applied")
	require.False(t, manager.providerEnabled)

	failRead = false
	ctx = circuitBreakerCtx(`{"enabled":true}`, "")
	ctx.SetUserValue("provider", "opencode-go")
	h.putProvider(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.True(t, manager.providerEnabled)
	require.Contains(t, string(ctx.Response.Body()), `"enabled":true`)

	ctx = circuitBreakerCtx("", "")
	ctx.SetUserValue("provider", "opencode-go")
	h.getProvider(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), `"provider":"opencode-go"`)
}

func TestUsageBudgetProviderRouteDoesNotShadowKeyRoute(t *testing.T) {
	h, err := NewUsageBudgetHandler(&testUsageBudgetManager{providerEnabled: true}, nil)
	require.NoError(t, err)
	r := router.New()
	h.RegisterRoutes(r)

	var provider fasthttp.RequestCtx
	provider.Request.Header.SetMethod(fasthttp.MethodGet)
	provider.Request.SetRequestURI("/api/provider-usage-budgets/providers/opencode-go")
	r.Handler(&provider)
	require.Equal(t, fasthttp.StatusOK, provider.Response.StatusCode())
	require.Contains(t, string(provider.Response.Body()), `"provider":"opencode-go"`)

	var key fasthttp.RequestCtx
	key.Request.Header.SetMethod(fasthttp.MethodGet)
	key.Request.SetRequestURI("/api/provider-usage-budgets/key")
	r.Handler(&key)
	require.Equal(t, fasthttp.StatusOK, key.Response.StatusCode())
	require.Contains(t, string(key.Response.Body()), `"provider_enabled":true`)
}

func TestUsageBudgetListAcrossProviders(t *testing.T) {
	manager := &testUsageBudgetManager{budgets: []usagebudget.RegisteredBudget{
		{KeyID: "key-a", KeyName: "alpha", Provider: "opencode-go", Status: usagebudget.Status{Enabled: true, Source: "opencode", RefreshIntervalSeconds: 60}},
		{KeyID: "key-b", KeyName: "beta", Provider: "opencode-go", Status: usagebudget.Status{Enabled: false}},
		{KeyID: "key-c", KeyName: "gamma", Provider: "perplexity", Status: usagebudget.Status{Enabled: true}},
	}}
	h, err := NewUsageBudgetHandler(manager, nil)
	require.NoError(t, err)

	decode := func(t *testing.T, ctx *fasthttp.RequestCtx) []usagebudget.RegisteredBudget {
		t.Helper()
		require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
		var out []usagebudget.RegisteredBudget
		require.NoError(t, json.Unmarshal(ctx.Response.Body(), &out))
		return out
	}
	all := decode(t, requestWith(t, h.list, "/api/provider-usage-budgets"))
	require.Len(t, all, 3)
	require.Equal(t, "opencode-go", all[0].Provider)
	require.Equal(t, "perplexity", all[2].Provider)

	enabled := decode(t, requestWith(t, h.list, "/api/provider-usage-budgets?enabled=true"))
	require.Len(t, enabled, 2)
	for _, budget := range enabled {
		require.True(t, budget.Enabled, budget.KeyID)
	}

	one := decode(t, requestWith(t, h.list, "/api/provider-usage-budgets?provider=opencode-go"))
	require.Len(t, one, 2)
	one = decode(t, requestWith(t, h.list, "/api/provider-usage-budgets?provider=opencode-go&enabled=true"))
	require.Len(t, one, 1)
	require.Equal(t, "key-a", one[0].KeyID)
}

func requestWith(t *testing.T, handler func(*fasthttp.RequestCtx), uri string) *fasthttp.RequestCtx {
	t.Helper()
	ctx := circuitBreakerCtx("", "")
	ctx.Request.SetRequestURI(uri)
	handler(ctx)
	return ctx
}

func TestUsageBudgetListWithoutBudgetsIsEmptyArray(t *testing.T) {
	h, err := NewUsageBudgetHandler(&testUsageBudgetManager{}, nil)
	require.NoError(t, err)
	ctx := requestWith(t, h.list, "/api/provider-usage-budgets")
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	require.Equal(t, "[]", strings.TrimSpace(string(ctx.Response.Body())))
}

func TestUsageBudgetDeleteTurnsKeySwitchOff(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	manager := &testUsageBudgetManager{enabled: true, providerEnabled: true}
	h, err := NewUsageBudgetHandler(manager, db)
	require.NoError(t, err)

	ctx := circuitBreakerCtx("", "")
	ctx.SetUserValue("keyID", "key")
	h.remove(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.Contains(t, string(ctx.Response.Body()), `"enabled":false`)
	require.False(t, manager.enabled)

	var row tables.UsageBudgetPreference
	require.NoError(t, db.Take(&row, "key_id = ?", "key").Error)
	require.False(t, row.Enabled)
}

func TestUsageBudgetDeleteUnknownKeyIsNotFound(t *testing.T) {
	_, _, store := newCircuitBreakerTestHandler(t)
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(t.Context(), db))
	h, err := NewUsageBudgetHandler(&testUsageBudgetManager{}, db)
	require.NoError(t, err)

	ctx := circuitBreakerCtx("", "")
	ctx.SetUserValue("keyID", "missing")
	h.remove(ctx)
	require.Equal(t, fasthttp.StatusNotFound, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "Provider key not found")

	var count int64
	require.NoError(t, db.Model(&tables.UsageBudgetPreference{}).Where("key_id = ?", "missing").Count(&count).Error)
	require.Zero(t, count)
}

func TestUsageBudgetDeleteRequiresConfigStore(t *testing.T) {
	h, err := NewUsageBudgetHandler(&testUsageBudgetManager{}, nil)
	require.NoError(t, err)
	ctx := circuitBreakerCtx("", "")
	ctx.SetUserValue("keyID", "key")
	h.remove(ctx)
	require.Equal(t, fasthttp.StatusConflict, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "Usage budget preferences require a config store")
}

func TestUsageBudgetRefreshFetchesNow(t *testing.T) {
	manager := &testUsageBudgetManager{enabled: true, providerEnabled: true}
	h, err := NewUsageBudgetHandler(manager, nil)
	require.NoError(t, err)

	ctx := circuitBreakerCtx("", "")
	ctx.SetUserValue("keyID", "key")
	h.refresh(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.Equal(t, []string{"key"}, manager.refreshed)

	ctx = circuitBreakerCtx("", "")
	ctx.SetUserValue("keyID", "missing")
	h.refresh(ctx)
	require.Equal(t, fasthttp.StatusNotFound, ctx.Response.StatusCode())
	require.Contains(t, string(ctx.Response.Body()), "Provider key not found")
}

func TestUsageBudgetRefreshRouteIsRegistered(t *testing.T) {
	manager := &testUsageBudgetManager{enabled: true, providerEnabled: true}
	h, err := NewUsageBudgetHandler(manager, nil)
	require.NoError(t, err)
	r := router.New()
	h.RegisterRoutes(r)

	var key fasthttp.RequestCtx
	key.Request.Header.SetMethod(fasthttp.MethodPost)
	key.Request.SetRequestURI("/api/provider-usage-budgets/key/refresh")
	r.Handler(&key)
	require.Equal(t, fasthttp.StatusOK, key.Response.StatusCode(), string(key.Response.Body()))
	require.Equal(t, []string{"key"}, manager.refreshed)
}

func TestUsageBudgetDeleteRouteIsRegistered(t *testing.T) {
	h, err := NewUsageBudgetHandler(&testUsageBudgetManager{}, nil)
	require.NoError(t, err)
	r := router.New()
	h.RegisterRoutes(r)

	var key fasthttp.RequestCtx
	key.Request.Header.SetMethod(fasthttp.MethodDelete)
	key.Request.SetRequestURI("/api/provider-usage-budgets/key")
	r.Handler(&key)
	require.Equal(t, fasthttp.StatusConflict, key.Response.StatusCode())
}
