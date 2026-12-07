package handlers

import (
	"errors"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
)

type testUsageBudgetManager struct {
	enabled bool
}

func (*testUsageBudgetManager) List(schemas.ModelProvider) []usagebudget.RegisteredBudget { return nil }

func (m *testUsageBudgetManager) Status(id string) (usagebudget.Status, bool) {
	return usagebudget.Status{Available: true, Enabled: m.enabled}, id == "key"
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
	manager := &testUsageBudgetManager{}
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
