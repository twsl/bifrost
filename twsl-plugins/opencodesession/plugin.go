// Package opencodesession supplies a stable session identity for requests to
// OpenCode's Go and Zen gateways. Clients such as VS Code GitHub Copilot Chat
// do not send a conversation identifier, so the plugin derives one from the
// conversation itself and lets Bifrost's built-in OpenCode provider turn it
// into the x-opencode-session header on every inference call.
//
// The derived value is stored under schemas.BifrostContextKeyOpencodeDerivedSession,
// never under schemas.BifrostContextKeySessionID: a request session ID activates
// core session affinity (pinning provider and key), and a merely derived
// identity must not do that. The OpenCode provider reads the derived key only
// after the client-sent x-opencode-session header and any explicit request
// session ID, so caller-supplied identities always win.
//
// The derivation anchor is the first system prompt, the first user message,
// the tool definitions (name, description and parameters, sorted by name) and
// the model. Two requests that are identical in all of those still derive the
// same session, by design: without a conversation identifier there is nothing
// to tell them apart, so they are treated as one conversation.
package opencodesession

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"unicode"

	"github.com/maximhq/bifrost/core/schemas"
)

const (
	// PluginName is the name used in config.json and plugin status reporting.
	PluginName = "opencode-session"

	sessionHeader       = "x-opencode-session"
	defaultPrefix       = "ses_"
	defaultMaxAnchorLen = 2048
	maxAllowedAnchorLen = 16384
)

// Config holds the plugin's operator settings.
type Config struct {
	// Prefix is prepended to the derived identifier.
	Prefix string `json:"prefix,omitempty"`
	// DisableDerivation stops the plugin from deriving an identity when the
	// caller sent none. Use this when every client supplies its own session.
	DisableDerivation bool `json:"disable_derivation,omitempty"`
	// MaxAnchorLen bounds each anchor text (system prompt, first user
	// message, tool parameters) that feeds the hash.
	MaxAnchorLen int `json:"max_anchor_len,omitempty"`
}

// Plugin derives a per-conversation identity for OpenCode gateway traffic.
type Plugin struct {
	config Config
}

var _ schemas.LLMPlugin = (*Plugin)(nil)

// Init validates the settings and returns the plugin. A nil config uses the
// defaults, so an absent config.json entry leaves the plugin enabled.
func Init(config *Config) (*Plugin, error) {
	cfg := Config{}
	if config != nil {
		cfg = *config
	}
	if cfg.Prefix == "" {
		cfg.Prefix = defaultPrefix
	}
	if strings.ContainsFunc(cfg.Prefix, unicode.IsControl) {
		return nil, errors.New("opencode-session: prefix must not contain control characters")
	}
	if cfg.MaxAnchorLen <= 0 {
		cfg.MaxAnchorLen = defaultMaxAnchorLen
	}
	if cfg.MaxAnchorLen > maxAllowedAnchorLen {
		cfg.MaxAnchorLen = maxAllowedAnchorLen
	}
	return &Plugin{config: cfg}, nil
}

// GetName returns the plugin name.
func (p *Plugin) GetName() string { return PluginName }

// Cleanup releases no resources.
func (p *Plugin) Cleanup() error { return nil }

// PreRequestHook sets the request's session identity when the request is
// routed to an OpenCode gateway. An identity already resolved at ingress, or
// a session header sent by the client, always wins.
func (p *Plugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	if ctx == nil || req == nil || p.config.DisableDerivation {
		return nil
	}
	provider, model, fallbacks := req.GetRequestFields()
	if !isOpencodeProvider(provider) && !hasOpencodeFallback(fallbacks) {
		return nil
	}
	if session, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string); ok && session != "" {
		return nil
	}
	if headers, ok := ctx.Value(schemas.BifrostContextKeyRequestHeaders).(map[string]string); ok {
		for name, value := range headers {
			if strings.EqualFold(name, sessionHeader) && strings.TrimSpace(value) != "" {
				return nil
			}
		}
	}
	session, ok := p.deriveSession(req, model)
	if !ok {
		return nil
	}
	// Deliberately not BifrostContextKeySessionID: that key activates core
	// session affinity, and a derived identity must never pin provider or key.
	ctx.SetValue(schemas.BifrostContextKeyOpencodeDerivedSession, session)
	return nil
}

// PreLLMHook passes the request through; session resolution belongs to the
// single pre-request phase so retries and fallbacks keep the same identity.
func (p *Plugin) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

// PostLLMHook passes the response and error through unchanged.
func (p *Plugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

func isOpencodeProvider(provider schemas.ModelProvider) bool {
	return provider == schemas.OpencodeGo || provider == schemas.OpencodeZen
}

func hasOpencodeFallback(fallbacks []schemas.Fallback) bool {
	for _, fallback := range fallbacks {
		if isOpencodeProvider(fallback.Provider) {
			return true
		}
	}
	return false
}

// deriveSession hashes a trim-stable conversation anchor: the first system
// prompt, the first user message, the sorted tool definitions and the model.
// Later turns, context trimming and history order do not change the anchor, so
// a conversation keeps one identity from its first request to its last. A
// request with no system or user text still derives from its tools and model.
//
// The hash is the first 128 bits of the anchor's SHA-256, hex-encoded: ample
// collision resistance for a session label, and with the prefix the result
// stays far below schemas.MaxSessionIDLength. Requests identical in system
// prompt, first user message, tools and model collide by design — no
// conversation identifier exists to tell them apart.
func (p *Plugin) deriveSession(req *schemas.BifrostRequest, model string) (string, bool) {
	var anchor string
	switch {
	case req.ChatRequest != nil:
		anchor = chatAnchor(req.ChatRequest, model, p.config.MaxAnchorLen)
	case req.ResponsesRequest != nil:
		anchor = responsesAnchor(req.ResponsesRequest, model, p.config.MaxAnchorLen)
	default:
		return "", false
	}
	sum := sha256.Sum256([]byte(anchor))
	return p.config.Prefix + hex.EncodeToString(sum[:16]), true
}

func chatAnchor(req *schemas.BifrostChatRequest, model string, maxLen int) string {
	system := ""
	for _, message := range req.Input {
		if message.Role == schemas.ChatMessageRoleSystem || message.Role == schemas.ChatMessageRoleDeveloper {
			system = string(message.Role) + ":" + truncate(chatMessageText(message), maxLen)
			break
		}
	}
	firstUser := ""
	for _, message := range req.Input {
		if message.Role != schemas.ChatMessageRoleUser {
			continue
		}
		firstUser = string(message.Role) + ":" + truncate(chatMessageText(message), maxLen)
		break
	}
	var tools []string
	if req.Params != nil {
		for _, tool := range req.Params.Tools {
			if entry, ok := chatToolEntry(tool, maxLen); ok {
				tools = append(tools, entry)
			}
		}
	}
	return finishAnchor(system, firstUser, tools, model)
}

// chatToolEntry renders one chat tool definition as name, description and
// parameters JSON, so a change to a description or a parameter schema derives
// a different session even when the tool names stay the same.
func chatToolEntry(tool schemas.ChatTool, maxLen int) (string, bool) {
	switch {
	case tool.Function != nil && tool.Function.Name != "":
		entry := tool.Function.Name + "\x00" + stringValue(tool.Function.Description) + "\x00"
		if tool.Function.Parameters != nil {
			entry += truncate(string(marshalSorted(tool.Function.Parameters)), maxLen)
		}
		return entry, true
	case tool.Custom != nil && tool.Custom.Name != "":
		entry := tool.Custom.Name + "\x00" + stringValue(tool.Custom.Description) + "\x00"
		if tool.Custom.Format != nil {
			entry += truncate(string(marshalSorted(tool.Custom.Format)), maxLen)
		}
		return entry, true
	case tool.Name != "":
		return tool.Name + "\x00\x00" + truncate(string(marshalSorted(tool)), maxLen), true
	default:
		return "", false
	}
}

func responsesAnchor(req *schemas.BifrostResponsesRequest, model string, maxLen int) string {
	system := ""
	for _, message := range req.Input {
		if message.Role == nil {
			continue
		}
		if *message.Role == schemas.ResponsesInputMessageRoleSystem || *message.Role == schemas.ResponsesInputMessageRoleDeveloper {
			system = string(*message.Role) + ":" + truncate(responsesMessageText(message), maxLen)
			break
		}
	}
	if system == "" && req.Params != nil && req.Params.Instructions != nil {
		system = string(schemas.ResponsesInputMessageRoleSystem) + ":" + truncate(*req.Params.Instructions, maxLen)
	}
	firstUser := ""
	for _, message := range req.Input {
		if message.Role == nil || *message.Role != schemas.ResponsesInputMessageRoleUser {
			continue
		}
		firstUser = string(*message.Role) + ":" + truncate(responsesMessageText(message), maxLen)
		break
	}
	var tools []string
	if req.Params != nil {
		for _, tool := range req.Params.Tools {
			if entry, ok := responsesToolEntry(tool, maxLen); ok {
				tools = append(tools, entry)
			}
		}
	}
	return finishAnchor(system, firstUser, tools, model)
}

// responsesToolEntry renders one Responses tool definition as name,
// description and parameters JSON (or custom format JSON), like chatToolEntry.
func responsesToolEntry(tool schemas.ResponsesTool, maxLen int) (string, bool) {
	if tool.Name == nil || *tool.Name == "" {
		return "", false
	}
	entry := *tool.Name + "\x00" + stringValue(tool.Description) + "\x00"
	switch {
	case tool.ResponsesToolFunction != nil && tool.ResponsesToolFunction.Parameters != nil:
		entry += truncate(string(marshalSorted(tool.ResponsesToolFunction.Parameters)), maxLen)
	case tool.ResponsesToolCustom != nil && tool.ResponsesToolCustom.Format != nil:
		entry += truncate(string(marshalSorted(tool.ResponsesToolCustom.Format)), maxLen)
	}
	return entry, true
}

func finishAnchor(system string, firstUser string, tools []string, model string) string {
	sort.Strings(tools)
	var builder strings.Builder
	builder.WriteString("system:")
	builder.WriteString(system)
	builder.WriteString("\nuser:")
	builder.WriteString(firstUser)
	builder.WriteString("\ntools:")
	builder.WriteString(strings.Join(tools, "\n"))
	builder.WriteString("\nmodel:")
	builder.WriteString(model)
	return builder.String()
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// marshalSorted renders a tool definition fragment for hashing. A value that
// fails to marshal contributes nothing rather than failing the derivation; the
// tool name and description still anchor the entry.
func marshalSorted(value any) []byte {
	encoded, err := schemas.MarshalSorted(value)
	if err != nil {
		return nil
	}
	return encoded
}

func chatMessageText(message schemas.ChatMessage) string {
	if message.Content == nil {
		return ""
	}
	if message.Content.ContentStr != nil {
		return *message.Content.ContentStr
	}
	var builder strings.Builder
	for _, block := range message.Content.ContentBlocks {
		if block.Text != nil {
			if builder.Len() > 0 {
				builder.WriteByte('\n')
			}
			builder.WriteString(*block.Text)
		}
	}
	return builder.String()
}

func responsesMessageText(message schemas.ResponsesMessage) string {
	if message.Content == nil {
		return ""
	}
	if message.Content.ContentStr != nil {
		return *message.Content.ContentStr
	}
	var builder strings.Builder
	for _, block := range message.Content.ContentBlocks {
		if block.Text != nil {
			if builder.Len() > 0 {
				builder.WriteByte('\n')
			}
			builder.WriteString(*block.Text)
		}
	}
	return builder.String()
}

func truncate(value string, maxLen int) string {
	if len(value) <= maxLen {
		return value
	}
	return value[:maxLen]
}
