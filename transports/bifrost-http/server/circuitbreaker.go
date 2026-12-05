package server

import (
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/plugins/circuitbreaker"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// circuitBreakerPlugin finds the built-in plugin the same way the other
// domains find theirs, so a plugin reload never leaves a stale handle.
func (s *BifrostHTTPServer) circuitBreakerPlugin() (*circuitbreaker.Plugin, error) {
	return lib.FindPluginAs[*circuitbreaker.Plugin](s.Config, circuitbreaker.PluginName)
}

// ReloadPolicies publishes a saved policy document to the circuit breaker
// plugin. The handler has already done the database write and read-back.
func (s *BifrostHTTPServer) ReloadPolicies(config *configstore.CircuitBreakerConfig) error {
	plugin, err := s.circuitBreakerPlugin()
	if err != nil {
		return err
	}
	return plugin.Manager().ReloadPolicies(config)
}

// State returns the plugin's current circuit states for the admin API.
func (s *BifrostHTTPServer) State() map[string]circuitbreaker.CircuitState {
	plugin, err := s.circuitBreakerPlugin()
	if err != nil {
		return map[string]circuitbreaker.CircuitState{}
	}
	return plugin.Manager().State()
}
