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
	if len(args) == 2 && args[0] == "version" && isHelpArg(args[1]) {
		fmt.Fprintln(stdout, "usage: github-yaml version")
		return 0
	}
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) > 0 {
		switch args[0] {
		case "dependabot":
			return cmdDependabot(args[1:], stdout, stderr)
		case "validate":
			return cmdValidate(args[1:], stdout, stderr)
		case "changed":
			return cmdChanged(args[1:], stdout, stderr)
		case "unmanaged":
			return cmdUnmanaged(args[1:], stdout, stderr)
		case "plan":
			return cmdPlan(args[1:], stdout, stderr)
		case "apply":
			return cmdApply(args[1:], stdout, stderr)
		case "refresh":
			return cmdRefresh(args[1:], stdout, stderr)
		case "plan-all":
			return cmdPlanAll(args[1:], stdout, stderr)
		case "apply-all":
			return cmdApplyAll(args[1:], stdout, stderr)
		case "rename":
			return cmdRename(args[1:], stdout, stderr)
		case "label-rename":
			return cmdLabelRename(args[1:], stdout, stderr)
		case "forget":
			return cmdForget(args[1:], stdout, stderr)
		case "untaint":
			return cmdUntaint(args[1:], stdout, stderr)
		case "state":
			return cmdState(args[1:], stdout, stderr)
		case "plans":
			return cmdPlans(args[1:], stdout, stderr)
		case "rekey":
			return cmdRekey(args[1:], stdout, stderr)
		case "export":
			return cmdExport(args[1:], stdout, stderr)
		case "new":
			return cmdNew(args[1:], stdout, stderr)
		case "init":
			return cmdInit(args[1:], stdout, stderr)
		case "upgrade":
			return cmdUpgrade(args[1:], stdout, stderr)
		case "adopt-check":
			return cmdAdoptCheck(args[1:], stdout, stderr)
		case "watch-workflows":
			return cmdWatchWorkflows(args[1:], stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

// isHelpArg reports whether a is a help flag the flag package accepts.
func isHelpArg(a string) bool {
	return a == "-h" || a == "--h" || a == "-help" || a == "--help"
}

// usage is the top-level usage: printed to stdout for -h or --help (exit
// 0), and to stderr for no or an unknown command (exit 2).
const usage = "usage: github-yaml version | validate [--ci-scope private|public|all] [--ci-kind user|org] [--ci-unsafe hold|auto] | changed --base REF | unmanaged |\n" +
	"  plan --repo R|--org [--require adopt-clean|no-changes|creates-repo] [--classify] |\n" +
	"  apply --repo R|--org | refresh --repo R|--org |\n" +
	"  plan-all [--jobs N] [--require adopt-clean|no-changes] [--classify] [--only repos/A,repos/B|org] |\n" +
	"  dependabot --repo R | apply-all |\n" +
	"  rename --from A --to B | forget --repo R --reason transferred|other|moved [--new-location O/R] [--tainted-no-id] |\n" +
	"  untaint --repo R | label-rename --repo R --from A --to B | state push | rekey |\n" +
	"  plans pack --out F | plans unpack --in F --digest D |\n" +
	"  new --repo R | adopt-check --repos \"NAMES|missing\" | watch-workflows |\n" +
	"  export [--repo R | --org [--protected-admins a,b] | --missing | --overwrite |\n" +
	"         --check | --check-unsupported [--update]] | upgrade [--from vX.Y.Z] |\n" +
	"  init --owner O --kind user|org [--state git|s3] [--visibility public|private|all]\n" +
	"       [--bucket B --endpoint URL --region R --key-prefix P] [--module M] [--engine-version vX.Y.Z]\n" +
	"       [--runner R]\n" +
	"  (each takes --dir, default .; plan, apply, refresh, plan-all and apply-all also take\n" +
	"  --retry-budget D (2h, 0 = fail fast), --max-attempts N (6), --lock-timeout D (5m);\n" +
	"  those five and unmanaged take --log full|summary (summary: stack names, counts and\n" +
	"  gate results only; forced in a public-scope config repo when CI=true);\n" +
	"  plan, apply, refresh, plan-all, apply-all, plans pack, plans unpack,\n" +
	"  rename, forget, untaint, state push, rekey and watch-workflows take\n" +
	"  --secrets op|env (default env when CI=true and the env file is absent, else op))\n" +
	"  (github-yaml <command> -h prints that command's flags)"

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
