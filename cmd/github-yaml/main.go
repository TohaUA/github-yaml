// Command github-yaml manages GitHub repositories and organisations from YAML.
package main

import (
	"fmt"
	"io"
	"os"
	"runtime/debug"
)

const modulePath = "github.com/TohaUA/github-yaml"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && args[0] == "version":
		return cmdVersion(args[1:], stdout, stderr)
	case len(args) == 1 && isHelpArg(args[0]):
		fmt.Fprintln(stdout, usageText())
		return 0
	case len(args) > 0 && args[0] == "help":
		return cmdHelp(args[1:], stdout, stderr)
	}
	if c, rest, ok := lookup(args); ok {
		return c.Run(rest, stdout, stderr)
	}
	// state, state -h and state <other> keep cmdState's own answers.
	if len(args) > 0 && args[0] == "state" {
		return cmdState(args[1:], stdout, stderr)
	}
	// plans, plans -h and plans <other> keep cmdPlans's own answers.
	if len(args) > 0 && args[0] == "plans" {
		return cmdPlans(args[1:], stdout, stderr)
	}
	fmt.Fprintln(stderr, usageText())
	return exitError
}

// isHelpArg reports whether a is a help flag the flag package accepts.
func isHelpArg(a string) bool {
	return a == "-h" || a == "--h" || a == "-help" || a == "--help"
}

// version reports the engine module version from the binary's build info.
func version() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "(unknown)"
	}
	return versionFrom(bi)
}

// versionFrom handles both shapes: the engine built as the main module, or
// built via `go tool` from a config repo where it is a dependency.
func versionFrom(bi *debug.BuildInfo) string {
	if bi.Main.Path == modulePath {
		return bi.Main.Version
	}
	for _, d := range bi.Deps {
		if d.Path == modulePath {
			return d.Version
		}
	}
	return "(unknown)"
}
