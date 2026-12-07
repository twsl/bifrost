package opencodesession

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
)

func strPtr(value string) *string { return &value }

func testContext() *schemas.BifrostContext {
	return schemas.NewBifrostContext(context.Background(), time.Time{})
}

func chatRequest(provider schemas.ModelProvider, model string, messages []schemas.ChatMessage, tools ...schemas.ChatTool) *schemas.BifrostRequest {
	params := &schemas.ChatParameters{}
	if len(tools) > 0 {
		params.Tools = tools
	}
	return &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{
			Provider: provider,
			Model:    model,
			Input:    messages,
			Params:   params,
		},
	}
}

func userMessage(text string) schemas.ChatMessage {
	return schemas.ChatMessage{
		Role:    schemas.ChatMessageRoleUser,
		Content: &schemas.ChatMessageContent{ContentStr: strPtr(text)},
	}
}

func functionTool(name string) schemas.ChatTool {
	return schemas.ChatTool{Type: schemas.ChatToolTypeFunction, Function: &schemas.ChatToolFunction{Name: name}}
}

func sessionOf(t *testing.T, ctx *schemas.BifrostContext) string {
	t.Helper()
	session, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string)
	if !ok {
		t.Fatal("session ID was not set on the context")
	}
	return session
}

func TestInitDefaults(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	if plugin.config.Prefix != defaultPrefix {
		t.Fatalf("prefix = %q, want %q", plugin.config.Prefix, defaultPrefix)
	}
	if plugin.config.MaxAnchorLen != defaultMaxAnchorLen {
		t.Fatalf("anchor limit = %d, want %d", plugin.config.MaxAnchorLen, defaultMaxAnchorLen)
	}
	if plugin.GetName() != PluginName {
		t.Fatalf("plugin name = %q, want %q", plugin.GetName(), PluginName)
	}

	custom, err := Init(&Config{Prefix: "custom-", MaxAnchorLen: 32})
	if err != nil {
		t.Fatal(err)
	}
	if custom.config.Prefix != "custom-" || custom.config.MaxAnchorLen != 32 {
		t.Fatalf("config was not honored: %+v", custom.config)
	}
	if _, err := Init(&Config{Prefix: "bad\nprefix"}); err == nil {
		t.Fatal("expected an error for a prefix with a line break")
	}
}

func TestPreRequestHookSetsSessionForOpencodeProviders(t *testing.T) {
	for _, provider := range []schemas.ModelProvider{schemas.OpencodeGo, schemas.OpencodeZen} {
		t.Run(string(provider), func(t *testing.T) {
			plugin, err := Init(nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx := testContext()
			req := chatRequest(provider, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")})
			if err := plugin.PreRequestHook(ctx, req); err != nil {
				t.Fatal(err)
			}
			session := sessionOf(t, ctx)
			if !strings.HasPrefix(session, defaultPrefix) {
				t.Fatalf("session = %q, want prefix %q", session, defaultPrefix)
			}
			if got := plugin.deriveSessionMust(t, req, "glm-5.3"); got != session {
				t.Fatalf("session = %q, want %q", session, got)
			}
		})
	}
}

func (p *Plugin) deriveSessionMust(t *testing.T, req *schemas.BifrostRequest, model string) string {
	t.Helper()
	session, ok := p.deriveSession(req, model)
	if !ok {
		t.Fatal("deriveSession failed")
	}
	return session
}

func TestPreRequestHookHonorsExistingSession(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	ctx.SetValue(schemas.BifrostContextKeySessionID, "caller-session")
	req := chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := sessionOf(t, ctx); got != "caller-session" {
		t.Fatalf("session = %q, want caller-session", got)
	}
}

func TestPreRequestHookHonorsClientOpencodeSessionHeader(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, headerName := range []string{sessionHeader, "X-OpenCode-Session"} {
		t.Run(headerName, func(t *testing.T) {
			ctx := testContext()
			ctx.SetValue(schemas.BifrostContextKeyRequestHeaders, map[string]string{headerName: "client-session"})
			req := chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")})
			if err := plugin.PreRequestHook(ctx, req); err != nil {
				t.Fatal(err)
			}
			if _, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string); ok {
				t.Fatal("plugin derived a session even though the client sent one")
			}
		})
	}
}

func TestPreRequestHookIgnoresOtherProviders(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	req := chatRequest(schemas.OpenAI, "gpt-5", []schemas.ChatMessage{userMessage("first turn")})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string); ok {
		t.Fatal("session was set for a non-OpenCode provider")
	}
}

func TestPreRequestHookCoversOpencodeFallback(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	req := chatRequest(schemas.OpenAI, "gpt-5", []schemas.ChatMessage{userMessage("first turn")})
	req.ChatRequest.Fallbacks = []schemas.Fallback{{Provider: schemas.OpencodeGo}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := sessionOf(t, ctx); !strings.HasPrefix(got, defaultPrefix) {
		t.Fatalf("session = %q, want a derived OpenCode session", got)
	}
}

func TestPreRequestHookHandlesResponsesRequest(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	role := schemas.ResponsesInputMessageRoleUser
	req := &schemas.BifrostRequest{
		RequestType: schemas.ResponsesRequest,
		ResponsesRequest: &schemas.BifrostResponsesRequest{
			Provider: schemas.OpencodeZen,
			Model:    "glm-5.3",
			Input: []schemas.ResponsesMessage{{
				Role:    &role,
				Content: &schemas.ResponsesMessageContent{ContentStr: strPtr("first turn")},
			}},
			Params: &schemas.ResponsesParameters{Tools: []schemas.ResponsesTool{{Name: strPtr("read_file")}}},
		},
	}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	want, ok := plugin.deriveSession(req, "glm-5.3")
	if !ok {
		t.Fatal("deriveSession failed")
	}
	if got := sessionOf(t, ctx); got != want {
		t.Fatalf("session = %q, want %q", got, want)
	}
}

func TestDerivedSessionIsStablePerConversation(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	derive := func(messages []schemas.ChatMessage, model string, tools ...schemas.ChatTool) string {
		session, ok := plugin.deriveSession(chatRequest(schemas.OpencodeGo, model, messages, tools...), model)
		if !ok {
			t.Fatal("deriveSession failed")
		}
		return session
	}

	first := []schemas.ChatMessage{
		userMessage("first turn"),
		{Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: strPtr("answer")}},
	}
	second := []schemas.ChatMessage{
		userMessage("first turn"),
		{Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: strPtr("answer")}},
		userMessage("follow-up that may be trimmed later"),
	}
	base := derive(first, "glm-5.3", functionTool("b"), functionTool("a"))
	if got := derive(second, "glm-5.3", functionTool("a"), functionTool("b")); got != base {
		t.Fatalf("session changed across turns: %q vs %q", base, got)
	}
	if got := derive([]schemas.ChatMessage{userMessage("different conversation")}, "glm-5.3"); got == base {
		t.Fatal("different conversations produced the same session")
	}
	if got := derive(first, "other-model"); got == base {
		t.Fatal("different models produced the same session")
	}
	if got := derive(first, "glm-5.3", functionTool("new_tool")); got == base {
		t.Fatal("different tool sets produced the same session")
	}
}

func TestPreRequestHookSkipsRequestsWithoutConversation(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	req := &schemas.BifrostRequest{
		RequestType:       schemas.ListModelsRequest,
		ListModelsRequest: &schemas.BifrostListModelsRequest{Provider: schemas.OpencodeGo},
	}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string); ok {
		t.Fatal("session was set for a request without a conversation")
	}
}

func TestDisableDerivation(t *testing.T) {
	plugin, err := Init(&Config{DisableDerivation: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	req := chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string); ok {
		t.Fatal("derivation was disabled but a session was set")
	}
}

func TestNilInputsAreSafe(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.PreRequestHook(nil, chatRequest(schemas.OpencodeGo, "m", nil)); err != nil {
		t.Fatal(err)
	}
	if err := plugin.PreRequestHook(testContext(), nil); err != nil {
		t.Fatal(err)
	}
	if err := plugin.Cleanup(); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkPreRequestHook(b *testing.B) {
	plugin, err := Init(nil)
	if err != nil {
		b.Fatal(err)
	}
	req := chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{
		userMessage("first turn"),
		{Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: strPtr("answer")}},
		userMessage("follow-up"),
	}, functionTool("read_file"), functionTool("write_file"))
	ctx := testContext()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ctx.ClearValue(schemas.BifrostContextKeySessionID)
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPreRequestHookNonOpencode(b *testing.B) {
	plugin, err := Init(nil)
	if err != nil {
		b.Fatal(err)
	}
	ctx := testContext()
	req := chatRequest(schemas.OpenAI, "gpt-5", []schemas.ChatMessage{userMessage("first turn")})
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
