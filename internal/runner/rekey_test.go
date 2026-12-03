package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/statestore"
)

// testStateKeyNext is the next key of the rekey tests: a new id and a
// dummy passphrase.
const testStateKeyNext = "k2:dummy-passphrase-for-runner-tests-02"

// encFor is the TF_ENCRYPTION the engine builds for primary and, when
// fallback is not "", that fallback key.
func encFor(t *testing.T, primary, fallback string) string {
	t.Helper()
	p, err := ParseStateKey(primary)
	if err != nil {
		t.Fatal(err)
	}
	var fb *StateKey
	if fallback != "" {
		f, err := ParseStateKey(fallback)
		if err != nil {
			t.Fatal(err)
		}
		fb = &f
	}
	b, err := EncryptionConfig(p, fb)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Without GITHUB_YAML_STATE_KEY_NEXT there is nothing to rotate to: rekey
// refuses before any OpenTofu call or clone.
func TestRekey_RefusesWithoutNext(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/a.tfstate": stateWithRepo})
	_, err := Rekey(cfg)
	if err == nil || !strings.Contains(err.Error(), EnvStateKeyNext+" is required") {
		t.Fatalf("err = %v", err)
	}
	if calls := readCalls(t, e.tfLog); len(calls) != 0 {
		t.Errorf("%d tofu calls, want none", len(calls))
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, ".state")); !os.IsNotExist(err) {
		t.Errorf(".state/ exists: %v", err)
	}
}

// A next key with the current key's id is no rotation (the method and
// key provider names would collide): rekey refuses, and the error holds
// neither passphrase.
func TestRekey_RefusesSameID(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	gitMode(t, e, &cfg)
	const same = "k1:another-dummy-passphrase-for-tests-03"
	t.Setenv(EnvStateKeyNext, same)
	_, err := Rekey(cfg)
	if err == nil || !strings.Contains(err.Error(), "same id") || !strings.Contains(err.Error(), `"k1"`) {
		t.Fatalf("err = %v", err)
	}
	for _, s := range []string{testStateKey, same} {
		_, pass, _ := strings.Cut(s, ":")
		if strings.Contains(err.Error(), pass) {
			t.Errorf("error holds a passphrase: %v", err)
		}
	}
	if calls := readCalls(t, e.tfLog); len(calls) != 0 {
		t.Errorf("%d tofu calls, want none", len(calls))
	}
	// A malformed next key is refused the same way, without its text.
	t.Setenv(EnvStateKeyNext, "k2:short")
	if _, err := Rekey(cfg); err == nil || !strings.Contains(err.Error(), EnvStateKeyNext) || strings.Contains(err.Error(), "short") {
		t.Fatalf("malformed next: err = %v", err)
	}
	// So is a store that is not git.
	cfg.State.Mode = "s3"
	if _, err := Rekey(cfg); err == nil || !strings.Contains(err.Error(), "state.mode git") {
		t.Fatalf("s3 mode: err = %v", err)
	}
}

// Every *.tfstate under the state path is rewritten, the forgotten copies
// included: pulled and pushed back from stdin at serial+1 with the next key
// primary and the current one as fallback, then listed with the next key
// alone. All of it lands in one commit `state: rekey (…)`.
func TestRekey_IncludesForgotten(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "demo")
	r := gitMode(t, e, &cfg)
	t.Setenv(EnvStateKeyNext, testStateKeyNext)
	t.Setenv(statestore.EnvStatePath, "states/cfg")
	files := map[string]string{
		"states/cfg/repos/demo.tfstate":                stateWithRepo,
		"states/cfg/forgotten/gone-2026-11-01.tfstate": stateWithRepo,
		"states/cfg/org.tfstate":                       stateEmptied,
	}
	r.push(t, files)
	res, err := Rekey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res != (RekeyResult{Rekeyed: 3, Failed: 0}) {
		t.Fatalf("result %+v", res)
	}
	for p, before := range files {
		var b, a map[string]any
		if err := json.Unmarshal([]byte(before), &b); err != nil {
			t.Fatal(err)
		}
		after := r.show(t, p)
		if err := json.Unmarshal([]byte(after), &a); err != nil {
			t.Fatalf("%s: %v\n%s", p, err, after)
		}
		if a["serial"].(float64) != b["serial"].(float64)+1 || a["lineage"] != b["lineage"] {
			t.Errorf("%s: serial %v lineage %v, want %v+1 and %v", p, a["serial"], a["lineage"], b["serial"], b["lineage"])
		}
		b["serial"], a["serial"] = 0, 0
		bj, _ := json.Marshal(b)
		aj, _ := json.Marshal(a)
		if !bytes.Equal(bj, aj) {
			t.Errorf("%s: content changed beyond the serial:\n%s\n%s", p, bj, aj)
		}
	}
	rotate, alone := encFor(t, testStateKeyNext, testStateKey), encFor(t, testStateKeyNext, "")
	var pushes, lists int
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() != "state" {
			continue
		}
		switch c.args[2] {
		case "push":
			pushes++
			if c.args[len(c.args)-1] != "-" {
				t.Errorf("push argv %q: want the state from stdin", c.args)
			}
			for _, a := range c.args {
				if a == "-force" {
					t.Errorf("push argv %q holds -force", c.args)
				}
			}
			if c.env["TF_ENCRYPTION"] != rotate {
				t.Errorf("push TF_ENCRYPTION = %s, want next primary + current fallback", c.env["TF_ENCRYPTION"])
			}
		case "list":
			lists++
			if c.env["TF_ENCRYPTION"] != alone {
				t.Errorf("list TF_ENCRYPTION = %s, want the next key alone", c.env["TF_ENCRYPTION"])
			}
		case "pull":
			if c.env["TF_ENCRYPTION"] != rotate {
				t.Errorf("pull TF_ENCRYPTION = %s", c.env["TF_ENCRYPTION"])
			}
		}
		if _, ok := c.env[EnvStateKeyNext]; ok {
			t.Errorf("tofu child got %s", EnvStateKeyNext)
		}
	}
	if pushes != 3 || lists != 3 {
		t.Errorf("pushes %d lists %d, want 3 each", pushes, lists)
	}
	if got := gitQ(t, r.bare, "show", "--name-only", "--format=", r.branch); got != "states/cfg/forgotten/gone-2026-11-01.tfstate\nstates/cfg/org.tfstate\nstates/cfg/repos/demo.tfstate" {
		t.Errorf("head commit files %q", got)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", r.branch); got != "2" {
		t.Errorf("%s commits, want 2 (the seed and one rekey commit)", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: rekey (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
	if n := countSub(t, e, "apply") + countSub(t, e, "plan") + countSub(t, e, "refresh"); n != 0 {
		t.Errorf("%d apply/plan/refresh calls, want none", n)
	}
}

// Nothing rekey prints or returns names a stack or a state file, even when
// a file fails (its tofu output names it): only the counts reach the
// caller. The failed file does not stop the others, and the commit still
// runs.
func TestRekey_OutputHasNoStackNames(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "visible-repo")
	r := gitMode(t, e, &cfg)
	t.Setenv(EnvStateKeyNext, testStateKeyNext)
	r.push(t, map[string]string{
		"repos/secret-repo.tfstate":                stateWithRepo,
		"forgotten/hidden-repo-2026-11-01.tfstate": stateWithRepo,
		"repos/visible-repo.tfstate":               stateEmptied,
	})
	// State calls per file: pull, push, list. Keys sort as
	// forgotten/hidden-repo…, repos/secret-repo, repos/visible-repo; the
	// second file's list fails, naming it.
	script(t, e, "state", 6, "", "Error: cannot read repos/secret-repo.tfstate (secret-repo)", 1)
	res, err := Rekey(cfg)
	if res != (RekeyResult{Rekeyed: 2, Failed: 1}) {
		t.Fatalf("result %+v err %v", res, err)
	}
	out := stdoutText() + stderrText()
	if err != nil {
		out += err.Error()
	}
	for _, name := range []string{"secret-repo", "hidden-repo", "visible-repo", "jdoe/cfg", ".tfstate"} {
		if strings.Contains(out, name) {
			t.Errorf("output names %q:\n%s", name, out)
		}
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: rekey (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
	// A state file that holds no state is a failure, not a silent skip.
	t.Setenv("FAKE_TF_SCRIPT_DIR", "")
	r.push(t, map[string]string{"repos/empty.tfstate": ""})
	res, _ = Rekey(cfg)
	if res.Failed != 1 || res.Rekeyed != 3 {
		t.Errorf("empty state file: result %+v", res)
	}
}

// The real OpenTofu: a state applied with the current key, and its
// forgotten copy, are rekeyed; after the finish (current := next, next
// unset) a plan and a state list read them with the new key alone, and the
// old key alone no longer can.
func TestRekey_RealTofu_FinishThenReadWithNewKeyAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("real tofu: skipped under -short")
	}
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	e := setup(t)
	cfg := userTree(t, "x")
	r := gitMode(t, e, &cfg)
	t.Setenv("PATH", filepath.Dir(tofu)+":/usr/bin:/bin")
	key := func(id string) string {
		raw := make([]byte, 33)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		return id + ":" + base64.StdEncoding.EncodeToString(raw)
	}
	cur, next := key("k1"), key("k2")
	t.Setenv(EnvStateKey, cur)

	root := filepath.Join(e.tmp, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	tf := "terraform {\n  backend \"local\" {}\n}\n\nresource \"terraform_data\" \"x\" {\n  input = \"hello\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	run := func(enc, state string, args ...string) error {
		dd := filepath.Join(e.tmp, "data-"+filepath.Base(state))
		for _, a := range [][]string{{"init", "-input=false", "-reconfigure", "-backend-config=path=" + state}, args} {
			c := exec.Command(tofu, append([]string{"-chdir=" + root}, a...)...)
			c.Env = append(credentialFreeEnv(), "TF_DATA_DIR="+dd, "TF_ENCRYPTION="+enc)
			c.Stdout, c.Stderr = &log, &log
			if err := c.Run(); err != nil {
				return err
			}
		}
		return nil
	}
	seed := filepath.Join(e.tmp, "seed.tfstate")
	if err := run(encFor(t, cur, ""), seed, "apply", "-auto-approve", "-input=false"); err != nil {
		t.Fatalf("apply: %v\n%s", err, log.String())
	}
	body := string(mustRead(t, seed))
	r.push(t, map[string]string{"repos/x.tfstate": body, "forgotten/y-2026-11-01.tfstate": body})

	t.Setenv(EnvStateKeyNext, next)
	res, err := Rekey(cfg)
	if err != nil || res != (RekeyResult{Rekeyed: 2}) {
		t.Fatalf("rekey: %+v %v\n%s%s", res, err, stdoutText(), stderrText())
	}

	// Finish: the next key becomes the current one.
	t.Setenv(EnvStateKey, next)
	os.Unsetenv(EnvStateKeyNext)
	check := filepath.Join(e.tmp, "check")
	if err := os.MkdirAll(check, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"repos/x.tfstate", "forgotten/y-2026-11-01.tfstate"} {
		got := r.show(t, p)
		if !strings.Contains(got, `"key_provider.pbkdf2.k2"`) || strings.Contains(got, "pbkdf2.k1") || strings.Contains(got, `"resources"`) {
			t.Fatalf("%s after rekey is not on k2 alone, encrypted:\n%s", p, got)
		}
		f := filepath.Join(check, filepath.Base(p))
		if err := os.WriteFile(f, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		log.Reset()
		if err := run(encFor(t, next, ""), f, "plan", "-detailed-exitcode", "-input=false", "-lock=false"); err != nil {
			t.Fatalf("%s: plan with the new key alone: %v\n%s", p, err, log.String())
		}
		if !strings.Contains(log.String(), "No changes.") {
			t.Errorf("%s: plan output:\n%s", p, log.String())
		}
		// Control: the old key alone cannot read it any more.
		log.Reset()
		err := run(encFor(t, cur, ""), f, "state", "list")
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Errorf("%s: the old key alone still reads it (%v)\n%s", p, err, log.String())
		}
	}
	_, pc, _ := strings.Cut(cur, ":")
	_, pn, _ := strings.Cut(next, ":")
	if out := stdoutText() + stderrText(); strings.Contains(out, pc) || strings.Contains(out, pn) {
		t.Error("rekey output holds a passphrase")
	}
}

// The real OpenTofu: a rotation interrupted half-way leaves the remote with
// one state on the next key and one still on the current key. Rekey run
// again with the same two keys rekeys both (it reads with the next key
// first, then the current one), and afterwards each reads with the next key
// alone.
func TestRekey_RerunOnPartlyRekeyedRemoteIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("real tofu: skipped under -short")
	}
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	e := setup(t)
	cfg := userTree(t, "x")
	r := gitMode(t, e, &cfg)
	t.Setenv("PATH", filepath.Dir(tofu)+":/usr/bin:/bin")
	key := func(id string) string {
		raw := make([]byte, 33)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		return id + ":" + base64.StdEncoding.EncodeToString(raw)
	}
	cur, next := key("k1"), key("k2")
	t.Setenv(EnvStateKey, cur)

	root := filepath.Join(e.tmp, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	tf := "terraform {\n  backend \"local\" {}\n}\n\nresource \"terraform_data\" \"x\" {\n  input = \"hello\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	run := func(enc, state string, args ...string) error {
		dd := filepath.Join(e.tmp, "data-"+filepath.Base(state))
		for _, a := range [][]string{{"init", "-input=false", "-reconfigure", "-backend-config=path=" + state}, args} {
			c := exec.Command(tofu, append([]string{"-chdir=" + root}, a...)...)
			c.Env = append(credentialFreeEnv(), "TF_DATA_DIR="+dd, "TF_ENCRYPTION="+enc)
			c.Stdout, c.Stderr = &log, &log
			if err := c.Run(); err != nil {
				return err
			}
		}
		return nil
	}
	seed := filepath.Join(e.tmp, "seed.tfstate")
	if err := run(encFor(t, cur, ""), seed, "apply", "-auto-approve", "-input=false"); err != nil {
		t.Fatalf("apply: %v\n%s", err, log.String())
	}
	body := string(mustRead(t, seed))
	paths := []string{"repos/x.tfstate", "forgotten/y-2026-11-01.tfstate"}
	r.push(t, map[string]string{paths[0]: body, paths[1]: body})

	t.Setenv(EnvStateKeyNext, next)
	if res, err := Rekey(cfg); err != nil || res != (RekeyResult{Rekeyed: 2}) {
		t.Fatalf("first rekey: %+v %v\n%s%s", res, err, stdoutText(), stderrText())
	}
	// Half-way: one state back on its pre-rekey blob (the current key).
	r.push(t, map[string]string{paths[0]: body})
	if got := r.show(t, paths[0]); got != body {
		t.Fatalf("%s not reset to its pre-rekey blob", paths[0])
	}
	if res, err := Rekey(cfg); err != nil || res != (RekeyResult{Rekeyed: 2}) {
		t.Fatalf("rerun: %+v %v\n%s%s", res, err, stdoutText(), stderrText())
	}

	// Finish, then read each with the next key alone.
	t.Setenv(EnvStateKey, next)
	os.Unsetenv(EnvStateKeyNext)
	check := filepath.Join(e.tmp, "check")
	if err := os.MkdirAll(check, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		got := r.show(t, p)
		if !strings.Contains(got, `"key_provider.pbkdf2.k2"`) || strings.Contains(got, "pbkdf2.k1") {
			t.Fatalf("%s after the rerun is not on k2 alone", p)
		}
		f := filepath.Join(check, filepath.Base(p))
		if err := os.WriteFile(f, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		log.Reset()
		if err := run(encFor(t, next, ""), f, "plan", "-detailed-exitcode", "-input=false", "-lock=false"); err != nil {
			t.Fatalf("%s: plan with the next key alone: %v\n%s", p, err, log.String())
		}
		if !strings.Contains(log.String(), "No changes.") {
			t.Errorf("%s: plan output:\n%s", p, log.String())
		}
	}
}

// A rekey commit that conflicts with the remote was never pushed, and a
// local rerun would rebase the same commit into the same conflict: the
// advice is to remove .state/ and rekey again. That loses nothing because
// Rekey refuses a clone with earlier unpushed commits
// (TestRekey_RefusesUnpushedCommitInClone). It names no state file and
// no key.
func TestRekeyCommitErr_StateMovedAdvisesRemovingClone(t *testing.T) {
	t.Setenv(EnvStateKey, testStateKey)
	t.Setenv("GITHUB_YAML_STATE_KEY_NEXT", testStateKeyNext)
	in := fmt.Errorf("%w: repos/secret-a.tfstate changed on the remote too; the local commit is kept in %s/", statestore.ErrStateMoved, statestore.Dir)
	err := rekeyCommitErr(in)
	if !errors.Is(err, statestore.ErrStateMoved) {
		t.Fatalf("err = %v, want ErrStateMoved", err)
	}
	msg := err.Error()
	for _, want := range []string{"nothing was pushed", "remove " + statestore.Dir + "/", EnvStateKey, "run rekey again"} {
		if !strings.Contains(msg, want) {
			t.Errorf("advice lacks %q: %s", want, msg)
		}
	}
	for _, bad := range []string{"secret-a", "dummy-passphrase", "k1:", "k2:", "is kept"} {
		if strings.Contains(msg, bad) {
			t.Errorf("advice contains %q: %s", bad, msg)
		}
	}
}

// A local clone that holds a commit an earlier failed push left (an apply
// whose state push failed) is refused before any OpenTofu call: rekeying on
// top of it would make removing .state/ after a conflict lose that commit.
// The advice is `state push` first; the unpushed commit stays as it was.
func TestRekey_RefusesUnpushedCommitInClone(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "demo")
	r := gitMode(t, e, &cfg)
	t.Setenv(EnvStateKeyNext, testStateKeyNext)
	r.push(t, map[string]string{"repos/demo.tfstate": stateWithRepo})
	if _, err := Rekey(cfg); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(cfg.Dir, statestore.Dir)
	if err := os.WriteFile(filepath.Join(clone, "repos", "demo.tfstate"), []byte(stateEmptied), 0o600); err != nil {
		t.Fatal(err)
	}
	gitQ(t, clone, "commit", "--quiet", "-am", "state: apply (unpushed)")
	head := gitQ(t, clone, "rev-parse", "HEAD")
	before := countSub(t, e, "state")
	_, err := Rekey(cfg)
	if err == nil || !strings.Contains(err.Error(), "github-yaml state push") || strings.Contains(err.Error(), "demo") {
		t.Fatalf("err = %v, want a refusal that says to run state push first and names no stack", err)
	}
	if n := countSub(t, e, "state") - before; n != 0 {
		t.Errorf("%d tofu state calls after the refusal, want none", n)
	}
	if got := gitQ(t, clone, "rev-parse", "HEAD"); got != head {
		t.Errorf("clone HEAD moved from %s to %s", head, got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: rekey (jdoe/cfg@0123abc)" {
		t.Errorf("remote head %q, want the first rekey commit", got)
	}
}

// A state file another run pushes while rekey works (here: just before the
// rekey push, which is then rebased onto it) was never rekeyed and still
// opens only with the current key. Rekey must not report success: after the
// push it lists the state files again and fails, naming no file.
func TestRekey_FailsOnFileAddedDuringRekey(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "demo")
	r := gitMode(t, e, &cfg)
	t.Setenv(EnvStateKeyNext, testStateKeyNext)
	r.push(t, map[string]string{"repos/demo.tfstate": stateWithRepo})
	pushed := false
	old := gitRunner
	gitRunner = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		if !pushed && slices.Contains(args, "push") {
			pushed = true
			r.push(t, map[string]string{"repos/late-repo.tfstate": stateWithRepo})
		}
		return statestore.ExecGit(ctx, dir, args...)
	}
	t.Cleanup(func() { gitRunner = old })
	res, err := Rekey(cfg)
	if !pushed {
		t.Fatal("rekey never pushed")
	}
	if r.show(t, "repos/late-repo.tfstate") == "" {
		t.Fatal("the concurrent file is not on the remote")
	}
	if err == nil {
		t.Fatalf("rekey passed (%+v) with a state file it never rekeyed", res)
	}
	if !strings.Contains(err.Error(), "run rekey again") || strings.Contains(err.Error(), "late-repo") {
		t.Fatalf("err = %v, want advice to run rekey again that names no file", err)
	}
}
