package main

import (
	"strings"
	"testing"
)

// helpCommands is every subcommand with flags; each must answer -h and
// --help with its usage on stdout and exit 0.
var helpCommands = [][]string{
	{"dependabot"}, {"validate"}, {"changed"}, {"unmanaged"}, {"plan"}, {"apply"}, {"refresh"},
	{"plan-all"}, {"apply-all"}, {"rename"}, {"label-rename"}, {"forget"}, {"untaint"},
	{"state", "push"}, {"plans", "pack"}, {"plans", "unpack"}, {"rekey"}, {"export"}, {"new"}, {"init"}, {"upgrade"},
	{"adopt-check"}, {"watch-workflows"},
}

func TestHelp_SubcommandsExitZero(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "") // help must return before op is reached
	ran := fakeOpOnPath(t)
	for _, cmd := range helpCommands {
		for _, h := range []string{"-h", "--help", "-help"} {
			args := append(append([]string{}, cmd...), h)
			code, out, errs := do(args...)
			name := strings.Join(cmd, " ")
			if code != 0 || errs != "" {
				t.Errorf("%q: code %d stderr %q", args, code, errs)
			}
			if !strings.HasPrefix(out, "usage: github-yaml "+name+" [flags]\n") || !strings.Contains(out, "-dir") {
				t.Errorf("%q: stdout %q", args, out)
			}
		}
	}
	if ran() {
		t.Fatal("op ran for help")
	}
}

// plan -h lists plan's own flags.
func TestHelp_PlanListsItsFlags(t *testing.T) {
	code, out, _ := do("plan", "-h")
	for _, f := range []string{"-repo", "-org", "-require", "-classify", "-secrets", "-retry-budget"} {
		if code != 0 || !strings.Contains(out, f) {
			t.Errorf("plan -h: code %d, stdout lacks %s:\n%s", code, f, out)
		}
	}
}

// forget -h lists forget's own flags, --tainted-no-id among them.
func TestHelp_ForgetListsItsFlags(t *testing.T) {
	code, out, _ := do("forget", "-h")
	for _, f := range []string{"-repo", "-reason", "-new-location", "-tainted-no-id"} {
		if code != 0 || !strings.Contains(out, f) {
			t.Errorf("forget -h: code %d, stdout lacks %s:\n%s", code, f, out)
		}
	}
}

// untaint -h lists untaint's own flags.
func TestHelp_UntaintListsItsFlags(t *testing.T) {
	code, out, _ := do("untaint", "-h")
	for _, f := range []string{"-repo", "-secrets", "-dir"} {
		if code != 0 || !strings.Contains(out, f) {
			t.Errorf("untaint -h: code %d, stdout lacks %s:\n%s", code, f, out)
		}
	}
	// The top-level usage names it, and among the --secrets commands.
	_, out, _ = do("-h")
	if !strings.Contains(out, "untaint --repo R") || !strings.Contains(out, "rename, forget, untaint, state push, rekey and") {
		t.Errorf("-h does not list untaint:\n%s", out)
	}
}

// state -h (without push) is help too.
func TestHelp_StateWithoutPush(t *testing.T) {
	for _, h := range []string{"-h", "--help"} {
		code, out, errs := do("state", h)
		if code != 0 || errs != "" || !strings.Contains(out, "usage: github-yaml state push") {
			t.Errorf("state %s: code %d stdout %q stderr %q", h, code, out, errs)
		}
	}
}

func TestHelp_TopLevelExitZero(t *testing.T) {
	for _, h := range []string{"-h", "--help", "-help"} {
		code, out, errs := do(h)
		if code != 0 || errs != "" || !strings.HasPrefix(out, "usage: github-yaml ") || !strings.Contains(out, "plan-all") {
			t.Errorf("%s: code %d stdout %q stderr %q", h, code, out, errs)
		}
	}
	// No arguments and an unknown command stay usage errors on stderr.
	for _, args := range [][]string{nil, {"nope"}} {
		if code, out, errs := do(args...); code != 2 || out != "" || !strings.HasPrefix(errs, "usage: github-yaml ") {
			t.Errorf("%q: code %d stdout %q stderr %q", args, code, out, errs)
		}
	}
}

// An unknown flag is still a usage error: exit 2, the error and the usage
// on stderr, nothing on stdout.
func TestHelp_UnknownFlagExits2(t *testing.T) {
	for _, cmd := range helpCommands {
		args := append(append([]string{}, cmd...), "--no-such-flag")
		code, out, errs := do(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "flag provided but not defined: -no-such-flag") ||
			!strings.Contains(errs, "usage: github-yaml "+strings.Join(cmd, " ")) {
			t.Errorf("%q: code %d stdout %q stderr %q", args, code, out, errs)
		}
	}
}

// version takes no flags, but -h and --help after it are still help:
// its usage on stdout, exit 0.
func TestHelp_VersionExitZero(t *testing.T) {
	for _, h := range []string{"-h", "--help", "-help"} {
		code, out, errs := do("version", h)
		if code != 0 || errs != "" || out != "usage: github-yaml version\n" {
			t.Errorf("version %s: code %d stdout %q stderr %q", h, code, out, errs)
		}
	}
}
