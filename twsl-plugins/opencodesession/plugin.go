// Package opencodesession supplies a stable session identity for requests to
// OpenCode's Go and Zen gateways. Clients such as VS Code GitHub Copilot Chat
// do not send a conversation identifier, so the plugin derives one from the
// conversation itself and lets Bifrost's built-in OpenCode provider turn it
// into the x-opencode-session header on every inference call.
package opencodesession

import (
	"errors"
	"hash/fnv"
	"io"
	"sort"
	"strconv"
	"strings"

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
	// MaxAnchorLen bounds the first-message text that feeds the hash.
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
	if strings.ContainsAny(cfg.Prefix, "\r\n") {
		return nil, errors.New("opencode-session: prefix must not contain line breaks")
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
	ctx.SetValue(schemas.BifrostContextKeySessionID, session)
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

// deriveSession hashes a trim-stable conversation anchor: the first user
// message, the sorted tool names and the model. Later turns, context trimming
// and history order do not change the anchor, so a conversation keeps one
// identity from its first request to its last.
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
	hash := fnv.New64a()
	_, _ = io.WriteString(hash, anchor)
	return p.config.Prefix + strconv.FormatUint(hash.Sum64(), 16), true
}

func chatAnchor(req *schemas.BifrostChatRequest, model string, maxLen int) string {
	var builder strings.Builder
	for _, message := range req.Input {
		if message.Role != schemas.ChatMessageRoleUser {
			continue
		}
		builder.WriteString(string(message.Role))
		builder.WriteByte(':')
		builder.WriteString(truncate(chatMessageText(message), maxLen))
		break
	}
	var tools []string
	if req.Params != nil {
		for _, tool := range req.Params.Tools {
			switch {
			case tool.Function != nil && tool.Function.Name != "":
				tools = append(tools, tool.Function.Name)
			case tool.Custom != nil && tool.Custom.Name != "":
				tools = append(tools, tool.Custom.Name)
			case tool.Name != "":
				tools = append(tools, tool.Name)
			}
		}
	}
	return finishAnchor(builder.String(), tools, model)
}

func responsesAnchor(req *schemas.BifrostResponsesRequest, model string, maxLen int) string {
	var builder strings.Builder
	for _, message := range req.Input {
		if message.Role == nil || *message.Role != schemas.ResponsesInputMessageRoleUser {
			continue
		}
		builder.WriteString(string(*message.Role))
		builder.WriteByte(':')
		builder.WriteString(truncate(responsesMessageText(message), maxLen))
		break
	}
	var tools []string
	if req.Params != nil {
		for _, tool := range req.Params.Tools {
			if tool.Name != nil && *tool.Name != "" {
				tools = append(tools, *tool.Name)
			}
		}
	}
	return finishAnchor(builder.String(), tools, model)
}

func finishAnchor(first string, tools []string, model string) string {
	sort.Strings(tools)
	var builder strings.Builder
	builder.WriteString(first)
	builder.WriteString("\ntools:")
	builder.WriteString(strings.Join(tools, ","))
	builder.WriteString("\nmodel:")
	builder.WriteString(model)
	return builder.String()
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
