package circuitbreaker

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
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
		"Retry-After":          "30",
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

// TestSubCircuitBlocksOnlyTheTrippedKey drives the sequence core runs: the
// PreRequestHook sees no selected key (core stamps it later, when its worker
// selects a key), so a single-key sub-circuit cannot redirect there. The
// stamp comes next, as core would write it, and the per-attempt PreLLMHook
// is what refuses the tripped key while a healthy key still goes through.
func TestSubCircuitBlocksOnlyTheTrippedKey(t *testing.T) {
	policy := testPolicy()
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, store := newTestPlugin(t, policy)

	store.Open(circuitKey(policy.Name, "key-a"), time.Minute, time.Now())

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Model != "gpt-4o-ptu" {
		t.Fatalf("with no key selected and the shared circuit closed, the primary route should stand, got %s", req.ChatRequest.Model)
	}

	// Core's worker stamps the key it selected, then the attempt's PreLLMHook runs.
	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	if _, short, err := plugin.PreLLMHook(ctx, req); err != nil || short == nil || short.Error == nil {
		t.Fatalf("the tripped key should be refused at PreLLMHook: short=%v err=%v", short, err)
	} else if short.Error.AllowFallbacks == nil || !*short.Error.AllowFallbacks {
		t.Fatalf("the refusal should allow core fallbacks: %+v", short.Error)
	}

	healthyCtx := schemas.NewBifrostContext(context.Background(), time.Time{})
	healthyCtx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-b")
	if _, short, err := plugin.PreLLMHook(healthyCtx, req); err != nil || short != nil {
		t.Fatalf("the healthy key should pass PreLLMHook: short=%v err=%v", short, err)
	}
}

// TestSharedCircuitRedirectsWithoutSelectedKey covers a key-scoped policy
// whose every key has tripped: PostLLMHook opened the shared circuit, so the
// PreRequestHook redirects even though no key has been selected yet, and the
// rotation gate reports the route as cooling for any key.
func TestSharedCircuitRedirectsWithoutSelectedKey(t *testing.T) {
	policy := testPolicy()
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, store := newTestPlugin(t, policy)

	trip := func(keyID string) {
		t.Helper()
		ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
		ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o-ptu"})
		ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, keyID)
		ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{"x-ms-is-spilled-over": "true"})
		if _, _, err := plugin.PostLLMHook(ctx, nil, nil); err != nil {
			t.Fatalf("PostLLMHook(%s): %v", keyID, err)
		}
	}
	trip("key-a")
	if store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
		t.Fatal("one tripped key must not open the shared circuit")
	}
	trip("key-b")
	if !store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
		t.Fatal("every key tripped should open the shared circuit")
	}

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Model != "gpt-4o-paygo" {
		t.Fatalf("the shared circuit should redirect with no key selected, got %s", req.ChatRequest.Model)
	}
	primaryReq := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	if _, short, err := plugin.PreLLMHook(ctx, primaryReq); err != nil || short == nil || short.Error == nil {
		t.Fatalf("the shared circuit should refuse the attempt on the primary: short=%v err=%v", short, err)
	}
	if got := plugin.Limited(ctx, "azure", "gpt-4o-ptu", "key-a"); got != rotation.LimitCooldown {
		t.Fatalf("Limited(key-a) = %q, want cooldown from the shared circuit", got)
	}
}

// TestPreLLMPoolExcludesTheTrippedKey covers the unpinned pool core actually
// selects from: at PreLLMHook time no key is stamped yet, so the tripped key
// is excluded from the request's eligible keys and the attempt goes ahead on
// a healthy key. When every candidate is tripped, or the only candidate is
// pinned to the tripped key, the attempt is refused with fallbacks allowed.
func TestPreLLMPoolExcludesTheTrippedKey(t *testing.T) {
	policy := testPolicy()
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, store := newTestPlugin(t, policy)
	if err := plugin.store.live.LoadRecords(t.Context(), []livestore.Record{
		livestore.Rec(plugin.store.live.Collections.Providers, &registry.Provider{Name: "azure"}),
		livestore.Rec(plugin.store.live.Collections.ProviderKeys, &registry.ProviderKey{Provider: "azure", Order: 1, Key: schemas.Key{ID: "key-a"}}),
		livestore.Rec(plugin.store.live.Collections.ProviderKeys, &registry.ProviderKey{Provider: "azure", Order: 2, Key: schemas.Key{ID: "key-b"}}),
	}); err != nil {
		t.Fatal(err)
	}
	store.Open(circuitKey(policy.Name, "key-a"), time.Minute, time.Now())

	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o-ptu"}}
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if _, short, err := plugin.PreLLMHook(ctx, req); err != nil || short != nil {
		t.Fatalf("a healthy key remains, so the attempt should proceed: short=%v err=%v", short, err)
	}
	allowed, restricted := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
	if !restricted || len(allowed) != 1 || allowed[0] != "key-b" {
		t.Fatalf("eligible keys = %v (restricted=%v), want only key-b", allowed, restricted)
	}

	pinnedCtx := schemas.NewBifrostContext(context.Background(), time.Time{})
	pinnedCtx.SetFallbackPinnedAPIKeyID("key-a")
	if _, short, err := plugin.PreLLMHook(pinnedCtx, req); err != nil || short == nil || short.Error == nil {
		t.Fatalf("a request pinned to the tripped key should be refused: short=%v err=%v", short, err)
	} else if short.Error.AllowFallbacks == nil || !*short.Error.AllowFallbacks {
		t.Fatalf("the refusal should allow core fallbacks: %+v", short.Error)
	}

	store.Open(circuitKey(policy.Name, "key-b"), time.Minute, time.Now())
	ctx = schemas.NewBifrostContext(context.Background(), time.Time{})
	if _, short, err := plugin.PreLLMHook(ctx, req); err != nil || short == nil || short.Error == nil {
		t.Fatalf("with every candidate tripped the attempt should be refused: short=%v err=%v", short, err)
	}
}

func TestCooldownForClampsHeaderCooldown(t *testing.T) {
	policy := testPolicy()
	policy.CooldownHeader = "Retry-After-Ms"
	policy.DefaultCooldown = types.CircuitBreakerDuration{Duration: time.Minute}

	cases := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{"within the bound", "1000", time.Second},
		{"exactly at the bound", "86400000", maxHeaderCooldown},
		{"just over the bound", "86400001", maxHeaderCooldown},
		{"a hint that would overflow a duration", "9223372036854775807", maxHeaderCooldown},
		{"not a number", "soon", time.Minute},
		{"zero", "0", time.Minute},
		{"negative", "-1000", time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cooldownFor(&policy, map[string]string{"retry-after-ms": tc.header}, time.Now()); got != tc.want {
				t.Fatalf("cooldownFor(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
	if got := cooldownFor(&policy, nil, time.Now()); got != time.Minute {
		t.Fatalf("a missing header should use the policy default, got %v", got)
	}
}

// TestCooldownForUsesRetryAndResetHints pins the cooldown a policy takes from
// the hints providers actually send: a named header carrying a duration or a
// reset time, Retry-After in seconds or as a date, and rate-limit resets.
func TestCooldownForUsesRetryAndResetHints(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	policy := testPolicy()
	policy.DefaultCooldown = types.CircuitBreakerDuration{Duration: time.Minute}

	cases := []struct {
		name    string
		headers map[string]string
		want    time.Duration
	}{
		{"retry-after-ms without a named header", map[string]string{"Retry-After-Ms": "5000"}, 5 * time.Second},
		{"retry-after in seconds", map[string]string{"retry-after": "120"}, 2 * time.Minute},
		{"retry-after as a date", map[string]string{"Retry-After": now.Add(90 * time.Second).Format(http.TimeFormat)}, 90 * time.Second},
		{"request window reset as unix seconds", map[string]string{"x-ratelimit-reset-requests": fmt.Sprint(now.Add(3 * time.Minute).Unix())}, 3 * time.Minute},
		{"anthropic token reset as rfc3339", map[string]string{"anthropic-ratelimit-tokens-reset": now.Add(4 * time.Minute).Format(time.RFC3339)}, 4 * time.Minute},
		{"latest of several resets wins", map[string]string{
			"x-ratelimit-reset-requests": fmt.Sprint(now.Add(time.Minute).Unix()),
			"x-ratelimit-reset-tokens":   fmt.Sprint(now.Add(2 * time.Minute).Unix()),
		}, 2 * time.Minute},
		{"a reset already past falls back to the default", map[string]string{"x-ratelimit-reset": fmt.Sprint(now.Add(-time.Minute).Unix())}, time.Minute},
		{"a huge retry hint is clamped", map[string]string{"retry-after-ms": "999999999999"}, maxHeaderCooldown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cooldownFor(&policy, tc.headers, now); got != tc.want {
				t.Fatalf("cooldownFor = %v, want %v", got, tc.want)
			}
		})
	}

	policy.CooldownHeader = "x-wait"
	if got := cooldownFor(&policy, map[string]string{"x-wait": "90s"}, now); got != 90*time.Second {
		t.Fatalf("a duration in the named header = %v, want 90s", got)
	}
	if got := cooldownFor(&policy, map[string]string{"x-wait": now.Add(45 * time.Second).Format(time.RFC3339)}, now); got != 45*time.Second {
		t.Fatalf("a reset time in the named header = %v, want 45s", got)
	}
}

func BenchmarkCircuitBreakerPreRequestHookOpen(b *testing.B) {
	plugin, store := newTestPlugin(b, testPolicy())
	store.Open(circuitKey("azure-spillover", ""), time.Hour, time.Now())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure", Model: "gpt-4o-ptu",
	}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		req.ChatRequest.Model = "gpt-4o-ptu"
		_ = plugin.PreRequestHook(ctx, req)
	}
}

func BenchmarkCircuitBreakerLimitSource(b *testing.B) {
	plugin, _ := newTestPlugin(b, limitPolicy(types.CircuitBreakerSourceUsageBudget))
	plugin.SetLimits(LimitObservers{UsageBudget: &fakeLimitObserver{route: rotation.LimitUsageBudget}})
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure", Model: "gpt-4o-ptu",
	}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		req.ChatRequest.Model = "gpt-4o-ptu"
		_ = plugin.PreRequestHook(ctx, req)
	}
}

func BenchmarkCircuitBreakerLimitSourceClosed(b *testing.B) {
	plugin, _ := newTestPlugin(b, limitPolicy(types.CircuitBreakerSourceUsageBudget))
	plugin.SetLimits(LimitObservers{UsageBudget: &fakeLimitObserver{}})
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure", Model: "gpt-4o-ptu",
	}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = plugin.PreRequestHook(ctx, req)
	}
}

func BenchmarkCircuitBreakerPreLLMHookKeyScoped(b *testing.B) {
	policy := testPolicy()
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, store := newTestPlugin(b, policy)
	store.Open(circuitKey(policy.Name, "key-a"), time.Hour, time.Now())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure", Model: "gpt-4o-ptu",
	}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ctx.ClearValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys)
		_, _, _ = plugin.PreLLMHook(ctx, req)
	}
}

func BenchmarkCircuitBreakerPreLLMHookNoPolicy(b *testing.B) {
	plugin, _ := newTestPlugin(b, testPolicy())
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "openai", Model: "gpt-4o",
	}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _ = plugin.PreLLMHook(ctx, req)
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

func TestRotationCooldownSkipsOnlyTheFailingPinnedKey(t *testing.T) {
	plugin, store := newTestPlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "azure", Model: "gpt-4o"}}
	if _, short, err := plugin.PreLLMHook(ctx, req); short != nil || err != nil {
		t.Fatalf("first attempt blocked: %v, %v", short, err)
	}
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{
		{KeyID: "limited", FailureClass: schemas.FailureClassRateLimit, RetryAfter: 120000, FailReason: new("rate limited")},
		{KeyID: "healthy"},
	})
	plugin.PostLLMHook(ctx, &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{}}, nil)

	route := attemptRoute{provider: "azure", model: "gpt-4o"}
	if state := store.State()[rotationCircuitKey(route, "limited")]; state.Cooldown != int64(2*time.Minute) {
		t.Fatalf("cooldown = %+v, want the provider's two-minute retry hint", state)
	}
	ctx.SetFallbackPinnedAPIKeyID("limited")
	if _, short, err := plugin.PreLLMHook(ctx, req); short == nil || short.Error == nil || *short.Error.StatusCode != 503 || err != nil {
		t.Fatalf("cooling target should fall through: %v, %v", short, err)
	}
	ctx.SetFallbackPinnedAPIKeyID("healthy")
	if _, short, err := plugin.PreLLMHook(ctx, req); short != nil || err != nil {
		t.Fatalf("healthy key blocked: %v, %v", short, err)
	}
	ctx.SetFallbackPinnedAPIKeyID("limited")
	if plugin.rotationTargetCoolingDown(ctx, route, time.Now().Add(3*time.Minute)) {
		t.Fatal("the target should rejoin after the cooldown")
	}
}

// TestVirtualProviderChainCoolsAFailedMember validates the full setup: a virtual
// provider builds the chain, a reported quota failure cools its key, and the
// next member of the chain stays available.
func TestVirtualProviderChainCoolsAFailedMember(t *testing.T) {
	groups, err := rotation.New(rotation.Settings{Providers: []rotation.VirtualProvider{{
		Name: "team-flash", Strategy: rotation.StrategyOrdered,
		Entries: []rotation.Entry{
			{ID: "opencode", Type: rotation.EntryTypeGroup, Name: "opencode", Weight: 2, Strategy: rotation.StrategyOrdered,
				Members: []rotation.Member{
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-1", Weight: 2},
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-2", Weight: 1},
				}},
			{ID: "deepseek", Type: rotation.EntryTypeGroup, Name: "deepseek", Weight: 1, Strategy: rotation.StrategyOrdered,
				Members: []rotation.Member{
					{Provider: "deepseek", Model: "chat", KeyID: "prepaid-1", Weight: 1},
				}},
		},
	}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "team-flash")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Model: "team-flash"}}
	if err := groups.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	primary, model, rest := req.GetRequestFields()
	pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string)
	type member struct {
		provider schemas.ModelProvider
		model    string
		key      string
	}
	chain := []member{{primary, model, pin}}
	for _, fallback := range rest {
		chain = append(chain, member{fallback.Provider, fallback.Model, fallback.KeyID})
	}
	if len(chain) != 3 || chain[0].key != "sub-1" || chain[1].key != "sub-2" || chain[2].key != "prepaid-1" {
		t.Fatalf("unexpected group chain: %+v", chain)
	}

	breaker, store := newTestPlugin(t)
	gate := func(m member) *schemas.LLMPluginShortCircuit {
		attemptCtx := schemas.NewBifrostContext(t.Context(), time.Time{})
		attemptCtx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
		attemptCtx.SetFallbackPinnedAPIKeyID(m.key)
		attemptReq := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: m.provider, Model: m.model}}
		_, short, err := breaker.PreLLMHook(attemptCtx, attemptReq)
		if err != nil {
			t.Fatal(err)
		}
		return short
	}
	for _, m := range chain {
		if short := gate(m); short != nil {
			t.Fatalf("healthy member %+v was blocked: %v", m, short)
		}
	}

	route := attemptRoute{provider: "opencode-go", model: "flash"}
	observeCtx := schemas.NewBifrostContext(t.Context(), time.Time{})
	observeCtx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	observeCtx.SetValue(attemptRouteKey, route)
	observeCtx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{
		KeyID: "sub-1", FailureClass: schemas.FailureClassQuota, RetryAfter: 1000, FailReason: new("quota exceeded"),
	}})
	breaker.PostLLMHook(observeCtx, nil, nil)
	if state := store.State()[rotationCircuitKey(route, "sub-1")]; state.Cooldown != int64(time.Second) {
		t.Fatalf("quota hint did not cool the member: %+v", state)
	}
	if short := gate(chain[0]); short == nil || short.Error == nil ||
		(short.Error.AllowFallbacks != nil && !*short.Error.AllowFallbacks) {
		t.Fatalf("cooled member must fall through to the next one: %v", short)
	}
	for _, m := range chain[1:] {
		if short := gate(m); short != nil {
			t.Fatalf("healthy member %+v was blocked after cooldown: %v", m, short)
		}
	}
}

func TestQuotaCoolsTheKeyForSiblingModels(t *testing.T) {
	plugin, store := newTestPlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "opencode-go", model: "flash"})
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{
		KeyID: "sub-1", FailureClass: schemas.FailureClassQuota, RetryAfter: 1000, FailReason: new("quota"),
	}})
	plugin.PostLLMHook(ctx, nil, nil)

	if !store.IsOpen(rotationKeyCircuitKey("opencode-go", "sub-1"), time.Now()) {
		t.Fatal("quota should cool the key across all models of the provider")
	}
	for _, model := range []string{"flash", "flash-lite", "flash-pro"} {
		attemptCtx := schemas.NewBifrostContext(t.Context(), time.Time{})
		attemptCtx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
		attemptCtx.SetFallbackPinnedAPIKeyID("sub-1")
		req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "opencode-go", Model: model}}
		_, short, err := plugin.PreLLMHook(attemptCtx, req)
		if err != nil || short == nil || short.Error == nil {
			t.Fatalf("sibling model %s should skip the cooling key: %v, %v", model, short, err)
		}
	}
	healthyCtx := schemas.NewBifrostContext(t.Context(), time.Time{})
	healthyCtx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	healthyCtx.SetFallbackPinnedAPIKeyID("sub-2")
	if _, short, err := plugin.PreLLMHook(healthyCtx, &schemas.BifrostRequest{
		ChatRequest: &schemas.BifrostChatRequest{Provider: "opencode-go", Model: "flash-lite"},
	}); err != nil || short != nil {
		t.Fatalf("a different key should stay usable: %v, %v", short, err)
	}
}

func TestRotationSkipsOpenPolicyWithoutChangingItsRoute(t *testing.T) {
	policy := testPolicy()
	plugin, store := newTestPlugin(t, policy)
	store.Open(circuitKey(policy.Name, ""), time.Minute, time.Now())
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: schemas.ModelProvider(policy.PrimaryProvider), Model: policy.PrimaryModel,
	}}
	if err := plugin.PreRequestHook(ctx, req); err != nil || req.ChatRequest.Model != policy.PrimaryModel {
		t.Fatalf("the policy rewrote a member of the pool: %v, %v", req.ChatRequest, err)
	}
	if _, short, err := plugin.PreLLMHook(ctx, req); short == nil || short.Error == nil || err != nil {
		t.Fatalf("open member should be skipped: %v, %v", short, err)
	}
}

func TestRotationDoesNotOpenPolicyForALocalBudgetRejection(t *testing.T) {
	policy := testPolicy()
	policy.Condition.Signals = []types.CircuitBreakerSignal{{Source: types.CircuitBreakerSourceStatus, StatusCode: 429}}
	plugin, store := newTestPlugin(t, policy)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: policy.PrimaryProvider, model: policy.PrimaryModel})
	plugin.PostLLMHook(ctx, nil, &schemas.BifrostError{StatusCode: new(429), IsBifrostError: true})
	if store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
		t.Fatal("a local budget rejection should not open an upstream circuit")
	}
}

// fakeLimitObserver answers a limit question without a plugin pipeline. An
// empty keyID is the route-level answer, the map holds per-key answers.
type fakeLimitObserver struct {
	route rotation.LimitReason
	byKey map[string]rotation.LimitReason
}

func (o *fakeLimitObserver) Limited(_ *schemas.BifrostContext, _ schemas.ModelProvider, _, keyID string) rotation.LimitReason {
	if keyID == "" {
		return o.route
	}
	return o.byKey[keyID]
}

func limitPolicy(source string) types.CircuitBreakerPolicy {
	policy := testPolicy()
	policy.Condition = types.CircuitBreakerCondition{
		Operator: "OR",
		Signals:  []types.CircuitBreakerSignal{{Source: source}},
	}
	return policy
}

func redirectRequest(t *testing.T, plugin *Plugin, ctx *schemas.BifrostContext) string {
	t.Helper()
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure", Model: "gpt-4o-ptu",
	}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	return req.ChatRequest.Model
}

func TestBudgetLimitCircuitFollowsTheGate(t *testing.T) {
	policy := limitPolicy(types.CircuitBreakerSourceUsageBudget)
	plugin, store := newTestPlugin(t, policy)
	budget := &fakeLimitObserver{byKey: map[string]rotation.LimitReason{"key-a": rotation.LimitUsageBudget}}
	plugin.SetLimits(LimitObservers{UsageBudget: budget})

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-paygo" {
		t.Fatalf("spent budget should reroute, got %s", got)
	}
	if store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
		t.Fatal("a limit source must not latch a timed circuit")
	}

	delete(budget.byKey, "key-a")
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-ptu" {
		t.Fatalf("a reset budget should probe the primary, got %s", got)
	}
}

func TestLimitSignalsDoNotLatchOnResponse(t *testing.T) {
	for _, source := range []string{types.CircuitBreakerSourceUsageBudget, types.CircuitBreakerSourceGovernanceLimit} {
		t.Run(source, func(t *testing.T) {
			policy := limitPolicy(source)
			plugin, store := newTestPlugin(t, policy)
			ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
			ctx.SetValue(attemptRouteKey, attemptRoute{provider: policy.PrimaryProvider, model: policy.PrimaryModel})
			ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{"x-spill": "true"})
			if _, _, err := plugin.PostLLMHook(ctx, nil, nil); err != nil {
				t.Fatalf("PostLLMHook: %v", err)
			}
			if store.IsOpen(circuitKey(policy.Name, ""), time.Now()) {
				t.Fatal("a limit-only condition must not open a timed circuit")
			}
		})
	}
}

func TestGovernanceLimitAppliesToKeyScopedPolicy(t *testing.T) {
	policy := limitPolicy(types.CircuitBreakerSourceGovernanceLimit)
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, _ := newTestPlugin(t, policy)
	plugin.SetLimits(LimitObservers{Governance: &fakeLimitObserver{route: rotation.LimitGovernance}})

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "key-a")
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-paygo" {
		t.Fatalf("a governance limit should reroute a key-scoped policy, got %s", got)
	}
}

func TestBudgetLimitRequiresEveryPolicyKey(t *testing.T) {
	policy := limitPolicy(types.CircuitBreakerSourceUsageBudget)
	policy.PrimaryKeyIDs = []string{"key-a", "key-b"}
	plugin, _ := newTestPlugin(t, policy)
	budget := &fakeLimitObserver{byKey: map[string]rotation.LimitReason{
		"key-a": rotation.LimitUsageBudget,
	}}
	plugin.SetLimits(LimitObservers{UsageBudget: budget})

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-ptu" {
		t.Fatalf("one spent key must not reroute all traffic, got %s", got)
	}
	budget.byKey["key-b"] = rotation.LimitUsageBudget
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-paygo" {
		t.Fatalf("all spent keys should reroute, got %s", got)
	}
}

func TestBudgetLimitIgnoresKeysOutsideThePolicy(t *testing.T) {
	policy := limitPolicy(types.CircuitBreakerSourceUsageBudget)
	policy.PrimaryKeyIDs = []string{"key-a"}
	plugin, _ := newTestPlugin(t, policy)
	budget := &fakeLimitObserver{byKey: map[string]rotation.LimitReason{
		"key-a": rotation.LimitUsageBudget,
		"other": rotation.LimitUsageBudget,
	}}
	plugin.SetLimits(LimitObservers{UsageBudget: budget})

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeySelectedKeyID, "other")
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-ptu" {
		t.Fatalf("a key outside the policy must not be rerouted, got %s", got)
	}
}

func TestAndLimitSignalsRequireEverySource(t *testing.T) {
	policy := testPolicy()
	policy.Condition = types.CircuitBreakerCondition{
		Operator: "AND",
		Signals: []types.CircuitBreakerSignal{
			{Source: types.CircuitBreakerSourceUsageBudget},
			{Source: types.CircuitBreakerSourceGovernanceLimit},
		},
	}
	plugin, _ := newTestPlugin(t, policy)
	budget := &fakeLimitObserver{route: rotation.LimitUsageBudget}
	governance := &fakeLimitObserver{}
	plugin.SetLimits(LimitObservers{UsageBudget: budget, Governance: governance})

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-ptu" {
		t.Fatalf("one exhausted source must not reroute an AND condition, got %s", got)
	}
	governance.route = rotation.LimitGovernance
	if got := redirectRequest(t, plugin, ctx); got != "gpt-4o-paygo" {
		t.Fatalf("both exhausted sources should reroute, got %s", got)
	}
}

func TestLimitedReportsTheLimitReason(t *testing.T) {
	plugin, _ := newTestPlugin(t, limitPolicy(types.CircuitBreakerSourceUsageBudget))
	plugin.SetLimits(LimitObservers{UsageBudget: &fakeLimitObserver{route: rotation.LimitUsageBudget}})
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	if got := plugin.Limited(ctx, "azure", "gpt-4o-ptu", ""); got != rotation.LimitUsageBudget {
		t.Fatalf("Limited = %q, want usage_budget", got)
	}

	plugin, _ = newTestPlugin(t, limitPolicy(types.CircuitBreakerSourceGovernanceLimit))
	plugin.SetLimits(LimitObservers{Governance: &fakeLimitObserver{route: rotation.LimitGovernance}})
	if got := plugin.Limited(ctx, "azure", "gpt-4o-ptu", ""); got != rotation.LimitGovernance {
		t.Fatalf("Limited = %q, want governance", got)
	}
}

func TestLimitedFollowsCooldownsAndPolicies(t *testing.T) {
	policy := testPolicy()
	policy.PrimaryKeyIDs = nil
	p, store := newTestPlugin(t, policy)
	route := attemptRoute{provider: "opencode-go", model: "flash"}
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	limited := func(provider, model, keyID string) bool {
		return p.Limited(ctx, schemas.ModelProvider(provider), model, keyID) == rotation.LimitCooldown
	}
	if limited(route.provider, route.model, "k") || limited(policy.PrimaryProvider, policy.PrimaryModel, "") {
		t.Fatal("nothing is cooling yet")
	}

	now := time.Now()
	store.Open(rotationCircuitKey(route, "k"), time.Minute, now)
	if !limited(route.provider, route.model, "k") || limited(route.provider, route.model, "") || limited(route.provider, route.model, "other") {
		t.Fatal("a key cooldown must limit that key on that route only")
	}
	store.Open(rotationKeyCircuitKey(route.provider, "q"), time.Minute, now)
	if !limited(route.provider, "sibling", "q") {
		t.Fatal("a spent quota must limit the key on every model")
	}
	store.Open(circuitKey(policy.Name, ""), time.Minute, now)
	if !limited(policy.PrimaryProvider, policy.PrimaryModel, "") {
		t.Fatal("an open route policy must limit the route")
	}
	if !limited(policy.PrimaryProvider, policy.PrimaryModel, "k") {
		t.Fatal("an open route circuit must limit a keyed query too")
	}
}

func TestBudgetLimitIgnoresIneligibleKeys(t *testing.T) {
	live := livestoretest.New(t)
	disabled := false
	if err := live.LoadRecords(t.Context(), []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: "azure"}),
		livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{Provider: "azure", Order: 1, Key: schemas.Key{ID: "disabled", Enabled: &disabled}}),
		livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{Provider: "azure", Order: 2, Key: schemas.Key{ID: "enabled"}}),
	}); err != nil {
		t.Fatal(err)
	}
	policy := limitPolicy(types.CircuitBreakerSourceUsageBudget)
	store, err := NewStore(context.Background(), live)
	if err != nil {
		t.Fatal(err)
	}
	store.SetPolicies(&types.CircuitBreakerConfig{Policies: []types.CircuitBreakerPolicy{policy}})
	plugin := NewWithStore(store, nil)
	plugin.SetLimits(LimitObservers{UsageBudget: &fakeLimitObserver{byKey: map[string]rotation.LimitReason{
		"enabled": rotation.LimitUsageBudget,
	}}})
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	if got := plugin.Limited(ctx, "azure", "gpt-4o-ptu", ""); got != rotation.LimitUsageBudget {
		t.Fatalf("Limited = %q, want the eligible key's spent budget", got)
	}
}

// TestSecondPolicyForSameRouteTrips ensures every policy configured for one
// provider/model route is evaluated, not only the first one stored.
func TestSecondPolicyForSameRouteTrips(t *testing.T) {
	first := testPolicy()
	second := testPolicy()
	second.Name = "azure-429"
	second.Condition = types.CircuitBreakerCondition{
		Operator: "OR",
		Signals:  []types.CircuitBreakerSignal{{Source: types.CircuitBreakerSourceStatus, StatusCode: 429}},
	}
	plugin, store := newTestPlugin(t, first, second)

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o-ptu"})
	if _, _, err := plugin.PostLLMHook(ctx, nil, &schemas.BifrostError{StatusCode: schemas.Ptr(429)}); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	if !store.IsOpen(circuitKey(second.Name, ""), time.Now()) {
		t.Fatal("the second policy for the route should open on its 429 signal")
	}
	if store.IsOpen(circuitKey(first.Name, ""), time.Now()) {
		t.Fatal("the first policy's header signal did not match, so its circuit should stay closed")
	}
	if got := plugin.Limited(ctx, "azure", "gpt-4o-ptu", ""); got != rotation.LimitCooldown {
		t.Fatalf("Limited = %q, want cooldown from the second policy", got)
	}
}

// TestFallbacklessPolicyLeavesTheRouteAndLetsFallbacksAdvance covers a policy
// configured per model for a virtual provider: it names no fallback of its
// own, so an open circuit must not rewrite the request to an empty route. The
// attempt is refused with fallbacks allowed instead, and a virtual provider
// skips the member through Limited.
func TestFallbacklessPolicyLeavesTheRouteAndLetsFallbacksAdvance(t *testing.T) {
	policy := testPolicy()
	policy.FallbackProvider = ""
	policy.FallbackModel = ""
	plugin, store := newTestPlugin(t, policy)
	store.Open(circuitKey(policy.Name, ""), time.Minute, time.Now())

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{
		Provider: "azure",
		Model:    "gpt-4o-ptu",
	}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatalf("PreRequestHook: %v", err)
	}
	if req.ChatRequest.Provider != "azure" || req.ChatRequest.Model != "gpt-4o-ptu" {
		t.Fatalf("a fallbackless policy rewrote the route to %s/%s", req.ChatRequest.Provider, req.ChatRequest.Model)
	}
	if _, short, err := plugin.PreLLMHook(ctx, req); err != nil || short == nil || short.Error == nil {
		t.Fatalf("the open circuit should refuse the attempt: short=%v err=%v", short, err)
	} else if short.Error.AllowFallbacks == nil || !*short.Error.AllowFallbacks {
		t.Fatalf("the refusal should allow core fallbacks: %+v", short.Error)
	}
	if got := plugin.Limited(ctx, "azure", "gpt-4o-ptu", ""); got != rotation.LimitCooldown {
		t.Fatalf("Limited = %q, want cooldown so a virtual provider advances", got)
	}
}

// TestRotationTimeoutCoolsTheKey ensures a timed-out rotation attempt parks
// its key on that route, so the next request advances instead of paying the
// same timeout again.
func TestRotationTimeoutCoolsTheKey(t *testing.T) {
	plugin, store := newTestPlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o"})
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{
		{KeyID: "slow", FailureClass: schemas.FailureClassTimeout, FailReason: new("request_timed_out")},
		{KeyID: "healthy"},
	})
	plugin.PostLLMHook(ctx, &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{}}, nil)

	route := attemptRoute{provider: "azure", model: "gpt-4o"}
	if state := store.State()[rotationCircuitKey(route, "slow")]; state.Cooldown != int64(defaultCooldown) {
		t.Fatalf("timeout cooldown = %+v, want the default %v", state, defaultCooldown)
	}
	if got := plugin.Limited(ctx, "azure", "gpt-4o", "slow"); got != rotation.LimitCooldown {
		t.Fatalf("Limited(slow) = %q, want cooldown", got)
	}
	if got := plugin.Limited(ctx, "azure", "gpt-4o", "healthy"); got != "" {
		t.Fatalf("Limited(healthy) = %q, want no limit", got)
	}
}

// TestRotationRetryAfterIsClamped ensures a huge provider retry hint cannot
// overflow the cooldown into the past.
func TestRotationRetryAfterIsClamped(t *testing.T) {
	plugin, store := newTestPlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o"})
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{
		{KeyID: "limited", FailureClass: schemas.FailureClassRateLimit, RetryAfter: 9223372036854775807, FailReason: new("rate limited")},
		{KeyID: "healthy"},
	})
	plugin.PostLLMHook(ctx, &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{}}, nil)

	route := attemptRoute{provider: "azure", model: "gpt-4o"}
	if state := store.State()[rotationCircuitKey(route, "limited")]; state.Cooldown != int64(maxHeaderCooldown) {
		t.Fatalf("cooldown = %+v, want the %v clamp", state, maxHeaderCooldown)
	}
}

// TestRotationSuccessWindowParksTheKeyUntilReset ensures a successful response
// whose request window already reports zero remaining parks the served key
// until the window's reset, so a virtual provider advances before the next
// request is refused.
func TestRotationSuccessWindowParksTheKeyUntilReset(t *testing.T) {
	plugin, store := newTestPlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(attemptRouteKey, attemptRoute{provider: "azure", model: "gpt-4o"})
	reset := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{
		"x-ratelimit-limit-requests":     "100",
		"x-ratelimit-remaining-requests": "0",
		"x-ratelimit-reset-requests":     fmt.Sprint(reset.Unix()),
	})
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{KeyID: "served"}})
	plugin.PostLLMHook(ctx, &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{}}, nil)

	route := attemptRoute{provider: "azure", model: "gpt-4o"}
	state, ok := store.State()[rotationCircuitKey(route, "served")]
	if !ok {
		t.Fatal("a zero-remaining success window should park the served key")
	}
	if state.ExpiresAt.Before(time.Now().Add(4*time.Minute)) || state.ExpiresAt.After(reset.Add(time.Second)) {
		t.Fatalf("parked until %v, want the window reset %v", state.ExpiresAt, reset)
	}
	if got := plugin.Limited(ctx, "azure", "gpt-4o", "served"); got != rotation.LimitCooldown {
		t.Fatalf("Limited(served) = %q, want cooldown until the reset", got)
	}
}
