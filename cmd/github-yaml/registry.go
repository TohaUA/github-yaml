package main

//go:generate go test . -count=1 -run ^TestReference_CLIPagesCurrent$ -docgen

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// command is one CLI command: the usage and `help` list it, and run
// dispatches to it.
type command struct {
	Name     string // "plan", "state push", "help"; ordered as the usage lists them
	Summary  string // one line, no trailing period; the usage and cli.md print it
	Findings string // what exit 1 means for this command; "" = it never exits 1
	Run      func(args []string, stdout, stderr io.Writer) int
}

// commands is every command, in usage order. It is filled in init because
// help's Run prints the usage, which lists commands.
var commands []command

func init() {
	commands = []command{
		{Name: "version", Summary: "print the engine version from Go build info", Run: cmdVersion},
		{Name: "validate", Summary: "schema-check every YAML file, plus the YAML restrictions",
			Findings: "problems in the config files", Run: cmdValidate},
		{Name: "changed", Summary: "print the JSON list of stacks a git diff touches",
			Findings: "it refuses the diff", Run: cmdChanged},
		{Name: "unmanaged", Summary: "list repositories on GitHub without a YAML file",
			Findings: "a repository on GitHub has no file, or its file name differs in case", Run: cmdUnmanaged},
		{Name: "plan", Summary: "validate, preflight, then init and plan one stack",
			Findings: "a --require gate failed", Run: cmdPlan},
		{Name: "apply", Summary: "apply the saved plan file of one stack", Run: cmdApply},
		{Name: "refresh", Summary: "plan a refresh-only run of one stack into its plan file", Run: cmdRefresh},
		{Name: "plan-all", Summary: "plan every repository stack, then the org",
			Findings: "a --require gate failed", Run: cmdPlanAll},
		{Name: "dependabot", Summary: "print the Dependabot file repos/R.yaml and dependabot/R.yaml render, without contacting GitHub",
			Findings: "the repository's Dependabot file is unmanaged", Run: cmdDependabot},
		{Name: "apply-all", Summary: "apply the saved plan files of every stack", Run: cmdApplyAll},
		{Name: "rename", Summary: "move a repository's state and YAML (including dependabot/R.yaml) to a new name", Run: cmdRename},
		{Name: "forget", Summary: "retire a repository that left this owner or this config repo's scope", Run: cmdForget},
		{Name: "untaint", Summary: "clear the taint a create that failed part-way left in state, once GitHub shows the repository", Run: cmdUntaint},
		{Name: "label-rename", Summary: "rename a label on GitHub, then its key in repos/R.yaml", Run: cmdLabelRename},
		{Name: "state push", Summary: "git mode: commit and push what a failed run left in .state/",
			Run: func(args []string, stdout, stderr io.Writer) int {
				return cmdState(append([]string{"push"}, args...), stdout, stderr)
			}},
		{Name: "rekey", Summary: "git mode: rewrite every state file with GITHUB_YAML_STATE_KEY_NEXT",
			Findings: "a state file failed to rekey (failed= is not 0)", Run: cmdRekey},
		{Name: "plans pack", Summary: "seal .plans/ into one file encrypted with the state key",
			Findings: "the plans could not be sealed (no state key, or a file could not be read or written)",
			Run: func(args []string, stdout, stderr io.Writer) int {
				return cmdPlans(append([]string{"pack"}, args...), stdout, stderr)
			}},
		{Name: "plans unpack", Summary: "restore .plans/ from a sealed file, checking the plan digest and config dir",
			Findings: "the file was refused (wrong key, another config dir, another digest, or .plans/ not empty); nothing was written",
			Run: func(args []string, stdout, stderr io.Writer) int {
				return cmdPlans(append([]string{"unpack"}, args...), stdout, stderr)
			}},
		{Name: "new", Summary: "write repos/R.yaml for a repository GitHub does not have yet",
			Findings: "the repository exists on GitHub, its name resolves to another repository, or repos/ has it (in any case)", Run: cmdNew},
		{Name: "adopt-check", Summary: "check the adopt workflow's input and print the names to adopt",
			Findings: "it refuses a name", Run: cmdAdoptCheck},
		{Name: "update-resolve", Summary: "resolve a stable engine release once: its commit and module hashes", Run: cmdUpdateResolve},
		{Name: "update-check", Summary: "check that the staged change is an engine upgrade to one release and nothing else",
			Findings: "the staged change is not exactly that upgrade", Run: cmdUpdateCheck},
		{Name: "watch-workflows", Summary: "check that every ci.watch workflow is active",
			Findings: "a watched workflow is not active", Run: cmdWatchWorkflows},
		{Name: "export", Summary: "write live GitHub settings to YAML",
			Findings: "--check or --check-unsupported finds differences, --check finds no committed org/org.yaml, or a named repository is empty", Run: cmdExport},
		{Name: "upgrade", Summary: "move the config repo to the running engine version",
			Findings: "a hand-edited managed file was left alone", Run: cmdUpgrade},
		// init keeps its synopsis here: TestUsage_V02Forms guards the v0.2 form.
		{Name: "init", Summary: "scaffold a new config repo: init --owner O --kind user|org [--state git|s3]" +
			" [--visibility public|private|all] [--bucket B --endpoint URL --region R --key-prefix P]" +
			" [--module M] [--engine-version vX.Y.Z] [--runner R]", Run: cmdInit},
		{Name: "help", Summary: "print this usage, or a command's flags", Run: cmdHelp},
	}
}

// exitCodes is every exit code the CLI uses, with its meaning.
var exitCodes = []struct {
	Code    int
	Meaning string
}{
	{0, "success"},
	{exitFindings, "findings (docs/reference/exit-codes.md lists them per command)"},
	{exitError, "usage or runtime error"},
	{exitTempFail, "temporary failure (an apply interrupted after writes began, or a held state lock)"},
}

// lookup finds the command whose name words begin args and returns the
// rest of args.
func lookup(args []string) (c command, rest []string, ok bool) {
	for _, c := range commands {
		w := strings.Fields(c.Name)
		if len(args) >= len(w) && slices.Equal(args[:len(w)], w) {
			return c, args[len(w):], true
		}
	}
	return command{}, nil, false
}

// regCapture, when set, is called by parseFlags with the flag set it
// parses; flagsOf sets it.
var (
	regCapture atomic.Pointer[func(*flag.FlagSet)]
	regMu      sync.Mutex
)

// flagsOf returns c's flag set: it runs c with -h (output discarded) and
// captures the flag set parseFlags receives under c's name. It fails when
// c never reaches parseFlags.
func flagsOf(c command) (*flag.FlagSet, error) {
	if c.Run == nil {
		return nil, fmt.Errorf("%s: no Run", c.Name)
	}
	regMu.Lock()
	defer regMu.Unlock()
	var mu sync.Mutex
	var got *flag.FlagSet
	hook := func(fl *flag.FlagSet) {
		mu.Lock()
		defer mu.Unlock()
		if got == nil && fl.Name() == c.Name {
			got = fl
		}
	}
	regCapture.Store(&hook)
	defer regCapture.Store(nil)
	c.Run([]string{"-h"}, io.Discard, io.Discard)
	mu.Lock()
	defer mu.Unlock()
	if got == nil {
		return nil, errors.New(c.Name + ": -h never reached parseFlags")
	}
	return got, nil
}

// usageText is the top-level usage: printed to stdout for -h, --help and
// help (exit 0), and to stderr for no or an unknown command (exit 2).
func usageText() string {
	width := 0
	for _, c := range commands {
		width = max(width, len(c.Name))
	}
	var b strings.Builder
	b.WriteString("usage: github-yaml <command> [flags]\n\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, c.Name, c.Summary)
	}
	var codes []string
	for _, e := range exitCodes {
		codes = append(codes, fmt.Sprintf("%d %s", e.Code, e.Meaning))
	}
	b.WriteString("\nexit: " + strings.Join(codes, "; ") + "\n")
	b.WriteString("github-yaml help <command> (or <command> -h) prints that command's flags.")
	return b.String()
}

// cmdVersion is `version`: the engine version on stdout. It takes no flags;
// -h prints its usage, anything else is the top-level usage error.
func cmdVersion(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		fmt.Fprintln(stdout, version())
		return 0
	case len(args) == 1 && isHelpArg(args[0]):
		fmt.Fprintln(stdout, "usage: github-yaml version")
		return 0
	}
	fmt.Fprintln(stderr, usageText())
	return exitError
}

// cmdHelp is `help [command]`: the usage, or what `<command> -h` prints
// (`help state` is `state push -h`), on stdout with exit 0. An unknown
// command is a usage error.
func cmdHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && isHelpArg(args[0])) {
		fmt.Fprintln(stdout, usageText())
		return 0
	}
	name := args
	if len(args) == 1 && args[0] == "state" {
		name = []string{"state", "push"}
	}
	c, rest, ok := lookup(name)
	if !ok || len(rest) > 0 {
		fmt.Fprintf(stderr, "github-yaml help: unknown command %q\n", strings.Join(args, " "))
		fmt.Fprintln(stderr, usageText())
		return exitError
	}
	return c.Run([]string{"-h"}, stdout, stderr)
}
