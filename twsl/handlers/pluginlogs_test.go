package handlers

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fasthttp/router"
	"github.com/twsl/bifrost/twsl/pluginlogs"
	"github.com/valyala/fasthttp"
)

type fakePluginLogsManager struct {
	snapshot map[string][]pluginlogs.Entry
	names    []string
}

func (f *fakePluginLogsManager) Snapshot() map[string][]pluginlogs.Entry { return f.snapshot }
func (f *fakePluginLogsManager) Plugins() []string                       { return f.names }

func TestNewPluginLogsHandlerRequiresManager(t *testing.T) {
	if _, err := NewPluginLogsHandler(nil, nil); err == nil {
		t.Fatal("expected an error for a missing manager")
	}
}

func TestPluginLogsRouteReturnsCustomAndBuiltinPlugins(t *testing.T) {
	manager := &fakePluginLogsManager{
		snapshot: map[string][]pluginlogs.Entry{
			"models-dev-pricing": {{
				Plugin: "models-dev-pricing", Level: "info",
				Message: "models.dev pricing sync: 1 created", Timestamp: time.Unix(0, 0).UTC(),
			}},
			"circuit-breaker": {{
				Plugin: "circuit-breaker", Level: "warn",
				Message: "circuit open", Timestamp: time.Unix(1, 0).UTC(),
			}},
		},
		names: []string{"circuit-breaker", "models-dev-pricing"},
	}
	h, err := NewPluginLogsHandler(manager, []string{"circuit-breaker", "cliproxy-api"})
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	h.RegisterRoutes(r)

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.SetRequestURI("/api/plugin-logs")
	r.Handler(ctx)

	var response pluginLogsResponse
	if err := json.Unmarshal(ctx.Response.Body(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(response.Plugins) != 3 {
		t.Fatalf("plugins = %d, want 3 (two with logs, one compiled-in without)", len(response.Plugins))
	}
	for _, plugin := range response.Plugins {
		switch plugin.Name {
		case "circuit-breaker":
			if !plugin.IsCustom || len(plugin.Logs) != 1 || plugin.Logs[0].Message != "circuit open" {
				t.Errorf("circuit-breaker = %+v", plugin)
			}
		case "cliproxy-api":
			if !plugin.IsCustom || len(plugin.Logs) != 0 {
				t.Errorf("cliproxy-api = %+v", plugin)
			}
		case "models-dev-pricing":
			if plugin.IsCustom || len(plugin.Logs) != 1 {
				t.Errorf("models-dev-pricing = %+v", plugin)
			}
		default:
			t.Errorf("unexpected plugin %s", plugin.Name)
		}
	}
}

func TestPluginLogsDoesNotShadowExistingRoute(t *testing.T) {
	h, err := NewPluginLogsHandler(&fakePluginLogsManager{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	r.GET("/api/plugin-logs", func(ctx *fasthttp.RequestCtx) { ctx.Response.SetBodyString("owned") })
	h.RegisterRoutes(r)

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.SetRequestURI("/api/plugin-logs")
	r.Handler(ctx)
	if string(ctx.Response.Body()) != "owned" {
		t.Fatalf("body = %q, want the original route", ctx.Response.Body())
	}
}
