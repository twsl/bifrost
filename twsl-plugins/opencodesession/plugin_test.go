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

// sessionOf returns the plugin-derived session. The derived value must live
// under BifrostContextKeyOpencodeDerivedSession, never under
// BifrostContextKeySessionID, so it cannot activate session affinity.
func sessionOf(t *testing.T, ctx *schemas.BifrostContext) string {
	t.Helper()
	session, ok := ctx.Value(schemas.BifrostContextKeyOpencodeDerivedSession).(string)
	if !ok || session == "" {
		t.Fatal("derived session was not set on the context")
	}
	assertNoRequestSessionID(t, ctx)
	return session
}

// assertNoDerivedSession asserts the plugin derived nothing on this context.
func assertNoDerivedSession(t *testing.T, ctx *schemas.BifrostContext) {
	t.Helper()
	if _, ok := ctx.Value(schemas.BifrostContextKeyOpencodeDerivedSession).(string); ok {
		t.Fatal("plugin derived a session on the context")
	}
	assertNoRequestSessionID(t, ctx)
}

// assertNoRequestSessionID asserts no request session ID is present, so core
// session affinity stays inactive for this request.
func assertNoRequestSessionID(t *testing.T, ctx *schemas.BifrostContext) {
	t.Helper()
	if session, _ := ctx.Value(schemas.BifrostContextKeySessionID).(string); session != "" {
		t.Fatalf("request session ID = %q, want empty so session affinity stays inactive", session)
	}
	if schemas.IsSessionAffinityActive(ctx) {
		t.Fatal("session affinity is active for a request with only a derived session")
	}
}

func systemMessage(text string) schemas.ChatMessage {
	return schemas.ChatMessage{
		Role:    schemas.ChatMessageRoleSystem,
		Content: &schemas.ChatMessageContent{ContentStr: strPtr(text)},
	}
}

func functionToolWithParams(name string, description string, required []string) schemas.ChatTool {
	desc := description
	return schemas.ChatTool{
		Type: schemas.ChatToolTypeFunction,
		Function: &schemas.ChatToolFunction{
			Name:        name,
			Description: &desc,
			Parameters:  &schemas.ToolFunctionParameters{Type: "object", Required: required},
		},
	}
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

func TestInitRejectsControlCharactersInPrefix(t *testing.T) {
	for _, prefix := range []string{"bad\tprefix", "bad\x01prefix", "bad\x7fprefix", "bad\rprefix", "bad\u0085prefix"} {
		if _, err := Init(&Config{Prefix: prefix}); err == nil {
			t.Fatalf("expected an error for prefix %q with a control character", prefix)
		}
	}
	if _, err := Init(&Config{Prefix: "ses_☃-"}); err != nil {
		t.Fatalf("printable unicode prefix rejected: %v", err)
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
	if _, ok := ctx.Value(schemas.BifrostContextKeyOpencodeDerivedSession).(string); ok {
		t.Fatal("plugin derived a session even though the caller set one")
	}
	if got, _ := ctx.Value(schemas.BifrostContextKeySessionID).(string); got != "caller-session" {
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
			assertNoDerivedSession(t, ctx)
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
	assertNoDerivedSession(t, ctx)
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

// Requests identical in system prompt, first user message, tool definitions
// and model derive the same session by design: no conversation identifier
// exists to tell them apart.
func TestDerivedSessionCollidesForIdenticalAnchors(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	messages := []schemas.ChatMessage{systemMessage("be terse"), userMessage("first turn")}
	first, ok := plugin.deriveSession(chatRequest(schemas.OpencodeGo, "glm-5.3", messages, functionTool("read_file")), "glm-5.3")
	if !ok {
		t.Fatal("deriveSession failed")
	}
	second, ok := plugin.deriveSession(chatRequest(schemas.OpencodeGo, "glm-5.3", messages, functionTool("read_file")), "glm-5.3")
	if !ok {
		t.Fatal("deriveSession failed")
	}
	if first != second {
		t.Fatalf("identical anchors derived %q and %q, want the same session", first, second)
	}
}

func TestDerivedSessionDiffersBySystemPrompt(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	derive := func(messages []schemas.ChatMessage, tools ...schemas.ChatTool) string {
		session, ok := plugin.deriveSession(chatRequest(schemas.OpencodeGo, "glm-5.3", messages, tools...), "glm-5.3")
		if !ok {
			t.Fatal("deriveSession failed")
		}
		return session
	}
	base := derive([]schemas.ChatMessage{systemMessage("be terse"), userMessage("first turn")}, functionTool("read_file"))
	if got := derive([]schemas.ChatMessage{systemMessage("be verbose"), userMessage("first turn")}, functionTool("read_file")); got == base {
		t.Fatal("different system prompts produced the same session")
	}
	// A system-only request (no user message) still derives, from the system
	// prompt, tools and model.
	systemOnly := derive([]schemas.ChatMessage{systemMessage("be terse")}, functionTool("read_file"))
	if got := derive([]schemas.ChatMessage{systemMessage("be verbose")}, functionTool("read_file")); got == systemOnly {
		t.Fatal("different system-only prompts produced the same session")
	}
	if systemOnly == base {
		t.Fatal("system-only and system+user requests produced the same session")
	}
}

func TestDerivedSessionDiffersByToolDefinition(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	derive := func(tools ...schemas.ChatTool) string {
		session, ok := plugin.deriveSession(chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")}, tools...), "glm-5.3")
		if !ok {
			t.Fatal("deriveSession failed")
		}
		return session
	}
	base := derive(functionToolWithParams("read_file", "read a file", []string{"path"}))
	if got := derive(functionToolWithParams("read_file", "read a file", []string{"other"})); got == base {
		t.Fatal("different tool parameters produced the same session")
	}
	if got := derive(functionToolWithParams("read_file", "read a remote file", []string{"path"})); got == base {
		t.Fatal("different tool descriptions produced the same session")
	}
}

func TestDerivedSessionDiffersByResponsesSystemAndTools(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	build := func(system string, instructions string, required string) *schemas.BifrostRequest {
		role := schemas.ResponsesInputMessageRoleSystem
		userRole := schemas.ResponsesInputMessageRoleUser
		params := &schemas.ResponsesParameters{
			Tools: []schemas.ResponsesTool{{
				Name:        strPtr("read_file"),
				Description: strPtr("read a file"),
				ResponsesToolFunction: &schemas.ResponsesToolFunction{
					Parameters: &schemas.ToolFunctionParameters{Type: "object", Required: []string{required}},
				},
			}},
		}
		if instructions != "" {
			params.Instructions = strPtr(instructions)
		}
		input := []schemas.ResponsesMessage{{
			Role:    &userRole,
			Content: &schemas.ResponsesMessageContent{ContentStr: strPtr("first turn")},
		}}
		if system != "" {
			input = append([]schemas.ResponsesMessage{{
				Role:    &role,
				Content: &schemas.ResponsesMessageContent{ContentStr: strPtr(system)},
			}}, input...)
		}
		return &schemas.BifrostRequest{
			RequestType:      schemas.ResponsesRequest,
			ResponsesRequest: &schemas.BifrostResponsesRequest{Provider: schemas.OpencodeZen, Model: "glm-5.3", Input: input, Params: params},
		}
	}
	derive := func(req *schemas.BifrostRequest) string {
		session, ok := plugin.deriveSession(req, "glm-5.3")
		if !ok {
			t.Fatal("deriveSession failed")
		}
		return session
	}
	base := derive(build("be terse", "", "path"))
	if got := derive(build("be verbose", "", "path")); got == base {
		t.Fatal("different Responses system messages produced the same session")
	}
	if got := derive(build("", "be verbose", "path")); got == base {
		t.Fatal("different Responses instructions produced the same session")
	}
	if got := derive(build("be terse", "", "other")); got == base {
		t.Fatal("different Responses tool parameters produced the same session")
	}
}

// A derived session must not activate core session affinity: the request
// session ID stays empty and IsSessionAffinityActive reports false, so the
// conversation is not silently pinned to a provider and key.
func TestDerivedSessionDoesNotActivateSessionAffinity(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	req := chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if derived, _ := ctx.Value(schemas.BifrostContextKeyOpencodeDerivedSession).(string); derived == "" {
		t.Fatal("derived session was not set")
	}
	assertNoRequestSessionID(t, ctx)
}

// The derived key is plugin-settable, so it still lands when restricted
// writes (reserved keys) are blocked on the context.
func TestDerivedSessionSetsUnderBlockedRestrictedWrites(t *testing.T) {
	plugin, err := Init(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext()
	ctx.BlockRestrictedWrites()
	req := chatRequest(schemas.OpencodeGo, "glm-5.3", []schemas.ChatMessage{userMessage("first turn")})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if derived, _ := ctx.Value(schemas.BifrostContextKeyOpencodeDerivedSession).(string); derived == "" {
		t.Fatal("derived session was dropped under blocked restricted writes")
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
	assertNoDerivedSession(t, ctx)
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
	assertNoDerivedSession(t, ctx)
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
		ctx.ClearValue(schemas.BifrostContextKeyOpencodeDerivedSession)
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
