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
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, version())
		return 0
	}
	if len(args) > 0 {
		switch args[0] {
		case "validate":
			return cmdValidate(args[1:], stdout, stderr)
		case "changed":
			return cmdChanged(args[1:], stdout, stderr)
		case "unmanaged":
			return cmdUnmanaged(args[1:], stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "usage: github-yaml version | validate | changed --base REF | unmanaged  (each takes --dir, default .)")
	return 2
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
