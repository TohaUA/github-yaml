package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/runner"
	"github.com/TohaUA/github-yaml/internal/scaffold"
)

const hdr = "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/main/schema/%s.schema.json\n"

const cfgBody = `owner: acme-org
kind: org
backend: {bucket: b, endpoint: "https://s3.example.test", region: main, key_prefix: github/acme-org}
`

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["github-yaml.yaml"] = fmt.Sprintf(hdr, "config") + cfgBody
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func do(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestValidateCommand(t *testing.T) {
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "features: {wikii: false}\n"})
	code, out, _ := do("validate", "--dir", dir)
	if code != 1 || !strings.HasPrefix(out, "repos/demo.yaml:/features: ") || !strings.Contains(out, "wikii") {
		t.Fatalf("code %d out %q", code, out)
	}

	dir = writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"})
	if code, out, errs := do("validate", "--dir", dir); code != 0 || out != "" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestValidateWarningDoesNotFail(t *testing.T) {
	old := strings.Replace(fmt.Sprintf(hdr, "repo"), "/main/", "/v0.0.1/", 1)
	dir := writeTree(t, map[string]string{"repos/demo.yaml": old + "description: ok\n"})
	prev := validateVersion
	validateVersion = func() string { return "v0.0.2" }
	t.Cleanup(func() { validateVersion = prev })
	code, out, errs := do("validate", "--dir", dir)
	if code != 0 {
		t.Fatalf("a warning must not fail: code %d out %q err %q", code, out, errs)
	}
	if !strings.Contains(out+errs, "warning") {
		t.Fatalf("warning not printed: %q %q", out, errs)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
}

func TestChangedCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := writeTree(t, map[string]string{
		"repos/a.yaml": fmt.Sprintf(hdr, "repo") + "description: a\n",
		"repos/b.yaml": fmt.Sprintf(hdr, "repo") + "description: b\n",
		"README.md":    "x\n",
	})
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "checkout", "-q", "-b", "topic")
	os.WriteFile(filepath.Join(dir, "repos/b.yaml"), []byte(fmt.Sprintf(hdr, "repo")+"description: changed\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("y\n"), 0o644)
	git(t, dir, "commit", "-q", "-am", "change")

	code, out, errs := do("changed", "--base", "main", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d err %q", code, errs)
	}
	var got []map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if len(got) != 2 || got[0]["kind"] != "repo" || got[0]["repo"] != "b" || got[1]["kind"] != "org" {
		t.Fatalf("got %v", got)
	}

	if code, _, errs := do("changed", "--dir", dir); code != 2 || !strings.Contains(errs, "--base") {
		t.Fatalf("missing --base: code %d err %q", code, errs)
	}
}

// What `github-yaml rename --from a --to c` stages (git mv of the repo
// file plus the renamed/a.yaml marker) is accepted by changed.
func TestChangedAcceptsRenameWithMarker(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := writeTree(t, map[string]string{
		"repos/a.yaml": fmt.Sprintf(hdr, "repo") + "description: a\n",
	})
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "checkout", "-q", "-b", "topic")
	git(t, dir, "mv", "repos/a.yaml", "repos/c.yaml")
	git(t, dir, "commit", "-q", "-m", "rename without marker")
	if code, _, errs := do("changed", "--base", "main", "--dir", dir); code != 1 || !strings.Contains(errs, "github-yaml rename") {
		t.Fatalf("rename without marker: code %d err %q", code, errs)
	}
	os.MkdirAll(filepath.Join(dir, "renamed"), 0o755)
	os.WriteFile(filepath.Join(dir, "renamed", "a.yaml"), []byte("to: c\nrenamed_on: \"2026-11-28\"\n"), 0o644)
	git(t, dir, "add", "renamed/a.yaml")
	git(t, dir, "commit", "-q", "-m", "marker")
	// The working tree must not matter: the marker is read at HEAD.
	os.WriteFile(filepath.Join(dir, "renamed", "a.yaml"), []byte("to: zzz\n"), 0o644)
	code, out, errs := do("changed", "--base", "main", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d err %q", code, errs)
	}
	if strings.TrimSpace(out) != `[{"kind":"repo","repo":"c"},{"kind":"org"}]` {
		t.Fatalf("got %s", out)
	}
}

func TestUnmanagedCommand(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		fmt.Fprint(w, `[{"name":"demo"},{"name":"extra"},{"name":"MixedCase"}]`)
	}))
	defer srv.Close()
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)

	dir := writeTree(t, map[string]string{
		"repos/demo.yaml":      fmt.Sprintf(hdr, "repo"),
		"repos/mixedcase.yaml": fmt.Sprintf(hdr, "repo"),
	})
	code, out, _ := do("unmanaged", "--dir", dir)
	if code != 1 || !strings.Contains(out, "extra") || !strings.Contains(out, "MixedCase") || !strings.Contains(out, "mixedcase") {
		t.Fatalf("code %d out %q", code, out)
	}
	if len(seen) == 0 || !strings.HasPrefix(seen[0], "/orgs/acme-org/repos?") {
		t.Fatalf("requests %v", seen)
	}

	os.Remove(filepath.Join(dir, "repos/mixedcase.yaml"))
	os.WriteFile(filepath.Join(dir, "repos/extra.yaml"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "repos/MixedCase.yaml"), nil, 0o644)
	if code, out, _ := do("unmanaged", "--dir", dir); code != 0 || out != "" {
		t.Fatalf("clean: code %d out %q", code, out)
	}
}

func TestUnmanagedUserKind(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			fmt.Fprint(w, `{"login":"jdoe"}`)
			return
		}
		path = r.URL.Path + "?" + r.URL.RawQuery
		fmt.Fprint(w, `[{"name":"demo","owner":{"login":"JDoe"}},{"name":"forked","owner":{"login":"someone-else"}}]`)
	}))
	defer srv.Close()
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo")})
	os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(strings.NewReplacer("kind: org", "kind: user", "acme-org", "jdoe").Replace(cfgBody)), 0o644)
	code, out, _ := do("unmanaged", "--dir", dir)
	if code != 0 || out != "" {
		t.Fatalf("code %d out %q (a repo owned by someone else must be ignored)", code, out)
	}
	if !strings.HasPrefix(path, "/user/repos?") || !strings.Contains(path, "affiliation=owner") {
		t.Fatalf("path %q", path)
	}
}

func TestUsage(t *testing.T) {
	if code, _, errs := do("nope"); code != 2 || !strings.Contains(errs, "usage") {
		t.Fatalf("code %d err %q", code, errs)
	}
}

// The usage text shows the v0.2 init form (git state by default, the S3
// flags optional) and --secrets on state push and rekey.
func TestUsage_V02Forms(t *testing.T) {
	_, _, errs := do("nope")
	init := "init --owner O --kind user|org [--state git|s3] [--visibility public|private|all] " +
		"[--bucket B --endpoint URL --region R --key-prefix P] [--module M] [--engine-version vX.Y.Z] [--runner R]"
	if !strings.Contains(strings.Join(strings.Fields(errs), " "), init) {
		t.Fatalf("top-level usage lacks %q:\n%s", init, errs)
	}
	if _, _, errs := do("state", "nope"); !strings.Contains(errs, "usage: github-yaml state push [--baseline-only] [--dir D] [--secrets op|env]") {
		t.Fatalf("state usage %q", errs)
	}
	if _, _, errs := do("rekey", "extra"); !strings.Contains(errs, "usage: github-yaml rekey [--dir D] [--secrets op|env]") {
		t.Fatalf("rekey usage %q", errs)
	}
}

// repos.visibility public with S3 state was a validate warning in v0.2.x;
// since v0.3.0 config.Load refuses it, so validate reports it as an error
// on github-yaml.yaml and exits 1, and no warning line is printed.
func TestValidateRefusesPublicScopeWithS3State(t *testing.T) {
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: public\n"})
	cfg := fmt.Sprintf(hdr, "config") + cfgBody + "repos: {visibility: public}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := do("validate", "--dir", dir)
	want := "repos.visibility public needs state.mode git (state.mode is s3)"
	if code != 1 || !strings.Contains(out+errs, "github-yaml.yaml:") || !strings.Contains(out+errs, want) || strings.Contains(out+errs, "warning") {
		t.Fatalf("code %d out %q err %q, want an error %q", code, out, errs, want)
	}
}

// privateUserTree is a v0.3.0-shaped config repo: kind user, git state,
// private scope, plus files.
func privateUserTree(t *testing.T, files map[string]string, extraCfg string) string {
	t.Helper()
	dir := writeTree(t, files)
	cfg := fmt.Sprintf(hdr, "config") + "owner: example-user\nkind: user\nstate: {mode: git}\nrepos:\n  visibility: private\n" + extraCfg
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The caller passes its scope; validate fails when github-yaml.yaml says
// another one, so a public-scope workflow never runs a private config.
func TestValidate_CIScopeMismatch(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	dir := privateUserTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: private\n"}, "ci: {runner: example-runner-set}\n")
	code, out, errs := do("validate", "--dir", dir, "--ci-scope", "public")
	want := "github-yaml.yaml:/repos/visibility: workflow scope public differs from repos.visibility private"
	if code != 1 || !strings.Contains(out, want) {
		t.Fatalf("code %d out %q err %q, want %q", code, out, errs, want)
	}
	if code, out, errs := do("validate", "--dir", dir, "--ci-scope", "private"); code != 0 || out != "" {
		t.Fatalf("matching scope: code %d out %q err %q", code, out, errs)
	}
	if code, _, errs := do("validate", "--dir", dir, "--ci-scope", "bogus"); code != 2 || !strings.Contains(errs, "--ci-scope") {
		t.Fatalf("bogus scope: code %d err %q", code, errs)
	}
}

// The schema passes a ci.watch entry of "../x.yml" that Load refuses (its
// repo is not a valid name); validate must still fail, with or without
// --ci-scope, so a mismatched scope never passes the CI gate.
func TestValidate_FailsWhenLoadRefuses(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	dir := privateUserTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: private\n"}, "ci: {watch: [\"../x.yml\"]}\n")
	for _, args := range [][]string{{"--ci-scope", "public"}, nil} {
		code, out, errs := do(append([]string{"validate", "--dir", dir}, args...)...)
		if code != 1 || !strings.Contains(out, "github-yaml.yaml:: ") || !strings.Contains(out, "ci.watch entry") {
			t.Fatalf("args %v: code %d out %q err %q, want exit 1 with the Load error", args, code, out, errs)
		}
	}
}

// The caller passes its unsafe mode; validate fails when github-yaml.yaml
// ci.unsafe (default hold) says another one, so a caller and a config that
// disagree never plan, and an auto caller never runs a hold config.
func TestValidate_CIUnsafeMismatch(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	repos := map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: private\n"}
	for _, tc := range []struct {
		ci, flag string
		code     int
		want     string
	}{
		{"ci: {runner: example-runner-set}\n", "hold", 0, ""},
		{"ci: {runner: example-runner-set}\n", "auto", 1, "github-yaml.yaml:/ci/unsafe: workflow unsafe auto differs from ci.unsafe hold"},
		{"ci: {runner: example-runner-set, unsafe: hold}\n", "auto", 1, "github-yaml.yaml:/ci/unsafe: workflow unsafe auto differs from ci.unsafe hold"},
		{"ci: {runner: example-runner-set, unsafe: auto}\n", "auto", 0, ""},
		{"ci: {runner: example-runner-set, unsafe: auto}\n", "hold", 1, "github-yaml.yaml:/ci/unsafe: workflow unsafe hold differs from ci.unsafe auto"},
		{"ci: {runner: example-runner-set, unsafe: auto}\n", "", 0, ""},
	} {
		dir := privateUserTree(t, repos, tc.ci)
		args := []string{"validate", "--dir", dir}
		if tc.flag != "" {
			args = append(args, "--ci-unsafe", tc.flag)
		}
		code, out, errs := do(args...)
		if code != tc.code || (tc.want == "" && out != "") || !strings.Contains(out, tc.want) {
			t.Errorf("%q --ci-unsafe %q: code %d out %q err %q, want %d %q", tc.ci, tc.flag, code, out, errs, tc.code, tc.want)
		}
	}
	dir := privateUserTree(t, repos, "")
	for _, bad := range []string{"bogus", "Auto", "always"} {
		if code, _, errs := do("validate", "--dir", dir, "--ci-unsafe", bad); code != 2 || !strings.Contains(errs, "--ci-unsafe must be hold or auto") {
			t.Errorf("--ci-unsafe %q: code %d err %q, want 2", bad, code, errs)
		}
	}
}

// The ci.runner self-hosted refusal ignores case, as runs-on labels do.
func TestValidate_SelfHostedAnyCase(t *testing.T) {
	dir := privateUserTree(t, map[string]string{}, "ci: {runner: Self-Hosted}\n")
	if code, out, errs := do("validate", "--dir", dir); code != 1 || !strings.Contains(out, "github-yaml.yaml:/ci/runner: ") {
		t.Fatalf("code %d out %q err %q, want a /ci/runner schema problem", code, out, errs)
	}
}

// A public-scope config repo runs its CI on GitHub-hosted runners only.
func TestValidate_PublicRejectsSelfHostedRunner(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	dir := privateUserTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: public\n"}, "")
	cfg := fmt.Sprintf(hdr, "config") + "owner: example-user\nkind: user\nstate: {mode: git}\nrepos:\n  visibility: public\nci: {runner: example-runner-set}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := do("validate", "--dir", dir); code != 1 || !strings.Contains(out, "github-yaml.yaml:/ci/runner: ci.runner example-runner-set is not a GitHub-hosted runner") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// A config repo (its own file or one in repos.self) with actions.allowed
// selected must allow the engine's reusable workflows, or its CI cannot run.
func TestValidate_SelectedActionsNeedsEnginePattern(t *testing.T) {
	engine := strings.TrimPrefix(scaffold.InitOptions{}.EnginePath(), "github.com/") + "/.github/workflows/*@*"
	selected := func(patterns ...string) string {
		q := make([]string, len(patterns))
		for i, p := range patterns {
			q[i] = fmt.Sprintf("%q", p)
		}
		return fmt.Sprintf(hdr, "repo") + "visibility: private\nactions:\n  allowed: selected\n  selected:\n    github_owned_allowed: true\n    patterns_allowed: [" + strings.Join(q, ", ") + "]\n"
	}
	t.Setenv("GITHUB_REPOSITORY", "example-user/cfg")
	dir := privateUserTree(t, map[string]string{
		"repos/cfg.yaml":   selected("other-owner/thing@*"),
		"repos/peer.yaml":  selected(),
		"repos/fine.yaml":  selected(engine),
		"repos/plain.yaml": selected(), // not a config repo: no warning
		"repos/all.yaml":   fmt.Sprintf(hdr, "repo") + "visibility: private\nactions: {allowed: all}\n",
		"repos/wild.yaml":  selected(strings.SplitN(engine, "/", 2)[0] + "/*"),
	}, "  self: [peer, fine, all, wild]\n")
	code, out, errs := do("validate", "--dir", dir)
	if code != 0 {
		t.Fatalf("a warning must not fail: code %d out %q err %q", code, out, errs)
	}
	for _, r := range []string{"cfg", "peer"} {
		want := "repos/" + r + ".yaml:/actions/selected/patterns_allowed: warning: "
		if !strings.Contains(out, want) || !strings.Contains(out, engine) {
			t.Errorf("no warning for %s (want %q with %q):\n%s", r, want, engine, out)
		}
	}
	for _, r := range []string{"fine", "plain", "all", "wild"} {
		if strings.Contains(out, "repos/"+r+".yaml") {
			t.Errorf("unexpected warning for %s:\n%s", r, out)
		}
	}
	// The own repo counts only when GITHUB_REPOSITORY's owner is the config owner.
	t.Setenv("GITHUB_REPOSITORY", "someone-else/cfg")
	if _, out, _ := do("validate", "--dir", dir); strings.Contains(out, "repos/cfg.yaml") {
		t.Errorf("other owner's repo checked:\n%s", out)
	}
}

// Kind org takes ci only with state git and ci.runner; with state s3 (an
// org that runs locally) and with an empty ci it is refused by the schema,
// so validate never passes a config every other command refuses.
func TestValidate_CIForOrgGit(t *testing.T) {
	dir := writeTree(t, map[string]string{})
	write := func(body string) {
		cfg := fmt.Sprintf(hdr, "config") + body
		if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(orgGitBody + "ci: {runner: example-runner-set}\n")
	if code, out, errs := do("validate", "--dir", dir); code != 0 || out != "" {
		t.Fatalf("org git with ci.runner: code %d out %q err %q", code, out, errs)
	}
	write(orgGitBody + "ci: {}\n")
	if code, out, errs := do("validate", "--dir", dir); code != 1 || !strings.HasPrefix(out, "github-yaml.yaml:") {
		t.Fatalf("org git with empty ci: code %d out %q err %q", code, out, errs)
	}
	write(cfgBody + "ci: {runner: example-runner-set}\n")
	if code, out, errs := do("validate", "--dir", dir); code != 1 || !strings.HasPrefix(out, "github-yaml.yaml:") {
		t.Fatalf("ci on kind org with s3 state: code %d out %q err %q", code, out, errs)
	}
}

// orgGitBody is an org config in state mode git.
const orgGitBody = "owner: acme-org\nkind: org\nstate: {mode: git}\n"

// The caller passes its kind; validate fails when github-yaml.yaml says
// another one, so a caller that lies about kind never runs a plan.
func TestValidate_CIKindMismatch(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	dir := writeTree(t, map[string]string{})
	cfg := fmt.Sprintf(hdr, "config") + orgGitBody + "ci: {runner: example-runner-set}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	want := "github-yaml.yaml:/kind: workflow kind user differs from kind org"
	if code, out, errs := do("validate", "--dir", dir, "--ci-kind", "user"); code != 1 || !strings.Contains(out, want) {
		t.Fatalf("code %d out %q err %q, want %q", code, out, errs, want)
	}
	if code, out, errs := do("validate", "--dir", dir, "--ci-kind", "org"); code != 0 || out != "" {
		t.Fatalf("matching kind: code %d out %q err %q", code, out, errs)
	}
	if code, _, errs := do("validate", "--dir", dir, "--ci-kind", "bogus"); code != 2 || !strings.Contains(errs, "--ci-kind") {
		t.Fatalf("bogus kind: code %d err %q", code, errs)
	}
}

// writePlansFixture writes a plan-all .plans/ in dir and returns its plan
// digest (64 hex).
func writePlansFixture(t *testing.T, dir string) string {
	t.Helper()
	summary := "repos/web: Plan: 0 to add, 1 to change, 0 to destroy. class=safe\n"
	changes := "repos/web github_repository.this update after=" + strings.Repeat("a", 64) + "\n"
	digest := runner.PlanDigest([]byte(summary), []byte(changes), nil)
	for p, c := range map[string]string{
		runner.SummaryFile: summary + "# digest: sha256:" + digest + "\n",
		runner.ChangesFile: changes,
		filepath.Join(".plans", "repos", "web.tfplan"): "opaque",
	} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return digest
}

// plans needs pack or unpack; unpack needs --digest; a missing state key
// is a refusal (exit 1) that names the variable.
func TestCmdPlans_Usage(t *testing.T) {
	if code, _, errs := do("plans"); code != 2 || !strings.Contains(errs, "usage: github-yaml plans pack|unpack") {
		t.Fatalf("plans: code %d stderr %q", code, errs)
	}
	if code, _, errs := do("plans", "nope"); code != 2 || !strings.Contains(errs, "usage: github-yaml plans pack|unpack") {
		t.Fatalf("plans nope: code %d stderr %q", code, errs)
	}
	if code, _, errs := do("plans", "unpack", "--in", "f"); code != 2 || !strings.Contains(errs, "--digest HEX is required") {
		t.Fatalf("unpack without --digest: code %d stderr %q", code, errs)
	}
	if code, _, errs := do("plans", "pack"); code != 2 || !strings.Contains(errs, "--out FILE is required") {
		t.Fatalf("pack without --out: code %d stderr %q", code, errs)
	}
}

// plansOnlyKeyEnv clears every credential but the state key, which it sets
// to key ("" leaves it unset too): plans pack and unpack need nothing else.
func plansOnlyKeyEnv(t *testing.T, key string) {
	t.Helper()
	for _, k := range []string{"GITHUB_YAML_IN_OP", "CI", "GITHUB_TOKEN", "GH_TOKEN", "GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE", runner.EnvStateKeyNext} {
		t.Setenv(k, "")
	}
	t.Setenv(runner.EnvStateKey, key)
}

// plansTrees is a config of every kind and state mode.
func plansTrees(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"user/s3":  userTree(t),
		"user/git": privateUserTree(t, map[string]string{}, ""),
		"org/s3":   writeTree(t, map[string]string{}),
		"org/git":  orgGitTree(t),
	}
}

// With no state key, pack and unpack refuse (exit 1) naming
// GITHUB_YAML_STATE_KEY, in every kind and state mode, before op or any
// other credential is asked for; pack writes no --out.
func TestCmdPlans_NoStateKey(t *testing.T) {
	ran := fakeOpOnPath(t)
	plansOnlyKeyEnv(t, "")
	for name, dir := range plansTrees(t) {
		digest := writePlansFixture(t, dir)
		out := filepath.Join(t.TempDir(), "plans.bin")
		code, _, errs := do("plans", "pack", "--out", out, "--dir", dir, "--secrets", "env")
		if code != 1 || !strings.Contains(errs, "plans pack: "+runner.EnvStateKey) {
			t.Errorf("%s pack: code %d stderr %q", name, code, errs)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: pack wrote --out without a key", name)
		}
		if err := os.WriteFile(out, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, errs = do("plans", "unpack", "--in", out, "--digest", digest, "--dir", dir, "--secrets", "env")
		if code != 1 || !strings.Contains(errs, "plans unpack: "+runner.EnvStateKey) {
			t.Errorf("%s unpack: code %d stderr %q", name, code, errs)
		}
	}
	if ran() {
		t.Error("op ran")
	}
}

// With only the state key in the environment, pack then unpack (after the
// plans are gone) restores .plans in every kind and state mode; unpack with
// another digest refuses (exit 1).
func TestCmdPlans_RoundTrip(t *testing.T) {
	ran := fakeOpOnPath(t)
	plansOnlyKeyEnv(t, "k1:"+strings.Repeat("p", 32))
	for name, dir := range plansTrees(t) {
		digest := writePlansFixture(t, dir)
		want, err := os.ReadFile(filepath.Join(dir, runner.SummaryFile))
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "plans.bin")
		if code, so, errs := do("plans", "pack", "--out", out, "--dir", dir, "--secrets", "env"); code != 0 || so != "" || errs != "" {
			t.Errorf("%s pack: code %d stdout %q stderr %q", name, code, so, errs)
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, ".plans")); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := do("plans", "unpack", "--in", out, "--digest", strings.Repeat("0", 64), "--dir", dir, "--secrets", "env"); code != 1 || !strings.Contains(errs, "plans unpack: plan digest") {
			t.Errorf("%s unpack, wrong digest: code %d stderr %q", name, code, errs)
		}
		if code, so, errs := do("plans", "unpack", "--in", out, "--digest", digest, "--dir", dir, "--secrets", "env"); code != 0 || so != "" || errs != "" {
			t.Errorf("%s unpack: code %d stdout %q stderr %q", name, code, so, errs)
			continue
		}
		got, err := os.ReadFile(filepath.Join(dir, runner.SummaryFile))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s: summary after unpack: %q, %v; want %q", name, got, err, want)
		}
	}
	if ran() {
		t.Error("op ran")
	}
}
