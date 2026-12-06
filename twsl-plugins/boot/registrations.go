// Package boot holds the edition's load-time registrations. It is the Go
// equivalent of ui/app/twsl/lib/registrations/*: everything wires itself once,
// before the server boots, through OSS seams with no-op defaults.
package boot

import (
	"fmt"
	"os"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl-plugins/handlers"
	"github.com/twsl/bifrost/twsl-plugins/plugins/circuitbreaker"
)

func init() {
	// Circuit breaker: a compiled-in LLM plugin, registered as a built-in
	// factory so the OSS plugin loader creates it without importing twsl.
	if err := bifrostServer.RegisterPluginFactory(circuitbreaker.PluginName, circuitbreaker.New, schemas.PluginPlacementBuiltin, 6); err != nil {
		fmt.Fprintf(os.Stderr, "circuit breaker plugin factory not registered: %v\n", err)
	}
}

// RegisterRoutes builds the edition's route registrar. The registrar runs after
// the OSS route table is in place, so an edition cannot shadow a built-in
// route. It captures the server because the handler reaches its config store
// and plugin manager through the server.
func RegisterRoutes(s *bifrostServer.BifrostHTTPServer) bifrostServer.RouteRegistrar {
	return func(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
		h, err := handlers.NewCircuitBreakerHandler(handlers.NewManager(s), s.Config.ConfigStore)
		if err != nil {
			fmt.Fprintf(os.Stderr, "circuit breaker routes not registered: %v\n", err)
			return
		}
		h.RegisterRoutes(r, middlewares...)
	}
}
