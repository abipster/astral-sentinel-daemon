// Command astral-sentineld is the Astral Sentinel daemon.
//
// The daemon itself is not implemented yet. It reports its version, and
// "astral-sentineld check <file>" validates a config file without starting
// the daemon.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

func main() {
	os.Exit(run(os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

func run(args []string, lookup config.LookupFunc, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("astral-sentineld", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: astral-sentineld [-version]")
		_, _ = fmt.Fprintln(stderr, "       astral-sentineld check <file>")
		fs.PrintDefaults()
	}
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "astral-sentineld %s\n", buildVersion())
		return 0
	}

	if rest := fs.Args(); len(rest) > 0 {
		switch rest[0] {
		case "check":
			if len(rest) != 2 {
				_, _ = fmt.Fprintln(stderr, "astral-sentineld: usage: astral-sentineld check <file>")
				return 2
			}
			return config.Check(rest[1], lookup, stdout, stderr)
		default:
			_, _ = fmt.Fprintf(stderr, "astral-sentineld: unknown command %q\n", rest[0])
			return 2
		}
	}

	_, _ = fmt.Fprintln(stderr, "astral-sentineld: not implemented yet")
	return 1
}

// buildVersion returns the module version that the go command stamped into
// the binary from git: a tag, or a pseudo-version for untagged commits.
func buildVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "unknown"
}
