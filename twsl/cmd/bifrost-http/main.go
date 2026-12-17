// Command bifrost-http is the twsl edition composition root. It runs the OSS
// server and registers edition behaviour through the server's public seams;
// the OSS main and route table stay untouched.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // Calendar log periods need IANA zones and the Alpine image ships none

	_ "go.uber.org/automaxprocs" // Automatically set GOMAXPROCS based on container cgroup limits

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/profiling"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl/boot"
	"github.com/twsl/bifrost/twsl/pluginlogs"
)

// Version is the edition build version; the build target overrides it with
// -ldflags "-X main.Version=...".
var Version = "v0.1.0-twsl"

var logger = bifrost.NewDefaultLogger(schemas.LogLevelInfo)

var server *bifrostServer.BifrostHTTPServer

func init() {
	defaultHost := os.Getenv("BIFROST_HOST")
	if defaultHost == "" {
		defaultHost = bifrostServer.DefaultHost
	}
	defaultLogLevel := strings.ToLower(os.Getenv("LOG_LEVEL"))
	if defaultLogLevel == "" {
		defaultLogLevel = bifrostServer.DefaultLogLevel
	}
	server = bifrostServer.NewBifrostHTTPServer(Version, uiContent)
	flag.StringVar(&server.Port, "port", bifrostServer.DefaultPort, "Port to run the server on")
	flag.StringVar(&server.Host, "host", defaultHost, "Host to bind the server to (override with BIFROST_HOST)")
	flag.StringVar(&server.AppDir, "app-dir", bifrostServer.DefaultAppDir, "Application data directory (contains config.json and logs)")
	flag.StringVar(&server.BasePath, "base-path", os.Getenv("BIFROST_BASE_PATH"), "URL path prefix behind a reverse proxy, e.g. /bifrost")
	flag.StringVar(&server.LogLevel, "log-level", defaultLogLevel, "Logger level (debug, info, warn, error)")
	flag.StringVar(&server.LogOutputStyle, "log-style", bifrostServer.DefaultLogOutputStyle, "Logger output type (json or pretty)")
}

func main() {
	flag.Parse()
	fmt.Printf("twsl edition %s\n", Version)

	logger.SetOutputType(schemas.LoggerOutputType(server.LogOutputStyle))
	logger.SetLevel(schemas.LogLevel(server.LogLevel))

	// The built-in plugins receive the transport logger from SetLogger. Wrapping
	// it here captures their lines by prefix without changing the transport;
	// edition plugins get a logger wrapped with their own name in boot.
	capture := pluginlogs.New(0)
	pluginlogs.Configure(capture)
	capture.RegisterPrefix("models.dev pricing sync:", "models-dev-pricing")
	observed := pluginlogs.PrefixLogger(logger, capture)
	lib.SetLogger(observed)
	bifrostServer.SetLogger(observed)
	handlers.SetLogger(observed)

	pprofServer := profiling.Start()
	ctx := context.Background()
	edition := boot.New()
	start := time.Now()
	err := server.BootstrapWith(ctx,
		bifrostServer.WithManagers(boot.NewManagers(server, edition)),
		bifrostServer.WithBeforePlugins(edition.BeforePlugins),
		bifrostServer.WithAfterPlugins(edition.AfterPlugins),
		bifrostServer.WithPluginFactories(edition.PluginFactories()),
		bifrostServer.WithIgnoredPlugins(edition.IgnoredPluginNames()...),
		bifrostServer.WithRouteRegistrar(edition.RegisterRoutes),
		// Re-sync the models.dev pricing overrides as soon as an admin action
		// changes the live catalog, instead of waiting for the background
		// interval.
		bifrostServer.WithCatalogChangedHook(edition.TriggerCatalogChanged),
		// SSO-provisioned sessions are local admins only when their user
		// holds the admin role; members and viewers are refused the
		// management API instead of inheriting the password admin's rights.
		bifrostServer.WithSessionAdminGate(boot.SessionAdminGate(func() configstore.ConfigStore {
			if server.Config == nil {
				return nil
			}
			return server.Config.ConfigStore
		})),
	)
	if err != nil {
		logger.Error("failed to bootstrap server: %v", err)
		os.Exit(1)
	}
	logger.Info("Time spent in twsl server bootstrap %d ms", time.Since(start).Milliseconds())
	if err := server.Start(); err != nil {
		logger.Error("failed to start server: %v", err)
		os.Exit(1)
	}
	if pprofServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if shutdownErr := pprofServer.Shutdown(shutdownCtx); shutdownErr != nil {
			logger.Warn("pprof server shutdown error: %v", shutdownErr)
		}
	}
	logger.Info("🏁 server stopped")
}
