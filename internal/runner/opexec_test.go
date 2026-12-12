package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
)

// opTestCfg is a config with an existing op.env, run outside op, with the
// re-exec target stubbed by exe and args.
func opTestCfg(t *testing.T, path, exe string, args ...string) {
	t.Helper()
	t.Setenv("PATH", path)
	t.Setenv("GITHUB_YAML_IN_OP", "")
	t.Setenv("GITHUB_YAML_SOUND", "")
	oldExe, oldArgs := reexecExe, reexecArgs
	t.Cleanup(func() { reexecExe, reexecArgs = oldExe, oldArgs })
	reexecExe = func() (string, error) { return exe, nil }
	reexecArgs = func() []string { return args }
}

// op not on PATH: the error names op and the --secrets env way out, and is
// an *OpRunError, so the CLI prints it; the exit code stays 2.
func TestEnsureInOp_OpMissing(t *testing.T) {
	cfg := secretsCfg(t, "user", "", true)
	opTestCfg(t, t.TempDir(), "/bin/sh", "-c", "exit 0")
	re, err := EnsureInOp(cfg, false)
	var oe *OpRunError
	if !re || !errors.As(err, &oe) {
		t.Fatalf("re %v err %T %v, want an *OpRunError", re, err, err)
	}
	msg := err.Error()
	for _, want := range []string{`"op"`, "could not start", "1Password CLI (op)", "--secrets env"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q: %s", want, msg)
		}
	}
	if !strings.HasSuffix(msg, "install the 1Password CLI (op), or pass --secrets env to take credentials from the environment") {
		t.Errorf("error does not end with the hint: %s", msg)
	}
	if got := ExitCode(err); got != 2 {
		t.Errorf("exit code %d, want 2", got)
	}
}

// op starts but exits before it runs github-yaml (not signed in, a bad
// op:// reference): an *OpRunError that exits 2 whatever op's own code, so
// op's exit 1 never reads as the CLI's "findings".
func TestEnsureInOp_OpFailsBeforeChild(t *testing.T) {
	for _, opCode := range []string{"1", "6"} {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "op"), []byte("#!/bin/sh\necho '[ERROR] not signed in' >&2\nexit "+opCode+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := secretsCfg(t, "user", "", true)
		opTestCfg(t, bin+":/usr/bin:/bin", "/bin/sh", "-c", "exit 0")
		re, err := EnsureInOp(cfg, false)
		var oe *OpRunError
		if !re || !errors.As(err, &oe) {
			t.Fatalf("op exit %s: re %v err %T %v, want an *OpRunError", opCode, re, err, err)
		}
		msg := err.Error()
		for _, want := range []string{"before github-yaml started", "exit status " + opCode, "1Password CLI (op)", "--secrets env"} {
			if !strings.Contains(msg, want) {
				t.Errorf("op exit %s: error lacks %q: %s", opCode, want, msg)
			}
		}
		if got := ExitCode(err); got != 2 {
			t.Errorf("op exit %s: exit code %d, want 2", opCode, got)
		}
	}
}

// The child started (it cleared the marker, as this package's init does in
// a real child) and failed on its own: not an *OpRunError, since the child
// has printed its own error; its exit code passes through.
func TestEnsureInOp_ChildFailureIsNotOpError(t *testing.T) {
	cfg := secretsCfg(t, "user", "", true)
	opTestCfg(t, filepath.Join(mustAbs(t, "testdata"), "bin")+":/usr/bin:/bin",
		"/bin/sh", "-c", `rm -f "$`+opMarkerEnv+`"; exit 7`)
	re, err := EnsureInOp(cfg, false)
	var oe *OpRunError
	if !re || errors.As(err, &oe) || ExitCode(err) != 7 {
		t.Fatalf("re %v err %T %v code %d", re, err, err, ExitCode(err))
	}
	// A child that succeeds: no error at all.
	opTestCfg(t, filepath.Join(mustAbs(t, "testdata"), "bin")+":/usr/bin:/bin",
		"/bin/sh", "-c", `rm -f "$`+opMarkerEnv+`"`)
	if re, err := EnsureInOp(cfg, false); !re || err != nil {
		t.Fatalf("re %v err %v", re, err)
	}
}

// clearOpMarker removes the marker named by the environment and unsets the
// variable, so OpenTofu children never see it.
func TestClearOpMarker(t *testing.T) {
	f, err := os.CreateTemp("", opMarkerPattern)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	m := f.Name()
	t.Cleanup(func() { _ = os.Remove(m) })
	t.Setenv(opMarkerEnv, m)
	clearOpMarker()
	if _, err := os.Stat(m); !os.IsNotExist(err) {
		t.Fatalf("marker still there: %v", err)
	}
	if v, ok := os.LookupEnv(opMarkerEnv); ok {
		t.Fatalf("%s still set to %q", opMarkerEnv, v)
	}
}

// clearOpMarker removes only a marker EnsureInOp could have created: a
// regular file named like its os.CreateTemp pattern, directly in
// os.TempDir(). Any other path the variable names stays; the variable is
// unset either way.
func TestClearOpMarker_LeavesOtherPaths(t *testing.T) {
	tmp := os.TempDir()
	other := t.TempDir()
	keep := func(name string) string {
		t.Helper()
		p := filepath.Join(other, name)
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	inTmp := func(t *testing.T, pattern string, mk func(p string) error) string {
		t.Helper()
		f, err := os.CreateTemp(tmp, pattern)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		p := f.Name()
		_ = os.Remove(p)
		if err := mk(p); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(p) })
		return p
	}
	target := keep("target")
	cases := map[string]string{
		"other name in TempDir": inTmp(t, "not-a-marker-*", func(p string) error { return os.WriteFile(p, nil, 0o600) }),
		"marker name elsewhere": keep("github-yaml-op-123"),
		"suffix not digits":     inTmp(t, "github-yaml-op-*x", func(p string) error { return os.WriteFile(p, nil, 0o600) }),
		"directory":             inTmp(t, opMarkerPattern, func(p string) error { return os.Mkdir(p, 0o700) }),
		"symlink":               inTmp(t, opMarkerPattern, func(p string) error { return os.Symlink(target, p) }),
		"relative path":         "github-yaml-op-123",
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			before, statErr := os.Lstat(p)
			t.Setenv(opMarkerEnv, p)
			clearOpMarker()
			if v, ok := os.LookupEnv(opMarkerEnv); ok {
				t.Fatalf("%s still set to %q", opMarkerEnv, v)
			}
			if statErr != nil {
				return // nothing there to keep (the relative path)
			}
			after, err := os.Lstat(p)
			if err != nil {
				t.Fatalf("%s removed: %v", p, err)
			}
			if after.Mode() != before.Mode() {
				t.Fatalf("%s changed mode %v -> %v", p, before.Mode(), after.Mode())
			}
		})
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}
}

// requiredEnv is what CI's step env must carry (the org path of
// ghyaml-plan-apply.yml maps the App and its token steps onto these): pinned
// per kind and state mode. In state mode git, git clones and pushes the
// state branch with GITHUB_TOKEN, so an org needs it as well as its App.
func TestRequiredEnv_ByKindAndState(t *testing.T) {
	for _, tc := range []struct {
		kind, mode string
		want       []string
	}{
		{"user", config.StateGit, []string{"GITHUB_TOKEN", "GITHUB_YAML_STATE_KEY"}},
		{"user", config.StateS3, []string{"GITHUB_TOKEN"}},
		{"org", config.StateS3, []string{"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE"}},
		{"org", config.StateGit, []string{"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE", "GITHUB_TOKEN", "GITHUB_YAML_STATE_KEY"}},
	} {
		got := requiredEnv(config.Config{Kind: tc.kind, State: config.State{Mode: tc.mode}})
		if strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s/%s: requiredEnv = %v, want %v", tc.kind, tc.mode, got, tc.want)
		}
	}
}

// rekey and state push never start the GitHub provider, so an org in state
// git needs only the state branch's token and the state key for them; every
// other command, and every other kind or state mode, needs requiredEnv.
func TestRequiredEnvFor_StateOnlyCommands(t *testing.T) {
	for _, kind := range []string{"user", "org"} {
		for _, mode := range []string{config.StateGit, config.StateS3} {
			cfg := config.Config{Kind: kind, State: config.State{Mode: mode}}
			for _, cmd := range []string{"", "plan", "plan-all", "apply", "apply-all", "rekey", "state push"} {
				want := requiredEnv(cfg)
				if kind == "org" && mode == config.StateGit && (cmd == "rekey" || cmd == "state push") {
					want = []string{"GITHUB_TOKEN", "GITHUB_YAML_STATE_KEY"}
				}
				if got := requiredEnvFor(cfg, cmd); !slices.Equal(got, want) {
					t.Errorf("%s/%s %q: requiredEnvFor = %v, want %v", kind, mode, cmd, got, want)
				}
			}
		}
	}
}

// plans pack and plans unpack only read GITHUB_YAML_STATE_KEY, which the
// command checks itself (exit 1), so they need no credential from inOp in
// any kind or state mode.
func TestRequiredEnvFor_PlansNeedNothing(t *testing.T) {
	for _, kind := range []string{"user", "org"} {
		for _, mode := range []string{config.StateGit, config.StateS3} {
			cfg := config.Config{Kind: kind, State: config.State{Mode: mode}}
			for _, cmd := range []string{"plans pack", "plans unpack"} {
				if got := requiredEnvFor(cfg, cmd); len(got) != 0 {
					t.Errorf("%s/%s %q: requiredEnvFor = %v, want none", kind, mode, cmd, got)
				}
			}
		}
	}
}

// An org rotating its state key in CI has no App variables: rekey and
// state push pass with the token and the state key alone, plan still names
// the three App variables, and never a value.
func TestEnsureInOpFor_OrgRekeyWithoutApp(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_YAML_STATE_KEY", "key-value")
	t.Setenv("GITHUB_APP_ID", "")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "")
	t.Setenv("GITHUB_APP_PEM_FILE", "")
	orgGit := config.Config{Kind: "org", State: config.State{Mode: config.StateGit}}
	for _, cmd := range []string{"rekey", "state push"} {
		if re, err := EnsureInOpFor(orgGit, true, cmd); re || err != nil {
			t.Errorf("%s: reexeced %v err %v, want false, nil", cmd, re, err)
		}
	}
	_, err := EnsureInOpFor(orgGit, true, "plan")
	if err == nil || !strings.Contains(err.Error(), "GITHUB_APP_ID, GITHUB_APP_INSTALLATION_ID, GITHUB_APP_PEM_FILE not set") {
		t.Fatalf("plan: err = %v, want the three App variables", err)
	}
	for _, v := range []string{"tok", "key-value"} {
		if strings.Contains(err.Error(), v) {
			t.Fatalf("plan: err = %v names a value", err)
		}
	}
}

// --secrets env for an org in state git names each missing variable, the
// state branch's GITHUB_TOKEN included, and never a value.
func TestEnsureInOp_EnvOrgGit(t *testing.T) {
	t.Setenv("GITHUB_APP_ID", "app-id-value")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "")
	t.Setenv("GITHUB_APP_PEM_FILE", "pem-value")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GITHUB_YAML_STATE_KEY", "key-value")
	_, err := EnsureInOp(config.Config{Kind: "org", State: config.State{Mode: config.StateGit}}, true)
	if err == nil || !strings.Contains(err.Error(), "GITHUB_APP_INSTALLATION_ID, GITHUB_TOKEN not set") {
		t.Fatalf("err = %v, want the two missing names", err)
	}
	for _, v := range []string{"app-id-value", "pem-value", "key-value"} {
		if strings.Contains(err.Error(), v) {
			t.Fatalf("err = %v names a value", err)
		}
	}
}
