package circuitbreaker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/twsl/bifrost/twsl/types"
)

func testPolicy() types.CircuitBreakerPolicy {
	return types.CircuitBreakerPolicy{
		Name:             "azure-spillover",
		Enabled:          true,
		PrimaryProvider:  "azure",
		PrimaryModel:     "gpt-4o-ptu",
		FallbackProvider: "azure",
		FallbackModel:    "gpt-4o-paygo",
		Condition: types.CircuitBreakerCondition{
			Operator: "OR",
			Signals: []types.CircuitBreakerSignal{{
				Source:      "response_header",
				HeaderName:  "X-Ms-Is-Spilled-Over",
				HeaderValue: "true",
			}},
		},
		DefaultCooldown: types.CircuitBreakerDuration{Duration: time.Minute},
	}
}

func newTestPlugin(t testing.TB, policies ...types.CircuitBreakerPolicy) (*Plugin, *Store) {
	t.Helper()
	live := livestoretest.New(t)
	store, err := NewStore(context.Background(), live)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	store.SetPolicies(&types.CircuitBreakerConfig{Policies: policies})
	return NewWithStore(store, nil), store
}

func TestConditionMatchesSignals(t *testing.T) {
	condition := types.CircuitBreakerCondition{
		Operator: "AND",
		Signals: []types.CircuitBreakerSignal{
			{Source: "response_header", HeaderName: "X-Spill"},
			{Source: "response_header", HeaderName: "X-Region", HeaderContains: "east"},
		},
	}
	cases := []struct {
		name    string
		headers map[string]string
		want    bool
	}{
		{"both signals present", map[string]string{"x-spill": "true", "X-REGION": "useast-1"}, true},
		{"contains is case insensitive", map[string]string{"X-SPILL": "1", "x-region": "EAST"}, true},
		{"one signal missing", map[string]string{"x-spill": "true"}, false},
		{"no headers", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := conditionMatches(&condition, tc.headers, 200); got != tc.want {
				t.Fatalf("conditionMatches = %v, want %v", got, tc.want)
			}
		})
	}

	condition.Operator = "OR"
	if !conditionMatches(&condition, map[string]string{"x-spill": "yes"}, 200) {
		t.Fatal("OR condition should open when any signal matches")
	}
}

func TestConditionMatchesStatusSignals(t *testing.T) {
	condition := types.CircuitBreakerCondition{
		Operator: "AND",
		Signals: []types.CircuitBreakerSignal{
			{Source: types.CircuitBreakerSourceStatus, StatusCode: 429},
			{Source: types.CircuitBreakerSourceStatus, StatusMin: 500, StatusMax: 599},
		},
	}
	// AND cannot match two different statuses on one response.
	if conditionMatches(&condition, nil, 429) {
		t.Fatal("429 must not satisfy the 5xx range signal")
	}
	condition.Operator = "OR"
	cases := []struct {
		status int
		want   bool
	}{
		{429, true},
		{503, true},
		{400, false},
		{0, false},
	}
	for _, tc := range cases {
		if got := conditionMatches(&condition, nil, tc.status); got != tc.want {
			t.Fatalf("status %d: got %v, want %v", tc.status, got, tc.want)
		}
	}

	openEnded := types.CircuitBreakerCondition{
		Operator: "OR",
		Signals:  []types.CircuitBreakerSignal{{Source: types.CircuitBreakerSourceStatus, StatusMin: 500}},
	}
	for _, status := range []int{500, 599, 700} {
		if !conditionMatches(&openEnded, nil, status) {
			t.Fatalf("status %d should match an open-ended 5xx range", status)
		}
	}
}

func TestStatusSignalOpensCircuit(t *testing.T) {
	policy := testPolicy()
	policy.Condition = types.CircuitBreakerCondition{
		Operator: "OR",
		Signals:  []types.CircuitBreakerSignal{{Source: types.CircuitBreakerSourceStatus, StatusCode: 429}},
	}
	plugin, store := newTestPlugin(t, policy)
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o-ptu"})
	bifrostErr := &schemas.BifrostError{StatusCode: schemas.Ptr(429)}

	if _, _, err := plugin.PostLLMHook(ctx, nil, bifrostErr); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	if !store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
		t.Fatal("a 429 response should open the circuit")
	}

	store.Reset()
	if _, _, err := plugin.PostLLMHook(ctx, nil, &schemas.BifrostError{StatusCode: schemas.Ptr(400)}); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	if store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
		t.Fatal("a 400 response should not open a 429-only circuit")
	}
}

func TestRecentHeadersRecordedForEveryRoute(t *testing.T) {
	plugin, store := newTestPlugin(t, testPolicy())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	// A route with no policy still records: the editor needs suggestions when
	// the first policy for a model is being created.
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "unconfigured-model"})
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{
		"x-ms-is-spilled-over": "true",
		"Retry-After":         "30",
	})
	if _, _, err := plugin.PostLLMHook(ctx, nil, nil); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	names := store.RecentHeaders("azure", "unconfigured-model")
	if len(names) != 2 {
		t.Fatalf("recent header names = %v, want two names", names)
	}
	if !hasHeaderName(names, "x-ms-is-spilled-over") || !hasHeaderName(names, "Retry-After") {
		t.Fatalf("recent header names = %v, want both observed names", names)
	}
	if got := store.RecentHeaders("azure", "other-model"); got != nil {
		t.Fatalf("unseen route returned %v, want nil", got)
	}
	// Repeating the same response does not replace the stored value.
	before, _ := store.headers.Get(headerRouteKey{provider: "azure", model: "unconfigured-model"})
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{"x-ms-is-spilled-over": "false"})
	if _, _, err := plugin.PostLLMHook(ctx, nil, nil); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	after, _ := store.headers.Get(headerRouteKey{provider: "azure", model: "unconfigured-model"})
	if before != after {
		t.Fatal("a response with no new header names must not republish the entry")
	}
}

func TestRecordHeadersIsBounded(t *testing.T) {
	_, store := newTestPlugin(t, testPolicy())
	for i := 0; i < maxRecentHeaderNames+10; i++ {
		store.RecordHeaders("azure", "gpt-4o", map[string]string{fmt.Sprintf("X-%d", i): "1"})
	}
	names := store.RecentHeaders("azure", "gpt-4o")
	if len(names) != maxRecentHeaderNames {
		t.Fatalf("got %d names, want the cap of %d", len(names), maxRecentHeaderNames)
	}
	if !hasHeaderName(names, fmt.Sprintf("X-%d", maxRecentHeaderNames+9)) {
		t.Fatal("the most recently seen header should be kept")
	}
}

func TestOpenCircuitRedirectsAndExpires(t *testing.T) {
	plugin, store := newTestPlugin(t, testPolicy())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure",
		Model:    "gpt-4o-ptu",
	}}

	// The response signal opens the circuit.
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{
		"x-ms-is-spilled-over": "TRUE",
	})
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o-ptu"})
	if _, _, err := plugin.PostLLMHook(ctx, nil, nil); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	if !store.IsOpen(circuitKey("azure-spillover", ""), time.Now()) {
		t.Fatal("circuit should be open after a matching signal")
	}

	// A subsequent request is rerouted without contacting the primary.
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Provider != "azure" || req.ChatRequest.Model != "gpt-4o-paygo" {
		t.Fatalf("request went to %s/%s, want the fallback", req.ChatRequest.Provider, req.ChatRequest.Model)
	}

	// Once the cooldown passes the primary is used again.
	store.Open(circuitKey("azure-spillover", ""), time.Nanosecond, time.Now().Add(-time.Second))
	if store.IsOpen(circuitKey("azure-spillover", ""), time.Now()) {
		t.Fatal("circuit should be closed after its cooldown")
	}
	req = &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Model != "gpt-4o-ptu" {
		t.Fatalf("request should probe the primary, got %s", req.ChatRequest.Model)
	}
}

func TestSubCircuitOnlyRedirectsTheTrippedKey(t *testing.T) {
	policy := testPolicy()
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, store := newTestPlugin(t, policy)

	subKey := circuitKey(policy.Name, "key-a")
	store.Open(subKey, time.Minute, time.Now())

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Model != "gpt-4o-paygo" {
		t.Fatalf("key-a should be redirected, got %s", req.ChatRequest.Model)
	}

	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-b")
	req = &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Model != "gpt-4o-ptu" {
		t.Fatalf("healthy key should stay on the primary, got %s", req.ChatRequest.Model)
	}
}

func BenchmarkCircuitBreakerPreRequestHookDisabled(b *testing.B) {
	plugin, _ := newTestPlugin(b)
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "openai", Model: "gpt-4o"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = plugin.PreRequestHook(ctx, req)
	}
}

func BenchmarkCircuitBreakerPostLLMHookDisabled(b *testing.B) {
	plugin, _ := newTestPlugin(b)
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _ = plugin.PostLLMHook(ctx, nil, nil)
	}
}

func BenchmarkCircuitBreakerPreRequestHook(b *testing.B) {
	plugin, _ := newTestPlugin(b, testPolicy())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "openai", Model: "gpt-4o"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = plugin.PreRequestHook(ctx, req)
	}
}

func BenchmarkCircuitBreakerPostLLMHookRecordingHeaders(b *testing.B) {
	plugin, _ := newTestPlugin(b, testPolicy())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	// A route without a policy isolates the cost of recording recent headers.
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "unconfigured"})
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{
		"x-ms-is-spilled-over": "true",
		"retry-after-ms":       "30",
	})
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _ = plugin.PostLLMHook(ctx, nil, nil)
	}
}

func BenchmarkCircuitBreakerPostLLMHook(b *testing.B) {
	plugin, _ := newTestPlugin(b, testPolicy())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "openai", Model: "gpt-4o"}}
	provider, model, _ := req.GetRequestFields()
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: string(provider), model: model})
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _ = plugin.PostLLMHook(ctx, nil, nil)
	}
}
