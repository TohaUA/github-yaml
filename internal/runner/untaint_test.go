package runner

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/statestore"
)

// stateTaintedID is a tainted github_repository.this that holds repo_id: a
// create whose apply failed after Read recorded the ID, or a manual taint.
var stateTaintedID = strings.Replace(stateTaintedNoID, `"attributes":{"id":"demo","name":"demo"}`, `"attributes":{"id":"demo","name":"demo","repo_id":4242}`, 1)

// stateTaintedOther is stateTaintedNoID with a second, tainted resource
// outside github_repository.this, which untaint must not touch.
const stateTaintedOther = `{"version":4,"terraform_version":"1.17.2","serial":3,"lineage":"lin-1","outputs":{},"resources":[` +
	`{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"status":"tainted","attributes":{"id":"demo","name":"demo"}}]},` +
	`{"mode":"managed","type":"github_issue_labels","name":"this","module":"module.repository","instances":[{"index_key":0,"status":"tainted","attributes":{"id":"demo","repository":"demo"}}]}]}`

// fakeUntainted is state (serial 3) as the fake tofu's untaint leaves it.
func fakeUntainted(state string) string {
	return strings.Replace(strings.Replace(state, `"status":"tainted",`, "", 1), `"serial":3,`, `"serial":4,`, 1)
}

const liveDemo = `{"id":4242,"name":"demo","full_name":"acme-org/demo","owner":{"login":"acme-org"}}`

// untaintSeq is the sequence of init keys, state subcommands and untaint
// calls the fake tofu recorded.
func untaintSeq(t *testing.T, e *env) []string {
	t.Helper()
	var seq []string
	for _, c := range readCalls(t, e.tfLog) {
		switch c.sub() {
		case "init":
			for _, a := range c.args {
				if k, ok := strings.CutPrefix(a, "-backend-config=key="); ok {
					seq = append(seq, "init "+k)
				}
			}
		case "state":
			seq = append(seq, "state "+c.args[2])
		case "untaint":
			seq = append(seq, strings.Join(c.args[1:], " "))
		}
	}
	return seq
}

// Every refusal names the repository and why, ends with "nothing was
// changed", and leaves the state byte-identical: no untaint, no push, no S3
// call. A 404 is refused like any other answer that is not this owner's
// repository, since a token that cannot see a private repository gets 404
// too; a tainted state without repo_id is untainted only on the live check.
func TestUntaint_Refuses(t *testing.T) {
	for name, c := range map[string]struct {
		state, route string
		fail         int
		want         []string
		noGitHub     bool // refused before GitHub is asked
	}{
		"no state":    {want: []string{"untaint: repos/demo: no state at github/acme-org/repos/demo.tfstate"}, noGitHub: true},
		"emptied":     {state: stateEmptied, want: []string{"untaint: repos/demo: the state holds no github_repository.this"}, noGitHub: true},
		"data only":   {state: stateDataOnly, want: []string{"untaint: repos/demo: the state holds no github_repository.this"}, noGitHub: true},
		"not tainted": {state: stateWithRepo, route: liveDemo, want: []string{"untaint: repos/demo: github_repository.this is not tainted; nothing to do"}, noGitHub: true},
		"live 404": {state: stateTaintedNoID, want: []string{"untaint: repos/demo: GitHub does not show acme-org/demo (404",
			"a token that cannot see a private repository also gets 404",
			"if GitHub has it, add it to this token's selection (a fine-grained PAT limited to selected repositories) and run untaint again; " +
				"use forget --tainted-no-id only if the owner sees it gone on GitHub"}},
		"live 403":      {state: stateTaintedNoID, fail: 403, want: []string{"untaint: repos/demo: GET /repos/acme-org/demo failed", "403"}},
		"another owner": {state: stateTaintedNoID, route: `{"id":4242,"name":"demo","full_name":"other-org/demo","owner":{"login":"other-org"}}`, want: []string{"untaint: repos/demo: acme-org/demo resolves to other-org/demo"}},
		"a former name": {state: stateTaintedNoID, route: `{"id":4242,"name":"site","full_name":"acme-org/site","owner":{"login":"acme-org"}}`, want: []string{"untaint: repos/demo: acme-org/demo is a former name; GitHub calls it acme-org/site"}},
		"id mismatch": {state: strings.Replace(stateTaintedID, `"repo_id":4242`, `"repo_id":7`, 1), route: liveDemo,
			want: []string{"untaint: repos/demo: acme-org/demo is repository ID 4242, but the state holds 7"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			if c.route != "" {
				e.gh.routes["/repos/acme-org/demo"] = c.route
			}
			if c.fail != 0 {
				e.gh.fail["/repos/acme-org/demo"] = ghFail{Status: c.fail, Body: `{"message":"Forbidden"}`}
			}
			s3, dir, _ := forgetTree(t, e)
			orig := "github/acme-org/repos/demo.tfstate"
			if c.state != "" {
				e.seed(t, orig, c.state)
			}
			id, err := Untaint(loadCfg(t, dir), "demo")
			if err == nil {
				t.Fatalf("untaint accepted it (id %d)", id)
			}
			for _, w := range append(c.want, "; nothing was changed") {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err %q lacks %q", err, w)
				}
			}
			if !strings.HasSuffix(err.Error(), "; nothing was changed") {
				t.Errorf("err %q does not end with \"; nothing was changed\"", err)
			}
			for _, s := range untaintSeq(t, e) {
				if s == "state push" || strings.HasPrefix(s, "untaint") {
					t.Errorf("ran %q", s)
				}
			}
			if c.state != "" {
				if got := string(mustRead(t, e.object(orig))); got != c.state {
					t.Errorf("state changed:\n%s", got)
				}
			} else if _, err := os.Stat(e.object(orig)); !os.IsNotExist(err) {
				t.Errorf("a state was written: %v", err)
			}
			if len(s3.reqs) != 0 {
				t.Errorf("S3 HTTP calls %q", s3.reqs)
			}
			hits := e.gh.hitsCopy()
			if c.noGitHub && len(hits) != 0 {
				t.Errorf("GitHub asked: %q", hits)
			}
			if !c.noGitHub && !slices.Contains(hits, "/repos/acme-org/demo") {
				t.Errorf("GitHub not asked: %q", hits)
			}
		})
	}
}

func TestUntaint_RefusesBadName(t *testing.T) {
	e := setup(t)
	_, dir, _ := forgetTree(t, e)
	for _, bad := range []string{"..", "a/b", ""} {
		if _, err := Untaint(loadCfg(t, dir), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if n := len(readCalls(t, e.tfLog)); n != 0 {
		t.Errorf("%d tofu calls", n)
	}
}

// A tainted github_repository.this that GitHub shows under this owner (with
// the state's repo_id, when it holds one) is untainted with `tofu untaint` of
// that one address, from the state-move root initialised on the stack's key;
// the result is pulled back. Nothing else in the state changes.
func TestUntaint_ClearsTaint(t *testing.T) {
	for name, state := range map[string]string{
		"no repo_id":       stateTaintedNoID,
		"matching repo_id": stateTaintedID,
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.gh.routes["/repos/acme-org/demo"] = strings.Replace(liveDemo, `"acme-org"}`, `"ACME-org"}`, 1)
			s3, dir, _ := forgetTree(t, e)
			orig := "github/acme-org/repos/demo.tfstate"
			e.seed(t, orig, state)
			id, err := Untaint(loadCfg(t, dir), "demo")
			if err != nil {
				t.Fatal(err)
			}
			if id != 4242 {
				t.Errorf("id %d, want the live 4242", id)
			}
			want := []string{"init " + orig, "state pull", "untaint -lock-timeout=5m0s module.repository.github_repository.this", "state pull"}
			if seq := untaintSeq(t, e); !slices.Equal(seq, want) {
				t.Fatalf("sequence %q\nwant %q", seq, want)
			}
			for _, c := range readCalls(t, e.tfLog) {
				if c.sub() == "untaint" && slices.ContainsFunc(c.args, func(a string) bool { return strings.HasPrefix(a, "-target") }) {
					t.Errorf("untaint argv %q", c.args)
				}
			}
			// The fake clears the first tainted status, here the
			// repository's, and bumps the serial;
			// TestUntaint_RealTofu_GitMode runs the real one.
			if got, want := string(mustRead(t, e.object(orig))), fakeUntainted(state); got != want {
				t.Errorf("state after untaint:\n%s\nwant\n%s", got, want)
			}
			if len(s3.reqs) != 0 {
				t.Errorf("S3 HTTP calls %q", s3.reqs)
			}
		})
	}
}

// A failed `tofu untaint` is reported and leaves the state as it was.
func TestUntaint_TofuFailure(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/acme-org/demo"] = liveDemo
	script(t, e, "untaint", 1, "", "Error: boom", 1)
	_, dir, _ := forgetTree(t, e)
	orig := "github/acme-org/repos/demo.tfstate"
	e.seed(t, orig, stateTaintedNoID)
	_, err := Untaint(loadCfg(t, dir), "demo")
	if err == nil || !strings.Contains(err.Error(), "untaint: repos/demo: tofu untaint") {
		t.Fatalf("err %v", err)
	}
	if got := string(mustRead(t, e.object(orig))); got != stateTaintedNoID {
		t.Errorf("state changed:\n%s", got)
	}
}

// In state mode git the untainted state is committed and pushed in one state
// commit, the way rename and forget push theirs (commitKeys).
func TestUntaint_GitMode_CommitsTheKey(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo"] = `{"id":4242,"name":"demo","full_name":"jdoe/demo","owner":{"login":"jdoe"}}`
	cfg := userTree(t, "demo")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/demo.tfstate": stateTaintedNoID})
	if _, err := Untaint(cfg, "demo"); err != nil {
		t.Fatal(err)
	}
	if got, want := r.show(t, "repos/demo.tfstate"), fakeUntainted(stateTaintedNoID); got != want {
		t.Fatalf("remote repos/demo.tfstate = %q, want %q", got, want)
	}
	if got := gitQ(t, r.bare, "show", "--name-only", "--format=", r.branch); got != "repos/demo.tfstate" {
		t.Errorf("head commit files %q", got)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", r.branch); got != "2" {
		t.Errorf("%s commits on the state branch, want 2 (the seed and one state commit)", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: repos/demo (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
}

// A refusal in state mode git pushes nothing, not even a commit an earlier
// failed push left in the clone (state push is the way to push that), and
// leaves the clone as it was.
func TestUntaint_GitMode_RefusalPushesNothing(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "demo")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/demo.tfstate": stateTaintedNoID})
	if _, err := Untaint(cfg, "demo"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("first run: err %v, want the 404 refusal", err)
	}
	clone := filepath.Join(cfg.Dir, statestore.Dir)
	if err := os.WriteFile(filepath.Join(clone, "repos", "other.tfstate"), []byte(stateWithRepo), 0o600); err != nil {
		t.Fatal(err)
	}
	gitQ(t, clone, "add", "--", "repos/other.tfstate")
	gitQ(t, clone, "commit", "--quiet", "-m", "state: apply (unpushed)")
	remote := gitQ(t, r.bare, "rev-parse", r.branch)
	_, err := Untaint(cfg, "demo")
	if err == nil || !strings.HasSuffix(err.Error(), "nothing was changed") {
		t.Fatalf("err %v", err)
	}
	if got := gitQ(t, r.bare, "rev-parse", r.branch); got != remote {
		t.Errorf("remote branch moved from %s to %s", remote, got)
	}
	if got := string(mustRead(t, filepath.Join(clone, "repos", "demo.tfstate"))); got != stateTaintedNoID {
		t.Errorf("clone state changed:\n%s", got)
	}
}

// realTofu runs, with the real OpenTofu, init on the local backend at state
// in a root holding only that backend, then args, with TF_ENCRYPTION enc
// and stdin in; it returns stdout.
func realTofu(t *testing.T, tofu, enc, state string, in []byte, args ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backend.tf"), backendTF("local"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, a := range [][]string{{"init", "-input=false", "-reconfigure", "-backend-config=path=" + state}, args} {
		out.Reset()
		var log bytes.Buffer
		c := exec.Command(tofu, append([]string{"-chdir=" + dir}, a...)...)
		c.Env = append(credentialFreeEnv(), "TF_DATA_DIR="+filepath.Join(dir, ".data"), "TF_ENCRYPTION="+enc)
		c.Stdin, c.Stdout, c.Stderr = bytes.NewReader(in), &out, &log
		if err := c.Run(); err != nil {
			t.Fatalf("tofu %q: %v\n%s%s", a, err, out.String(), log.String())
		}
	}
	return out.Bytes()
}

// The real OpenTofu, state mode git, a key rotation under way (both keys
// set): untaint clears the taint of github_repository.this only, keeps every
// other resource and instance (another tainted one included), and stores the
// state encrypted with the current key, which alone decrypts it.
func TestUntaint_RealTofu_GitMode(t *testing.T) {
	if testing.Short() {
		t.Skip("real tofu: skipped under -short")
	}
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	key := func(id string) string {
		raw := make([]byte, 33)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		return id + ":" + base64.StdEncoding.EncodeToString(raw)
	}
	for name, state := range map[string]string{
		"no repo_id":             stateTaintedNoID,
		"matching repo_id":       stateTaintedID,
		"other tainted resource": stateTaintedOther,
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.gh.routes["/repos/jdoe/demo"] = `{"id":4242,"name":"demo","full_name":"jdoe/demo","owner":{"login":"jdoe"}}`
			cfg := userTree(t, "demo")
			r := gitMode(t, e, &cfg)
			t.Setenv("PATH", filepath.Dir(tofu)+":/usr/bin:/bin")
			cur, next := key("k1"), key("k2")
			t.Setenv(EnvStateKey, cur)
			t.Setenv(EnvStateKeyNext, next)
			enc := encFor(t, cur, "")
			// The builtin provider needs no download; untaint reads no
			// provider schema.
			plain := strings.ReplaceAll(state, `"module":"module.repository",`, `"module":"module.repository","provider":"provider[\"terraform.io/builtin/terraform\"]",`)
			plain = strings.Replace(plain, `"terraform_version":"1.17.2"`, `"terraform_version":"1.13.0"`, 1)
			seed := filepath.Join(t.TempDir(), "seed.tfstate")
			realTofu(t, tofu, enc, seed, []byte(plain), "state", "push", "-")
			sealed := mustRead(t, seed)
			before := realTofu(t, tofu, enc, seed, nil, "state", "pull")
			r.push(t, map[string]string{"repos/demo.tfstate": string(sealed)})

			id, err := Untaint(cfg, "demo")
			if err != nil || id != 4242 {
				t.Fatalf("untaint: %d %v\n%s%s", id, err, stdoutText(), stderrText())
			}
			got := r.show(t, "repos/demo.tfstate")
			if !strings.Contains(got, `"key_provider.pbkdf2.k1"`) || strings.Contains(got, "pbkdf2.k2") || strings.Contains(got, `"resources"`) {
				t.Fatalf("remote state is not encrypted with the current key alone:\n%s", got)
			}
			f := filepath.Join(t.TempDir(), "after.tfstate")
			if err := os.WriteFile(f, []byte(got), 0o600); err != nil {
				t.Fatal(err)
			}
			after := realTofu(t, tofu, enc, f, nil, "state", "pull")

			var b, a struct {
				Serial    int              `json:"serial"`
				Lineage   string           `json:"lineage"`
				Outputs   any              `json:"outputs"`
				Resources []map[string]any `json:"resources"`
			}
			for _, p := range []struct {
				raw []byte
				v   any
			}{{before, &b}, {after, &a}} {
				d := json.NewDecoder(bytes.NewReader(p.raw))
				d.UseNumber()
				if err := d.Decode(p.v); err != nil {
					t.Fatalf("%s: %v", p.raw, err)
				}
			}
			if a.Lineage != b.Lineage || a.Serial <= b.Serial {
				t.Errorf("lineage/serial %s/%d after, %s/%d before", a.Lineage, a.Serial, b.Lineage, b.Serial)
			}
			// Expected: the state before, with the repository's status
			// removed; resources compared by address.
			addr := func(r map[string]any) string {
				return r["module"].(string) + "." + r["type"].(string) + "." + r["name"].(string)
			}
			want := map[string]any{}
			for _, res := range b.Resources {
				if addr(res) == "module.repository.github_repository.this" {
					for _, in := range res["instances"].([]any) {
						delete(in.(map[string]any), "status")
					}
				}
				want[addr(res)] = res
			}
			gotRes := map[string]any{}
			for _, res := range a.Resources {
				gotRes[addr(res)] = res
			}
			wb, _ := json.Marshal(want)
			gb, _ := json.Marshal(gotRes)
			if !bytes.Equal(wb, gb) || !jsonEqual(t, mustJSON(t, a.Outputs), mustJSON(t, b.Outputs)) {
				t.Errorf("resources after untaint\n%s\nwant\n%s", gb, wb)
			}
			if name == "other tainted resource" && !strings.Contains(string(gb), `"status":"tainted"`) {
				t.Error("the other tainted resource was untainted too")
			}
			if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: repos/demo (jdoe/cfg@0123abc)" {
				t.Errorf("commit message %q", got)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
