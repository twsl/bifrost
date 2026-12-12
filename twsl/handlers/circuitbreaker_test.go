package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"

	"github.com/maximhq/bifrost/framework/configstore"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/types"
	"github.com/valyala/fasthttp"
)

type fakeCircuitBreakerManager struct {
	configs []*types.CircuitBreakerConfig
	states  map[string]circuitbreaker.CircuitState
	headers map[string][]string
	err     error
}

func (m *fakeCircuitBreakerManager) ReloadPolicies(config *types.CircuitBreakerConfig) error {
	if m.err != nil {
		return m.err
	}
	m.configs = append(m.configs, config)
	return nil
}

func (m *fakeCircuitBreakerManager) State() map[string]circuitbreaker.CircuitState {
	if m.states == nil {
		return map[string]circuitbreaker.CircuitState{}
	}
	return m.states
}

func (m *fakeCircuitBreakerManager) RecentHeaders(provider, model string) []string {
	return m.headers[provider+"\x00"+model]
}

func newCircuitBreakerTestHandler(t *testing.T) (*CircuitBreakerHandler, *fakeCircuitBreakerManager, configstore.ConfigStore) {
	t.Helper()
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	require.NoError(t, migrations.RegisterCircuitBreakerTable(ctx, store.DB(), migrations.NoopLogger()))
	manager := &fakeCircuitBreakerManager{}
	h, err := NewCircuitBreakerHandler(manager, store)
	require.NoError(t, err)
	return h, manager, store
}

func circuitBreakerCtx(body string, name string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.SetBodyString(body)
	ctx := &fasthttp.RequestCtx{}
	ctx.Init(&req, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}, nil)
	if name != "" {
		ctx.SetUserValue("name", name)
	}
	return ctx
}

const testPolicyJSON = `{
	"name": "azure-spillover",
	"enabled": true,
	"primary_provider": "azure",
	"primary_model": "gpt-4o-ptu",
	"fallback_provider": "azure",
	"fallback_model": "gpt-4o-paygo",
	"condition": {"operator": "OR", "signals": [{"source": "response_header", "header_name": "X-Spill", "header_value": "true"}]},
	"default_cooldown": "30s"
}`

func TestCircuitBreakerPolicyCRUD(t *testing.T) {
	h, manager, store := newCircuitBreakerTestHandler(t)
	ctx := context.Background()

	create := circuitBreakerCtx(testPolicyJSON, "")
	h.createPolicy(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))
	var created types.CircuitBreakerPolicy
	require.NoError(t, json.Unmarshal(create.Response.Body(), &created))
	require.Equal(t, "azure-spillover", created.Name)
	require.Equal(t, "OR", created.Condition.Operator)
	require.Equal(t, 30*1000*1000*1000, int(created.DefaultCooldown.Duration))
	require.Len(t, manager.configs, 1)

	list := circuitBreakerCtx("", "")
	h.listPolicies(list)
	require.Equal(t, fasthttp.StatusOK, list.Response.StatusCode())
	var listed struct {
		Policies []types.CircuitBreakerPolicy `json:"policies"`
		Count    int                          `json:"count"`
	}
	require.NoError(t, json.Unmarshal(list.Response.Body(), &listed))
	require.Equal(t, 1, listed.Count)

	updateBody := `{
		"name": "azure-spillover",
		"enabled": false,
		"primary_provider": "azure",
		"primary_model": "gpt-4o-ptu",
		"fallback_provider": "azure",
		"fallback_model": "gpt-4o-paygo",
		"condition": {"operator": "AND", "signals": [
			{"source": "response_header", "header_name": "X-Spill"},
			{"source": "response_header", "header_name": "X-Region", "header_contains": "east"}
		]},
		"default_cooldown": "5m"
	}`
	update := circuitBreakerCtx(updateBody, "azure-spillover")
	h.updatePolicy(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	stored, err := editionstore.Get(ctx, store)
	require.NoError(t, err)
	require.Len(t, stored.Policies, 1)
	require.False(t, stored.Policies[0].Enabled)
	require.Equal(t, "AND", stored.Policies[0].Condition.Operator)
	require.Len(t, stored.Policies[0].Condition.Signals, 2)

	state := circuitBreakerCtx("", "")
	h.getState(state)
	require.Equal(t, fasthttp.StatusOK, state.Response.StatusCode())
	require.JSONEq(t, `{"circuits":{}}`, string(state.Response.Body()))

	deleteCtx := circuitBreakerCtx("", "azure-spillover")
	h.deletePolicy(deleteCtx)
	require.Equal(t, fasthttp.StatusOK, deleteCtx.Response.StatusCode(), string(deleteCtx.Response.Body()))
	stored, err = editionstore.Get(ctx, store)
	require.NoError(t, err)
	require.Empty(t, stored.Policies)
}

func TestCircuitBreakerPolicyWriteFailures(t *testing.T) {
	h, _, _ := newCircuitBreakerTestHandler(t)

	invalid := circuitBreakerCtx(`{"name":"bad","enabled":true}`, "")
	h.createPolicy(invalid)
	require.Equal(t, fasthttp.StatusBadRequest, invalid.Response.StatusCode())

	create := circuitBreakerCtx(testPolicyJSON, "")
	h.createPolicy(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode())

	duplicate := circuitBreakerCtx(testPolicyJSON, "")
	h.createPolicy(duplicate)
	require.Equal(t, fasthttp.StatusConflict, duplicate.Response.StatusCode())

	missing := circuitBreakerCtx(testPolicyJSON, "does-not-exist")
	h.updatePolicy(missing)
	require.Equal(t, fasthttp.StatusNotFound, missing.Response.StatusCode())
}

func TestCircuitBreakerRecentHeaders(t *testing.T) {
	h, manager, _ := newCircuitBreakerTestHandler(t)
	manager.headers = map[string][]string{
		"azure\x00gpt-4o-ptu": {"x-ms-is-spilled-over", "retry-after-ms"},
	}

	ctx := circuitBreakerCtx("", "")
	ctx.Request.SetRequestURI("/api/circuit-breaker/recent-headers?provider=azure&model=gpt-4o-ptu")
	h.recentHeaders(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.JSONEq(t, `{"headers":["x-ms-is-spilled-over","retry-after-ms"]}`, string(ctx.Response.Body()))

	missing := circuitBreakerCtx("", "")
	missing.Request.SetRequestURI("/api/circuit-breaker/recent-headers?provider=azure")
	h.recentHeaders(missing)
	require.Equal(t, fasthttp.StatusBadRequest, missing.Response.StatusCode())

	unknown := circuitBreakerCtx("", "")
	unknown.Request.SetRequestURI("/api/circuit-breaker/recent-headers?provider=openai&model=gpt-4o")
	h.recentHeaders(unknown)
	require.Equal(t, fasthttp.StatusOK, unknown.Response.StatusCode())
	require.JSONEq(t, `{"headers":[]}`, string(unknown.Response.Body()))
}

func TestCircuitBreakerStatusSignalPolicy(t *testing.T) {
	h, _, _ := newCircuitBreakerTestHandler(t)
	body := `{
		"name": "rate-limit-spillover",
		"enabled": true,
		"primary_provider": "azure",
		"primary_model": "gpt-4o-ptu",
		"fallback_provider": "azure",
		"fallback_model": "gpt-4o-paygo",
		"condition": {"operator": "OR", "signals": [{"source": "response_status", "status_min": 500, "status_max": 599}]},
		"default_cooldown": "30s"
	}`
	ctx := circuitBreakerCtx(body, "")
	h.createPolicy(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	invalid := circuitBreakerCtx(`{
		"name": "invalid",
		"primary_provider": "azure",
		"primary_model": "gpt-4o-ptu",
		"fallback_provider": "azure",
		"fallback_model": "gpt-4o-paygo",
		"condition": {"operator": "OR", "signals": [{"source": "response_status"}]},
		"default_cooldown": "30s"
	}`, "")
	h.createPolicy(invalid)
	require.Equal(t, fasthttp.StatusBadRequest, invalid.Response.StatusCode())
}

func TestCircuitBreakerLimitSignalPolicies(t *testing.T) {
	h, manager, _ := newCircuitBreakerTestHandler(t)
	for _, source := range []string{"usage_budget_reached", "governance_limit_reached"} {
		body := fmt.Sprintf(`{
			"name": "%s",
			"enabled": true,
			"primary_provider": "azure",
			"primary_model": "gpt-4o-ptu",
			"fallback_provider": "azure",
			"fallback_model": "gpt-4o-paygo",
			"condition": {"operator": "OR", "signals": [{"source": "%s", "header_name": "X-Spill"}]},
			"default_cooldown": "30s"
		}`, source, source)
		ctx := circuitBreakerCtx(body, "")
		h.createPolicy(ctx)
		require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), string(ctx.Response.Body()))
		require.Contains(t, string(ctx.Response.Body()), "sets response fields")
	}

	body := `{
		"name": "budget-spillover",
		"enabled": true,
		"primary_provider": "azure",
		"primary_model": "gpt-4o-ptu",
		"fallback_provider": "azure",
		"fallback_model": "gpt-4o-paygo",
		"condition": {"operator": "AND", "signals": [
			{"source": "usage_budget_reached"},
			{"source": "governance_limit_reached"}
		]},
		"default_cooldown": "30s"
	}`
	ctx := circuitBreakerCtx(body, "")
	h.createPolicy(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.Len(t, manager.configs[0].Policies, 1)
	require.Len(t, manager.configs[0].Policies[0].Condition.Signals, 2)
}

func auditChangesOf(t *testing.T, ctx *fasthttp.RequestCtx) []configstore.AuditChange {
	t.Helper()
	changes, _ := ctx.UserValue(configstore.AuditChangesUserValueKey).([]configstore.AuditChange)
	require.Len(t, changes, 1)
	return changes
}

func TestCircuitBreakerUpdateAuditBeforeDiffersFromAfter(t *testing.T) {
	h, _, _ := newCircuitBreakerTestHandler(t)

	create := circuitBreakerCtx(testPolicyJSON, "")
	h.createPolicy(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))

	updateBody := `{
		"name": "azure-spillover",
		"enabled": false,
		"primary_provider": "azure",
		"primary_model": "gpt-4o-ptu",
		"fallback_provider": "azure",
		"fallback_model": "gpt-4o-paygo",
		"condition": {"operator": "AND", "signals": [
			{"source": "response_header", "header_name": "X-Spill"},
			{"source": "response_header", "header_name": "X-Region", "header_contains": "east"}
		]},
		"default_cooldown": "5m"
	}`
	update := circuitBreakerCtx(updateBody, "azure-spillover")
	h.updatePolicy(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))

	change := auditChangesOf(t, update)[0]
	require.Equal(t, "circuit_breaker_policy.updated", change.EventName)
	require.NotEmpty(t, change.Before)
	require.NotEmpty(t, change.After)
	require.NotEqual(t, string(change.Before), string(change.After))
	var before, after types.CircuitBreakerPolicy
	require.NoError(t, json.Unmarshal(change.Before, &before))
	require.NoError(t, json.Unmarshal(change.After, &after))
	require.True(t, before.Enabled)
	require.Equal(t, "OR", before.Condition.Operator)
	require.Len(t, before.Condition.Signals, 1)
	require.False(t, after.Enabled)
	require.Equal(t, "AND", after.Condition.Operator)
	require.Len(t, after.Condition.Signals, 2)
}

func TestCircuitBreakerDeleteAuditBeforeIsTheDeletedPolicy(t *testing.T) {
	h, _, _ := newCircuitBreakerTestHandler(t)

	create := circuitBreakerCtx(testPolicyJSON, "")
	h.createPolicy(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))

	second := `{
		"name": "second-policy",
		"enabled": true,
		"primary_provider": "openai",
		"primary_model": "gpt-4o",
		"fallback_provider": "openai",
		"fallback_model": "gpt-4o-mini",
		"condition": {"operator": "OR", "signals": [{"source": "response_status", "status_min": 500}]},
		"default_cooldown": "30s"
	}`
	createSecond := circuitBreakerCtx(second, "")
	h.createPolicy(createSecond)
	require.Equal(t, fasthttp.StatusOK, createSecond.Response.StatusCode(), string(createSecond.Response.Body()))

	deleteCtx := circuitBreakerCtx("", "azure-spillover")
	h.deletePolicy(deleteCtx)
	require.Equal(t, fasthttp.StatusOK, deleteCtx.Response.StatusCode(), string(deleteCtx.Response.Body()))

	change := auditChangesOf(t, deleteCtx)[0]
	require.Equal(t, "circuit_breaker_policy.deleted", change.EventName)
	require.Empty(t, change.After)
	var before types.CircuitBreakerPolicy
	require.NoError(t, json.Unmarshal(change.Before, &before))
	require.Equal(t, "azure-spillover", before.Name)
}

func TestCircuitBreakerReloadFailureIsSavedNotApplied(t *testing.T) {
	h, manager, _ := newCircuitBreakerTestHandler(t)
	manager.err = errors.New("memory reload failed")

	create := circuitBreakerCtx(testPolicyJSON, "")
	h.createPolicy(create)
	require.Equal(t, fasthttp.StatusInternalServerError, create.Response.StatusCode())
	require.Contains(t, string(create.Response.Body()), ossHandlers.SavedNotAppliedCode)
}
