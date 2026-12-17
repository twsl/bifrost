package handlers

import (
	"sort"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/twsl/bifrost/twsl/pluginlogs"
	"github.com/valyala/fasthttp"
)

// PluginLogsManager exposes the edition's captured plugin log lines.
type PluginLogsManager interface {
	Snapshot() map[string][]pluginlogs.Entry
	Plugins() []string
}

// PluginLogsHandler serves the in-memory plugin log buffer. Edition plugins
// are marked custom; built-in plugins such as models-dev-pricing are not.
type PluginLogsHandler struct {
	manager PluginLogsManager
	custom  map[string]bool
}

// NewPluginLogsHandler creates the handler. manager is required; custom names
// may be empty when the edition has no compiled-in plugins.
func NewPluginLogsHandler(manager PluginLogsManager, customNames []string) (*PluginLogsHandler, error) {
	if manager == nil {
		return nil, handlers.MissingDependency("plugin-logs", "manager")
	}
	custom := make(map[string]bool, len(customNames))
	for _, name := range customNames {
		custom[name] = true
	}
	return &PluginLogsHandler{manager: manager, custom: custom}, nil
}

// RegisterRoutes installs GET /api/plugin-logs. A path owned by the transport
// is left alone, matching the other edition route registrars.
func (h *PluginLogsHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	if r == nil {
		return
	}
	for method, paths := range r.List() {
		if method != "GET" {
			continue
		}
		for _, path := range paths {
			if path == "/api/plugin-logs" {
				return
			}
		}
	}
	r.GET("/api/plugin-logs", lib.ChainMiddlewares(h.getPluginLogs, middlewares...))
}

type pluginLogsEntryResponse struct {
	Plugin    string `json:"plugin"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Timestamp string `json:"timestamp"`
}

type pluginLogsPluginResponse struct {
	Name     string                    `json:"name"`
	IsCustom bool                      `json:"isCustom"`
	Logs     []pluginLogsEntryResponse `json:"logs"`
}

type pluginLogsResponse struct {
	Plugins []pluginLogsPluginResponse `json:"plugins"`
}

func (h *PluginLogsHandler) getPluginLogs(ctx *fasthttp.RequestCtx) {
	snapshot := h.manager.Snapshot()
	names := h.manager.Plugins()
	for name := range h.custom {
		if _, ok := snapshot[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	plugins := make([]pluginLogsPluginResponse, 0, len(names))
	for _, name := range names {
		entries := snapshot[name]
		logs := make([]pluginLogsEntryResponse, 0, len(entries))
		for _, entry := range entries {
			logs = append(logs, pluginLogsEntryResponse{
				Plugin:    entry.Plugin,
				Level:     entry.Level,
				Message:   entry.Message,
				Timestamp: entry.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
			})
		}
		plugins = append(plugins, pluginLogsPluginResponse{
			Name:     name,
			IsCustom: h.custom[name],
			Logs:     logs,
		})
	}
	handlers.SendJSON(ctx, pluginLogsResponse{Plugins: plugins})
}
