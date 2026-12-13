package authproviders

import (
	"context"
	"strings"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	"github.com/twsl/bifrost/twsl/tables"
)

func testPlugin(t *testing.T) *Plugin {
	t.Helper()
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	accounts, err := live.NewTable[string, *tables.TableAuthAccount](t.Context(), "test_accounts")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := live.NewTable[string, []*tables.TableAuthAccount](t.Context(), "test_snapshot")
	if err != nil {
		t.Fatal(err)
	}
	cooldowns, err := live.NewTable[string, time.Time](t.Context(), "test_cooldowns")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(t.Context(), DefaultEndpoints(), live)
	if err != nil {
		t.Fatal(err)
	}
	return &Plugin{
		config:    &Config{},
		logger:    bifrost.NewDefaultLogger(schemas.LogLevelError),
		live:      live,
		accounts:  accounts,
		snapshot:  snapshot,
		cooldowns: cooldowns,
		engine:    engine,
	}
}

func TestInjectClaudeUsesBearerAndOAuthBeta(t *testing.T) {
	p := testPlugin(t)
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	// A caller's own extra headers must survive; only the credential is replaced.
	ctx.SetValue(schemas.BifrostContextKeyExtraHeaders, map[string][]string{"x-custom": {"kept"}})
	p.injectClaude(ctx, "sk-ant-oat01-example", "session-1")

	headers, ok := ctx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if !ok {
		t.Fatal("no extra headers were set")
	}
	if len(headers["Authorization"]) != 1 || headers["Authorization"][0] != "Bearer sk-ant-oat01-example" {
		t.Fatalf("authorization = %v", headers["Authorization"])
	}
	if len(headers["x-custom"]) != 1 || headers["x-custom"][0] != "kept" {
		t.Fatalf("caller header was lost: %v", headers["x-custom"])
	}
	beta := strings.Join(headers["anthropic-beta"], ",")
	if !strings.Contains(beta, ClaudeOAuthBeta) || !strings.Contains(beta, "claude-code-20250219") {
		t.Fatalf("beta = %q", beta)
	}
	for _, field := range []struct{ key, want string }{
		{"x-app", "cli"},
		{"anthropic-version", "2023-06-01"},
		{"anthropic-dangerous-direct-browser-access", "true"},
		{"x-claude-code-session-id", "session-1"},
	} {
		if got := strings.Join(headers[field.key], ","); got != field.want {
			t.Errorf("%s = %q, want %q", field.key, got, field.want)
		}
	}
	if strings.Join(headers["x-client-request-id"], "") == "" {
		t.Error("a fresh request id must be sent on every attempt")
	}
	if skip, _ := ctx.Value(schemas.BifrostContextKeySkipKeySelection).(bool); !skip {
		t.Fatal("key selection must be skipped so the provider sends the injected bearer")
	}
}

func TestPreLLMHookUsesDirectKeyForCodex(t *testing.T) {
	p := testPlugin(t)
	account := &tables.TableAuthAccount{
		ID:          "acct-1",
		Kind:        string(KindCodex),
		Provider:    "openai",
		Name:        "user@example.com",
		Enabled:     true,
		Status:      "ready",
		AccessToken: "codex-token",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	p.accounts.Put(account.ID, account)
	p.snapshot.Put(allKey, []*tables.TableAuthAccount{account})

	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(accountKey, account.ID)
	req := &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpenAI},
	}
	if _, short, err := p.PreLLMHook(ctx, req); err != nil || short != nil {
		t.Fatalf("pre hook = %v, %v", short, err)
	}
	key, ok := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key)
	if !ok || key.Value.GetValue() != "codex-token" {
		t.Fatalf("direct key = %+v, %v", key, ok)
	}
}

// BenchmarkPreLLMHookWarm measures the cost an opted-in request pays on every
// attempt: two live-table loads and a context write, with no token exchange.
func BenchmarkPreLLMHookWarm(b *testing.B) {
	live, err := livestore.New()
	if err != nil {
		b.Fatal(err)
	}
	defer live.Close()
	accounts, err := live.NewTable[string, *tables.TableAuthAccount](b.Context(), "bench_accounts")
	if err != nil {
		b.Fatal(err)
	}
	snapshot, err := live.NewTable[string, []*tables.TableAuthAccount](b.Context(), "bench_snapshot")
	if err != nil {
		b.Fatal(err)
	}
	cooldowns, err := live.NewTable[string, time.Time](b.Context(), "bench_cooldowns")
	if err != nil {
		b.Fatal(err)
	}
	account := &tables.TableAuthAccount{ID: "a", Kind: string(KindClaude), Enabled: true, AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}
	accounts.Put(account.ID, account)
	snapshot.Put(allKey, []*tables.TableAuthAccount{account})
	engine, err := NewEngine(b.Context(), DefaultEndpoints(), live)
	if err != nil {
		b.Fatal(err)
	}
	p := &Plugin{config: &Config{}, logger: bifrost.NewDefaultLogger(schemas.LogLevelError),
		live: live, accounts: accounts, snapshot: snapshot, cooldowns: cooldowns, engine: engine}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
		ctx.SetValue(accountKey, account.ID)
		req := &schemas.BifrostRequest{RequestType: schemas.ChatCompletionRequest,
			ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.Anthropic}}
		if _, _, err := p.PreLLMHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMarkerHelpers(t *testing.T) {
	if got := MarkerValue("acct-1"); got != "twsl-auth:acct-1" {
		t.Fatalf("MarkerValue = %q", got)
	}
	if id, ok := MarkerAccountID("twsl-auth:acct-1"); !ok || id != "acct-1" {
		t.Fatalf("MarkerAccountID = %q, %v", id, ok)
	}
	for _, value := range []string{"", "sk-ant-api03-x", "twsl-auth:", "twsl-authx acct-1"} {
		if _, ok := MarkerAccountID(value); ok {
			t.Fatalf("MarkerAccountID(%q) must not match", value)
		}
	}
}

func loadAnthropicKeys(t *testing.T, p *Plugin, keys ...schemas.Key) {
	t.Helper()
	recs := []livestore.Record{
		livestore.Rec(p.live.Collections.Providers, &registry.Provider{Name: schemas.Anthropic}),
	}
	for i := range keys {
		recs = append(recs, livestore.Rec(p.live.Collections.ProviderKeys,
			&registry.ProviderKey{Provider: schemas.Anthropic, Order: int64(i + 1), Key: keys[i]}))
	}
	if err := p.live.LoadRecords(t.Context(), recs); err != nil {
		t.Fatal(err)
	}
}

func TestSelectAccountBindsSubscriptionKeys(t *testing.T) {
	account := &tables.TableAuthAccount{
		ID: "acct-1", Kind: string(KindClaude), Provider: "anthropic", Name: "a@example.com",
		Enabled: true, Status: "ready", AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour),
	}
	subKey := schemas.Key{ID: "sub-1", Name: "a@example.com", Value: *schemas.NewSecretVar(MarkerValue(account.ID))}
	apiKey := schemas.Key{ID: "api-1", Name: "prod", Value: *schemas.NewSecretVar("sk-ant-api03-x")}
	req := &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.Anthropic},
	}
	newCtx := func() *schemas.BifrostContext {
		return schemas.NewBifrostContext(context.Background(), time.Time{})
	}
	setup := func(keys ...schemas.Key) *Plugin {
		p := testPlugin(t)
		p.accounts.Put(account.ID, account)
		p.snapshot.Put(allKey, []*tables.TableAuthAccount{account})
		if len(keys) > 0 {
			loadAnthropicKeys(t, p, keys...)
		}
		return p
	}

	// An enabled account alone never hijacks a provider request.
	if got := setup().selectAccount(newCtx(), req); got != nil {
		t.Fatalf("no keys loaded: got account %s, want nil", got.ID)
	}

	// A provider whose only key is the subscription reference uses it.
	if got := setup(subKey).selectAccount(newCtx(), req); got != account {
		t.Fatalf("sole subscription key: got %v, want the account", got)
	}

	// A mixed pool needs an explicit pin, and pinning the API key wins over the subscription.
	p := setup(subKey, apiKey)
	if got := p.selectAccount(newCtx(), req); got != nil {
		t.Fatalf("mixed pool without pin: got account %s, want nil", got.ID)
	}
	pinned := newCtx()
	pinned.SetValue(schemas.BifrostContextKeyAPIKeyID, subKey.ID)
	if got := p.selectAccount(pinned, req); got != account {
		t.Fatalf("pinned subscription key: got %v, want the account", got)
	}
	pinnedAPI := newCtx()
	pinnedAPI.SetValue(schemas.BifrostContextKeyAPIKeyID, apiKey.ID)
	if got := p.selectAccount(pinnedAPI, req); got != nil {
		t.Fatalf("pinned API key: got account %s, want nil", got.ID)
	}
	pinnedName := newCtx()
	pinnedName.SetValue(schemas.BifrostContextKeyAPIKeyName, subKey.Name)
	if got := p.selectAccount(pinnedName, req); got != account {
		t.Fatalf("pinned by name: got %v, want the account", got)
	}
}

func TestPreRequestRoutesKindToSubscriptionProvider(t *testing.T) {
	p := testPlugin(t)
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(kindKey, KindClaude)
	req := &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{},
	}
	if err := p.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	provider, _, _ := req.GetRequestFields()
	if provider != schemas.Anthropic {
		t.Fatalf("provider = %s, want anthropic", provider)
	}
}
