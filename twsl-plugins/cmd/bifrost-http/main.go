// Command bifrost-http is the twsl edition composition root. All edition code
// is registered through seams; OSS main and route tables stay untouched.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"os"
	"strings"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl-plugins/boot"
	_ "github.com/twsl/bifrost/twsl-plugins/boot"
)

var (
	Version = "vdev-build"
	logger  = bifrost.NewDefaultLogger(schemas.LogLevelInfo)
	server  *bifrostServer.BifrostHTTPServer
	// The edition does not ship its own UI assets; OSS assets may be mounted
	// by the deployment later through ShellRewriter.
	uiContent embed.FS
)

func init() {
	server = bifrostServer.NewBifrostHTTPServer(Version, uiContent)
	flag.StringVar(&server.Port, "port", bifrostServer.DefaultPort, "Port to run the server on")
	flag.StringVar(&server.Host, "host", bifrostServer.DefaultHost, "Host to bind the server to")
	flag.StringVar(&server.AppDir, "app-dir", bifrostServer.DefaultAppDir, "Application data directory")
	flag.StringVar(&server.BasePath, "base-path", os.Getenv("BIFROST_BASE_PATH"), "URL path prefix")
	flag.StringVar(&server.LogLevel, "log-level", bifrostServer.DefaultLogLevel, "Logger level")
	flag.StringVar(&server.LogOutputStyle, "log-style", bifrostServer.DefaultLogOutputStyle, "Logger output type")
}

func main() {
	flag.Parse()
	fmt.Printf("twsl edition (%s)\n", strings.TrimSpace(Version))

	logger.SetOutputType(schemas.LoggerOutputType(server.LogOutputStyle))
	logger.SetLevel(schemas.LogLevel(server.LogLevel))
	lib.SetLogger(logger)
	bifrostServer.SetLogger(logger)
	handlers.SetLogger(logger)

	ctx := context.WithValue(context.Background(), schemas.BifrostContextKeyIsEnterprise, true)
	if err := server.BootstrapWith(ctx,
		bifrostServer.WithRouteRegistrar(boot.RegisterRoutes),
	); err != nil {
		fmt.Fprintf(os.Stderr, "failed to bootstrap server: %v\n", err)
		os.Exit(1)
	}
	if err := server.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to start server: %v\n", err)
		os.Exit(1)
	}
}
