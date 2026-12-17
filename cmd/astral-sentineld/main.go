// Command astral-sentineld is the Astral Sentinel daemon.
//
//	astral-sentineld run [--config <file>]   build the plugins and run
//	astral-sentineld check <file>            validate a config file
//	astral-sentineld -version                print the version
//
// Built-in plugins are linked by one tiny file per plugin,
// plugin_<name>.go, that holds only the package clause and the blank import
// of the plugin's package. A plugin ticket adds its own file and never edits
// this one.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// defaultConfigPath is where the systemd unit's package installs the config.
const defaultConfigPath = "/etc/astral-sentinel/astral-sentinel.yaml"

// stopTimeout bounds how long the host may take to drain and close.
const stopTimeout = 10 * time.Second

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, lookup config.LookupFunc, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("astral-sentineld", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: astral-sentineld [-version]")
		_, _ = fmt.Fprintln(stderr, "       astral-sentineld run [--config <file>]")
		_, _ = fmt.Fprintln(stderr, "       astral-sentineld check <file>")
		fs.PrintDefaults()
	}
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "astral-sentineld %s\n", buildVersion())
		return 0
	}

	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return 2
	}
	switch rest[0] {
	case "check":
		if len(rest) != 2 {
			_, _ = fmt.Fprintln(stderr, "astral-sentineld: usage: astral-sentineld check <file>")
			return 2
		}
		return config.Check(rest[1], lookup, stdout, stderr)
	case "run":
		return runDaemon(ctx, rest[1:], lookup, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "astral-sentineld: unknown command %q\n", rest[0])
		return 2
	}
}

// runDaemon is the run command: it builds the host from the config, starts it,
// waits for SIGINT, SIGTERM or the end of ctx, then stops it.
func runDaemon(ctx context.Context, args []string, lookup config.LookupFunc, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("astral-sentineld run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path of the config file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "astral-sentineld: usage: astral-sentineld run [--config <file>]")
		return 2
	}

	cfg, err := loadConfig(*path, lookup)
	if err != nil {
		reportConfigErrors(stderr, *path, err)
		return 1
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	h, err := host.New(cfg, plugin.Env{Lookup: lookup, Logger: log})
	if err != nil {
		reportConfigErrors(stderr, *path, err)
		return 1
	}

	// Register for the signals before anything starts, so none is missed.
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := h.Start(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "astral-sentineld: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "astral-sentineld: running")

	// TODO(AST-45, Daemon run loop): attach the sampling loop and the
	// sd_notify READY and WATCHDOG messages here.

	<-ctx.Done()

	stopCtx, stopCancel := context.WithTimeout(context.Background(), stopTimeout)
	defer stopCancel()
	code := 0
	if err := h.Stop(stopCtx); err != nil {
		_, _ = fmt.Fprintf(stderr, "astral-sentineld: stopping: %v\n", err)
		code = 1
	}
	_, _ = fmt.Fprintln(stdout, "astral-sentineld: stopped")
	return code
}

// loadConfig reads the file, validates it and checks its secrets.
func loadConfig(path string, lookup config.LookupFunc) (*config.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	cfg, err := config.Parse(f)
	if err != nil {
		return nil, err
	}
	if err := config.CheckSecrets(cfg, lookup); err != nil {
		return nil, err
	}
	return cfg, nil
}

// reportConfigErrors prints one line per problem, each with its field path.
func reportConfigErrors(w io.Writer, path string, err error) {
	var list config.Errors
	if !errors.As(err, &list) {
		_, _ = fmt.Fprintf(w, "%v\n", err)
		return
	}
	for _, e := range list {
		_, _ = fmt.Fprintf(w, "%s: %v\n", path, e)
	}
}

// buildVersion returns the module version that the go command stamped into
// the binary from git: a tag, or a pseudo-version for untagged commits.
func buildVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "unknown"
}
