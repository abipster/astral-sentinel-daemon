// Command astral-sentineld is the Astral Sentinel daemon.
//
// This is a placeholder: it only reports its version until the real
// implementation lands.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("astral-sentineld", flag.ContinueOnError)
	fs.SetOutput(stderr)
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
