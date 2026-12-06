// Package boot holds the edition's load-time registrations. It is the Go
// equivalent of ui/app/twsl/lib/registrations/*: everything wires itself once,
// before the server boots, through OSS seams with no-op defaults.
package boot

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl-plugins/handlers"
	"github.com/twsl/bifrost/twsl-plugins/plugins/circuitbreaker"
)

func init() {
	// Circuit breaker: a compiled-in LLM plugin, registered as a built-in
	// factory so the OSS plugin loader creates it without importing twsl.
	_ = bifrostServer.RegisterPluginFactory(circuitbreaker.PluginName, circuitbreaker.New, schemas.PluginPlacementBuiltin, 6)
}

// RegisterRoutes adds the edition's admin routes after the OSS route table is
// in place. Passed to BootstrapWith(WithRouteRegistrar(...)).
func RegisterRoutes(ctx context.Context, s *bifrostServer.BifrostHTTPServer, middlewares ...schemas.BifrostHTTPMiddleware) error {
	h, err := handlers.NewCircuitBreakerHandler(handlers.NewManager(s), s.Config.ConfigStore)
	if err != nil {
		return err
	}
	h.RegisterRoutes(s.Router, middlewares...)
	return nil
}
