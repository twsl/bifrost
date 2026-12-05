package configstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func validCircuitBreakerPolicy(name string) CircuitBreakerPolicy {
	return CircuitBreakerPolicy{
		Name:             name,
		Enabled:          true,
		PrimaryProvider:  "azure",
		PrimaryModel:     "gpt-4o-ptu",
		FallbackProvider: "azure",
		FallbackModel:    "gpt-4o-paygo",
		Condition: CircuitBreakerCondition{
			Operator: "or",
			Signals: []CircuitBreakerSignal{{
				Source:      "response_header",
				HeaderName:  "X-Ms-Is-Spilled-Over",
				HeaderValue: "true",
			}},
		},
		DefaultCooldown: CircuitBreakerDuration{Duration: 45 * time.Second},
	}
}

func TestCircuitBreakerConfigStoreRoundTrip(t *testing.T) {
	store := setupRDBTestStore(t)
	ctx := context.Background()
	require.NoError(t, migrationAddCircuitBreakerConfigTable(ctx, store.DB(), testMigrationLogger))

	empty, err := store.GetCircuitBreakerConfig(ctx)
	require.NoError(t, err)
	require.Empty(t, empty.Policies)

	config := &CircuitBreakerConfig{Policies: []CircuitBreakerPolicy{validCircuitBreakerPolicy("spillover")}}
	require.NoError(t, store.SetCircuitBreakerConfig(ctx, config))

	stored, err := store.GetCircuitBreakerConfig(ctx)
	require.NoError(t, err)
	require.Len(t, stored.Policies, 1)
	require.Equal(t, "spillover", stored.Policies[0].Name)
	require.Equal(t, "OR", stored.Policies[0].Condition.Operator)
	require.Equal(t, 45*time.Second, stored.Policies[0].DefaultCooldown.Duration)

	// Replacing the document is an upsert of the one row.
	require.NoError(t, store.SetCircuitBreakerConfig(ctx, &CircuitBreakerConfig{}))
	stored, err = store.GetCircuitBreakerConfig(ctx)
	require.NoError(t, err)
	require.Empty(t, stored.Policies)
}

func TestCircuitBreakerConfigValidation(t *testing.T) {
	policy := validCircuitBreakerPolicy("spillover")
	require.NoError(t, ValidateCircuitBreakerPolicy(&policy))
	require.Equal(t, "OR", policy.Condition.Operator)

	both := validCircuitBreakerPolicy("bad")
	both.Condition.Signals[0].HeaderContains = "yes"
	require.Error(t, ValidateCircuitBreakerPolicy(&both))

	stored := &CircuitBreakerConfig{Policies: []CircuitBreakerPolicy{both}}
	require.ErrorIs(t, ValidateCircuitBreakerConfig(stored), ErrConfigUnreadable)
}

func TestCircuitBreakerDurationJSON(t *testing.T) {
	var d CircuitBreakerDuration
	require.NoError(t, d.UnmarshalJSON([]byte(`"1m30s"`)))
	require.Equal(t, 90*time.Second, d.Duration)

	require.NoError(t, d.UnmarshalJSON([]byte(`30000000000`)))
	require.Equal(t, 30*time.Second, d.Duration)

	data, err := d.MarshalJSON()
	require.NoError(t, err)
	require.JSONEq(t, `"30s"`, string(data))

	require.Error(t, d.UnmarshalJSON([]byte(`"-1s"`)))
}
