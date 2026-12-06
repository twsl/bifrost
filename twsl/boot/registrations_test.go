package boot

import (
	"context"
	"errors"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	twslconfig "github.com/twsl/bifrost/twsl/config"
	circuitbreaker "github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	cliproxyapi "github.com/twsl/bifrost/twsl/plugins/cliproxyapi"
)

type testPlugin struct{ name string }

func (p *testPlugin) GetName() string { return p.name }
func (p *testPlugin) Cleanup() error  { return nil }

func TestAfterPluginsInstallsAndOrders(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{LiveStore: livestoretest.New(t)}}
	e := &Edition{}
	e.register("edition-late", func(context.Context, *lib.Config, *twslconfig.Config) (schemas.BasePlugin, error) {
		return &testPlugin{name: "edition-late"}, nil
	}, schemas.PluginPlacementPostBuiltin, 20)
	e.register("edition-early", func(context.Context, *lib.Config, *twslconfig.Config) (schemas.BasePlugin, error) {
		return &testPlugin{name: "edition-early"}, nil
	}, schemas.PluginPlacementPreBuiltin, 10)

	if err := e.AfterPlugins(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	plugins := s.Config.BasePlugins.Load()
	if plugins == nil || len(*plugins) != 2 {
		t.Fatalf("plugins = %v, want 2", plugins)
	}
	if got := (*plugins)[0].GetName(); got != "edition-early" {
		t.Fatalf("first plugin = %s, want edition-early (pre_builtin sorts first)", got)
	}
	if got := (*plugins)[1].GetName(); got != "edition-late" {
		t.Fatalf("second plugin = %s, want edition-late", got)
	}
}

func TestAfterPluginsWithoutPluginsIsNoop(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{}}
	if err := (&Edition{}).AfterPlugins(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if plugins := s.Config.BasePlugins.Load(); plugins != nil {
		t.Fatalf("plugins = %v, want nil", plugins)
	}
}

func TestNewRegistersEditionPlugins(t *testing.T) {
	e := New(nil)
	if len(e.plugins) != 2 {
		t.Fatalf("plugins = %+v, want the cliproxyapi adapter and the circuit breaker", e.plugins)
	}
	if e.plugins[0].name != cliproxyapi.PluginName {
		t.Fatalf("first plugin = %s, want %s", e.plugins[0].name, cliproxyapi.PluginName)
	}
	if e.plugins[1].name != circuitbreaker.PluginName {
		t.Fatalf("second plugin = %s, want %s", e.plugins[1].name, circuitbreaker.PluginName)
	}
}

func TestAfterPluginsPropagatesFactoryError(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{}}
	e := &Edition{}
	e.register("broken", func(context.Context, *lib.Config, *twslconfig.Config) (schemas.BasePlugin, error) {
		return nil, errors.New("boom")
	}, schemas.PluginPlacementPostBuiltin, 1)
	if err := e.AfterPlugins(context.Background(), s); err == nil {
		t.Fatal("expected the factory error")
	}
}
