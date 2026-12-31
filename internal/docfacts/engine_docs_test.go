package docfacts

// Facts the engine docs (README.md, docs/ci.md, docs/upgrading.md and
// docs/releases/) state, checked against the engine code they describe.
// Docs are compared with whitespace collapsed, so a re-wrapped line does not
// break a check.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"

	"gopkg.in/yaml.v3"
)

// engineRead returns the repository file at rel (slash-separated, relative
// to the repository root) as text.
func engineRead(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, strings.Split(rel, "/")...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// engineFlat collapses every run of whitespace to one space.
func engineFlat(s string) string { return strings.Join(strings.Fields(s), " ") }

// engineDoc returns a doc with its whitespace collapsed.
func engineDoc(t *testing.T, rel string) string { return engineFlat(engineRead(t, rel)) }

// engineSection returns the text under the Markdown heading line equal to
// heading, up to the next heading of the same or a higher level, flattened.
func engineSection(t *testing.T, rel, heading string) string {
	t.Helper()
	doc := engineRead(t, rel)
	level := strings.IndexFunc(heading, func(r rune) bool { return r != '#' })
	lines := strings.Split(doc, "\n")
	for i, l := range lines {
		if l != heading {
			continue
		}
		var out []string
		for _, m := range lines[i+1:] {
			if n := strings.IndexFunc(m, func(r rune) bool { return r != '#' }); n > 0 && n <= level && strings.HasPrefix(m[n:], " ") {
				break
			}
			out = append(out, m)
		}
		return engineFlat(strings.Join(out, "\n"))
	}
	t.Fatalf("%s: no heading %q", rel, heading)
	return ""
}

// engineBetween returns the text of s from the first start up to (not
// including) the next end after it.
func engineBetween(t *testing.T, what, s, start, end string) string {
	t.Helper()
	i := strings.Index(s, start)
	if i < 0 {
		t.Fatalf("%s: %q not found", what, start)
	}
	j := strings.Index(s[i:], end)
	if j < 0 {
		t.Fatalf("%s: %q not found after %q", what, end, start)
	}
	return s[i : i+j]
}

// engineFuncBody returns the source of the top-level func whose declaration
// line starts with decl, up to the next top-level func.
func engineFuncBody(t *testing.T, src, decl string) string {
	t.Helper()
	i := strings.Index(src, "\n"+decl)
	if i < 0 {
		t.Fatalf("source: %q not found", decl)
	}
	rest := src[i+1:]
	if j := strings.Index(rest[1:], "\nfunc "); j >= 0 {
		return rest[:j+1]
	}
	return rest
}

// engineKebab turns a cmd function suffix (WatchWorkflows) into its command
// name (watch-workflows).
func engineKebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('-')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// TestEngineDigestDocs: plan-all writes `# digest: sha256:<hex>` as the last
// line of .plans/summary.txt, after `# retries: …`, and prints it on stdout
// as `digest: sha256:<hex>` after the `retries: …` line; the docs say so.
func TestEngineDigestDocs(t *testing.T) {
	digest := engineRead(t, "internal/runner/digest.go")
	if !strings.Contains(digest, `const digestTrailerPrefix = "# digest: "`) {
		t.Fatal(`internal/runner/digest.go: digestTrailerPrefix is no longer "# digest: "; update this test and the docs`)
	}
	batch := engineRead(t, "internal/runner/batch.go")
	retries := strings.Index(batch, `sum.WriteString("# " + stats + "\n")`)
	trailer := strings.Index(batch, `sum.WriteString(digestTrailerPrefix + `)
	if retries < 0 || trailer < 0 || trailer < retries {
		t.Fatalf("internal/runner/batch.go: want the # retries line written before the # digest trailer (indexes %d, %d)", retries, trailer)
	}
	statsOut := strings.Index(batch, "fmt.Fprintln(stdWriter{}, stats)")
	digestOut := regexp.MustCompile(`fmt\.Fprintln\(stdWriter\{\}, "digest: "`).FindStringIndex(batch)
	if statsOut < 0 || digestOut == nil || digestOut[0] < statsOut {
		t.Error(`internal/runner/batch.go: plan-all does not print "digest: sha256:<hex>" on stdout after the retries line, which the docs state`)
	}

	planning, limits := engineDoc(t, "docs/reference/planning.md"), engineDoc(t, "docs/reference/limits.md")
	for _, want := range []string{
		"`# retries: <n>, waited: <d>` and, as its last line, `# digest: sha256:<hex>`",
		"prints `retries: <n>, waited: <d>` and then `digest: sha256:<hex>`",
	} {
		if !strings.Contains(limits, want) {
			t.Errorf("docs/reference/limits.md: missing %q", want)
		}
	}
	if strings.Contains(limits, "`plan-all` ends `.plans/summary.txt` with `# retries: <n>, waited: <d>` and prints") {
		t.Error("docs/reference/limits.md says summary.txt ends with # retries; the digest line comes last")
	}
	ci := engineDoc(t, "docs/ci.md")
	for _, want := range []string{
		"its last line, `# digest: sha256:<hex>`",
		"prints the same value on stdout as `digest: sha256:<hex>`",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("docs/ci.md: missing %q", want)
		}
	}
	// A single-stack plan drops the trailer (updateSummary skips it).
	if !strings.Contains(batch, "case l == \"\", strings.HasPrefix(l, digestTrailerPrefix):") {
		t.Fatal("internal/runner/batch.go: updateSummary no longer drops the digest trailer; update this test and the docs")
	}
	if !strings.Contains(planning, "drops the `# digest` line") {
		t.Error("docs/reference/planning.md: does not say a single plan drops the # digest line from summary.txt")
	}
}

// TestEngineKeyIDRule: docs/reference/state.md states the key-id rule as the regexp
// ParseStateKey uses, and the passphrase ban on "${" and "%{".
func TestEngineKeyIDRule(t *testing.T) {
	enc := engineRead(t, "internal/runner/encryption.go")
	m := regexp.MustCompile("keyIDRe = regexp.MustCompile\\(`([^`]+)`\\)").FindStringSubmatch(enc)
	if m == nil {
		t.Fatal("internal/runner/encryption.go: keyIDRe not found")
	}
	for _, ban := range []string{`strings.Contains(pass, "${")`, `strings.Contains(pass, "%{")`} {
		if !strings.Contains(enc, ban) {
			t.Fatalf("internal/runner/encryption.go: %s not found; update this test and the docs", ban)
		}
	}
	for _, doc := range []string{"docs/reference/state.md", "docs/releases/v0.3.1.md"} {
		text := engineDoc(t, doc)
		if !strings.Contains(text, "`"+m[1]+"`") {
			t.Errorf("%s: the key-id rule `%s` (internal/runner/encryption.go) is not stated", doc, m[1])
		}
		if !strings.Contains(text, "`${`") || !strings.Contains(text, "`%{`") {
			t.Errorf("%s: the passphrase ban on `${` and `%%{` is not stated", doc)
		}
	}
	if strings.Contains(engineDoc(t, "docs/reference/state.md"), "1 to 32 of") {
		t.Error("docs/reference/state.md: states the false key-id rule \"1 to 32 of …\"")
	}
}

// TestEngineGateKeepsPlanOnTokenExpiry: a failed gate deletes the plan,
// except the token-expiry check, which keeps it (terraform.go and batch.go).
func TestEngineGateKeepsPlanOnTokenExpiry(t *testing.T) {
	tf := engineRead(t, "internal/runner/terraform.go")
	if !strings.Contains(tf, `if err != nil || (len(failed) > 0 && failed[0] != "token") {`) {
		t.Fatal("internal/runner/terraform.go: the plan-removal condition changed; update this test and the docs")
	}
	planning := engineDoc(t, "docs/reference/planning.md")
	gates := engineSection(t, "docs/reference/planning.md", "## Gates (`--require`)")
	if !strings.Contains(gates, "The token-expiry check of `no-changes` is the exception: it keeps every plan file and summary line") {
		t.Error("docs/reference/planning.md, Gates: does not say the token-expiry gate keeps the plan")
	}
	if strings.Contains(planning, "so neither `apply` nor `apply-all` applies anything from it; the command exits 1. A token") {
		t.Error("docs/reference/planning.md still says every failed gate deletes the plan")
	}
}

// TestEngineArtifactRule: the encrypted state is uploaded only when neither
// the scope nor the repository is public (ghyaml-plan-apply.yml).
func TestEngineArtifactRule(t *testing.T) {
	wf := engineRead(t, ".github/workflows/ghyaml-plan-apply.yml")
	if !strings.Contains(wf, "steps.push.outcome == 'failure' && inputs.scope != 'public' && github.event.repository.visibility != 'public'") {
		t.Fatal("ghyaml-plan-apply.yml: the upload condition changed; update this test and the docs")
	}
	if !strings.Contains(engineDoc(t, "docs/ci.md"), "except in scope `public` or when the repository is public") {
		t.Error("docs/ci.md, At a glance: the artifact rule omits the public repository case")
	}
	if !strings.Contains(engineDoc(t, "docs/ci.md"), "In scope `public`, or when the repository is public, a failed state push uploads nothing") {
		t.Error("docs/ci.md: the artifact rule omits the public repository case")
	}
}

// TestEngineCheckoutVersion: the version a checkout build reports is Go's
// build-info version (cmd/github-yaml/main.go versionFrom), and a +dirty
// build re-extracts like (devel) (internal/runner/extract.go devVersion).
func TestEngineCheckoutVersion(t *testing.T) {
	main := engineRead(t, "cmd/github-yaml/main.go")
	if !strings.Contains(main, "return bi.Main.Version") {
		t.Fatal("cmd/github-yaml/main.go: versionFrom no longer returns bi.Main.Version; update this test and the docs")
	}
	if !strings.Contains(engineRead(t, "internal/runner/extract.go"), `strings.Contains(v, "+dirty")`) {
		t.Fatal("internal/runner/extract.go: devVersion no longer covers +dirty; update this test and the docs")
	}
	const config, how = "docs/reference/config-repo.md", "docs/explanation/how-it-works.md"
	if strings.Contains(engineDoc(t, config), "v0.0.0-<date>-<sha>") {
		t.Error(config + ": still says a checkout build reports v0.0.0-<date>-<sha>")
	}
	for _, c := range []struct{ doc, want string }{
		{config, "a checkout at a release tag reports that tag"},
		{config, "`v0.3.1-0.<yyyymmddhhmmss>-<12-hex commit>`"},
		{config, "`+dirty`"},
		{how, "a `(devel)` or `+dirty` build re-extracts on every run"},
	} {
		if !strings.Contains(engineDoc(t, c.doc), c.want) {
			t.Errorf("%s: missing %q", c.doc, c.want)
		}
	}
}

// TestEngineOpRunCommands: docs/explanation/how-it-works.md names every command that runs inside
// `op run` (the ones calling inOp, plus watch-workflows, which calls
// runner.EnsureInOp itself).
func TestEngineOpRunCommands(t *testing.T) {
	var names []string
	for _, m := range regexp.MustCompile(`inOp\("([a-z -]+)"`).FindAllStringSubmatch(engineRead(t, "cmd/github-yaml/terraform_cmds.go"), -1) {
		names = append(names, m[1])
	}
	if !strings.Contains(engineFuncBody(t, engineRead(t, "cmd/github-yaml/ci_cmds.go"), "func cmdWatchWorkflows("), "runner.EnsureInOp(") {
		t.Fatal("cmd/github-yaml/ci_cmds.go: watch-workflows no longer calls runner.EnsureInOp; update this test")
	}
	names = append(names, "watch-workflows")
	if len(names) < 10 {
		t.Fatalf("found %d op-run commands, want at least 10: %v", len(names), names)
	}
	para := engineBetween(t, "docs/explanation/how-it-works.md", engineSection(t, "docs/explanation/how-it-works.md", "## Running OpenTofu"), "", "re-executes itself")
	for _, n := range names {
		if !strings.Contains(para, "`"+n+"`") {
			t.Errorf("docs/explanation/how-it-works.md, Running OpenTofu: `%s` runs inside op run but is not listed", n)
		}
	}
}

// TestEngineExitOneCommands: every command that returns exitFindings is
// named in docs/reference/limits.md's list of exit-1 findings.
func TestEngineExitOneCommands(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "cmd", "github-yaml", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	declRe := regexp.MustCompile(`^func cmd([A-Z][A-Za-z]*)\(`)
	// export's findings come from methods of its exporter type.
	methodCmd := map[string]string{"func (x exporter) ": "export"}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		cur := ""
		for _, l := range strings.Split(string(b), "\n") {
			if m := declRe.FindStringSubmatch(l); m != nil {
				cur = engineKebab(m[1])
			} else if strings.HasPrefix(l, "func ") {
				cur = ""
				for p, c := range methodCmd {
					if strings.HasPrefix(l, p) {
						cur = c
					}
				}
			}
			if cur != "" && (strings.Contains(l, "exitFindings") || strings.TrimSpace(l) == "return 1") {
				seen[cur] = true
			}
		}
	}
	var names []string
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) < 8 {
		t.Fatalf("found %d commands returning exitFindings, want at least 8: %v", len(names), names)
	}
	list := engineBetween(t, "docs/reference/limits.md", engineDoc(t, "docs/reference/limits.md"), "1 on findings (", "; 2 on")
	for _, n := range names {
		if !strings.Contains(list, "`"+n) {
			t.Errorf("docs/reference/limits.md, exit codes: `%s` exits 1 on findings but is not in the list", n)
		}
	}
}

// TestEngineLockMessage: docs/reference/limits.md's lock entry tells git mode to wait and
// rerun, and keeps tofu force-unlock for S3 state only.
func TestEngineLockMessage(t *testing.T) {
	bullet := engineBetween(t, "docs/reference/limits.md", engineDoc(t, "docs/reference/limits.md"), "- `state locked by another run`", "In git mode, `state not pushed`")
	for _, want := range []string{
		"In git mode another github-yaml run on this machine holds the lock: wait for it to end and rerun the same command; never remove the lock by hand.",
		"With S3 state, if no other run is active, the owner runs `tofu force-unlock <ID>`",
		`"After exit 75"`,
	} {
		if !strings.Contains(bullet, want) {
			t.Errorf("docs/reference/limits.md, state locked: missing %q", want)
		}
	}
}

// TestEnginePrerequisites: the README's Prerequisites list what a user
// needs beyond tools, each backed by the code or workflow that needs it.
func TestEnginePrerequisites(t *testing.T) {
	if !strings.Contains(engineRead(t, "internal/statestore/store.go"), "(set GITHUB_REPOSITORY or an origin remote)") {
		t.Fatal("internal/statestore/store.go: the state repository no longer falls back to origin; update this test and the docs")
	}
	if !strings.Contains(engineRead(t, ".github/workflows/ghyaml-plan-apply.yml"), "&& 'apply-review' || 'apply' }}") {
		t.Fatal("ghyaml-plan-apply.yml: the apply job no longer uses environment apply; update this test and the docs")
	}
	opexec := engineRead(t, "internal/runner/opexec.go")
	for _, s := range []string{`names = []string{"GITHUB_TOKEN"}`, "names = append(names, EnvStateKey)"} {
		if !strings.Contains(opexec, s) {
			t.Fatalf("internal/runner/opexec.go: requiredEnv no longer has %s; update this test and the docs", s)
		}
	}
	if !strings.Contains(engineRead(t, "internal/runner/statestore.go"), `case r.Visibility == "public", r.Visibility == "" && r.Private != nil && !*r.Private:`) {
		t.Fatal("internal/runner/statestore.go: checkStateRepo no longer refuses a public state repository in every scope; update this test and the docs")
	}
	if !strings.Contains(engineSection(t, "docs/reference/state.md", "## State in git"), "In every scope the state repository must be private") {
		t.Error("docs/reference/state.md, State in git: does not say the state repository must be private in every scope")
	}
	pre := engineSection(t, "README.md", "## Prerequisites")
	for _, want := range []string{
		"`origin`",
		"The state repository must exist and be private",
		"`GITHUB_TOKEN`",
		"`GHYAML_WRITE_TOKEN`",
		"`GHYAML_READ_TOKEN`",
		"`GITHUB_YAML_STATE_KEY`",
		"\"Users with GitHub Free plans can only configure environments for public repositories\"",
		"environment `apply`",
		"`--secrets env`",
	} {
		if !strings.Contains(pre, want) {
			t.Errorf("README.md, Prerequisites: missing %q", want)
		}
	}
}

// TestEngineHelpAndOpHint: where the docs discuss exit codes and op, they
// say -h/--help exits 0 (flag.ErrHelp handled in cmd/github-yaml) and that
// an op that cannot start names --secrets env.
func TestEngineHelpAndOpHint(t *testing.T) {
	cmd := engineRead(t, "cmd/github-yaml/commands.go")
	if !strings.Contains(cmd, "flag.ErrHelp") {
		t.Error("cmd/github-yaml/commands.go: flag.ErrHelp is not handled, but docs/reference/limits.md says -h exits 0")
	}
	if !strings.Contains(engineDoc(t, "docs/reference/limits.md"), "`-h` or `--help`, on its own or after any command, prints the usage on stdout and exits 0") {
		t.Error("docs/reference/limits.md: does not say -h/--help exits 0")
	}
	opexec := engineRead(t, "internal/runner/opexec.go")
	for _, s := range []string{"op run could not start: %v; install the 1Password CLI (op)", "op run failed before github-yaml started", `"pass --secrets env`} {
		if !strings.Contains(opexec, s) {
			t.Errorf("internal/runner/opexec.go: OpRunError no longer says %q, which docs/reference/config-repo.md states", s)
		}
	}
	op := engineSection(t, "docs/reference/config-repo.md", "## 1Password")
	for _, want := range []string{
		"`<command>: runner: op run could not start: <cause>` with the hint to install the 1Password CLI (`op`) or pass `--secrets env`",
		"`op run failed before github-yaml started` with the hint to fix the `op` error printed above it or pass `--secrets env`",
	} {
		if !strings.Contains(op, want) {
			t.Errorf("docs/reference/config-repo.md, 1Password: missing %q", want)
		}
	}
}

// TestEngineReleaseNotesV031: the v0.3.1 notes tell owners which statements
// of their init-written README are false, with the corrected text.
func TestEngineReleaseNotesV031(t *testing.T) {
	notes := engineDoc(t, "docs/releases/v0.3.1.md")
	for _, want := range []string{
		"`upgrade` does not rewrite",
		"1 to 32 of `a-z`, `0-9` and `-`",
		"`digest: sha256:<hex>`",
		"in scope `public` or when the repository is public it uploads nothing",
		"force-unlock",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/releases/v0.3.1.md: missing %q", want)
		}
	}
	// v0.3.0 inOp returned runner.ExitCode(err) for a re-execution and printed
	// nothing itself: op's own stderr and code when op ran, 2 and silence
	// when it could not start.
	flat := strings.Join(strings.Fields(notes), " ")
	for _, want := range []string{
		"when `op` could not start, the command exited 2 with no output",
		"when `op` started and failed before github-yaml ran, it showed only `op`'s own error and exited with `op`'s exit code",
		// Both v0.3.0 CI statements, each with its replacement.
		"In the Plan bullet, replace \"and ends with `# digest: sha256:<hex>`: a hash of what each stack changes",
		"then `retries: <n>, waited: <d>` and `digest: sha256:<hex>`, and ends with `changes=<true|false> class=<safe|unsafe> digest=<hex>`",
		"In the Apply bullet, replace \"prints the same digest locally\" with",
		// init's closing line in scope public.
		"`GITHUB_YAML_STATE_REPO`",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("docs/releases/v0.3.1.md: missing %q", want)
		}
	}
	if strings.Contains(flat, "Before, the command exited 2 with no output.") {
		t.Error("docs/releases/v0.3.1.md: says both op failures exited 2 with no output in v0.3.0")
	}
	if !strings.Contains(engineDoc(t, "docs/upgrading.md"), "## v0.3.0 to v0.3.1") {
		t.Error("docs/upgrading.md: no v0.3.0 to v0.3.1 section")
	}
}

// TestEngineOrgCIDocs: docs/ci.md names every secret ghyaml-plan-apply.yml
// declares and the org CI facts the workflow relies on; the release notes
// say how an org config repo turns CI on.
func TestEngineOrgCIDocs(t *testing.T) {
	wf := engineRead(t, ".github/workflows/ghyaml-plan-apply.yml")
	secrets := engineBetween(t, "workflow_call secrets", wf, "\n    secrets:\n", "\n    outputs:\n")
	names := regexp.MustCompile(`(?m)^      (GHYAML_[A-Z0-9_]+):$`).FindAllStringSubmatch(secrets, -1)
	if len(names) < 9 {
		t.Fatalf("found %d secrets in ghyaml-plan-apply.yml, want 9", len(names))
	}
	ci := engineDoc(t, "docs/ci.md")
	for _, m := range names {
		if !strings.Contains(ci, "`"+m[1]+"`") {
			t.Errorf("docs/ci.md: secret %s not named", m[1])
		}
	}
	for _, want := range []string{"inputs.kind", "create-github-app-token", "organization owner", "`tfstate`", "Contents: read and write", "1 hour"} {
		if !strings.Contains(ci, want) {
			t.Errorf("docs/ci.md: missing %q", want)
		}
	}
	// Organization CI keeps its state in state mode git: no state store key.
	if strings.Contains(ci, "GHYAML_S3_") || strings.Contains(ci, "tflock") {
		t.Error("docs/ci.md names a state store key or lock for organization CI")
	}
	notes := engineDoc(t, "docs/releases/v0.4.0.md")
	for _, want := range []string{"--ci-kind", "ci.runner", "kind: org", "mode: git"} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/releases/v0.4.0.md: missing %q", want)
		}
	}
}

// TestEngineOrgPullRequestOwnerDocs: for an organization, the preflight's
// actor check covers pull requests too (ghyaml-plan-apply.yml "Started by an
// organization owner" skips only the schedule and Dependabot), because the
// collaborator check sees users only: docs/ci.md and the org README say
// both.
func TestEngineOrgPullRequestOwnerDocs(t *testing.T) {
	wf := engineRead(t, ".github/workflows/ghyaml-plan-apply.yml")
	if !strings.Contains(wf, "if: inputs.kind == 'org' && github.event_name != 'schedule' && github.actor != 'dependabot[bot]'") {
		t.Fatal("ghyaml-plan-apply.yml: the preflight org owner check does not cover pull requests")
	}
	ci := engineDoc(t, "docs/ci.md")
	readme := engineFlat(templateREADME(t, "init_org_git_ci"))
	for _, d := range []struct{ name, text string }{{"docs/ci.md", ci}, {"init_org_git_ci README", readme}} {
		for _, want := range []string{
			"Installed GitHub Apps and deploy keys are not users, so this check does not see them",
			"every run but the drift schedule and a Dependabot pull request (a push, a dispatch or a pull request) was started, and re-run, by an organization owner",
		} {
			if !strings.Contains(d.text, want) {
				t.Errorf("%s: missing %q", d.name, want)
			}
		}
	}
}

// TestEngineUpgradingOrgGitTaskfile: docs/upgrading.md "v0.3.2 to v0.4.0"
// lists, per task, every line of the rendered org state-git Taskfile (the
// init_org_git_ci golden, which the scaffold golden test keeps equal to the
// template) that opens the state branch, so an existing Taskfile can be
// fixed by hand: a bullet "- `<task>`: `<line>` ..." per task, the line
// with {{.CLI_ARGS}} written as … (a trailing one dropped).
func TestEngineUpgradingOrgGitTaskfile(t *testing.T) {
	var tf struct {
		Tasks map[string]struct {
			Cmds []string `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal([]byte(engineRead(t, "internal/scaffold/testdata/init_org_git_ci/Taskfile.yml")), &tf); err != nil {
		t.Fatal(err)
	}
	const prefix = "t=$(env -u GITHUB_TOKEN gh auth token) && GITHUB_TOKEN=$t env -u GH_TOKEN "
	const cli = "go tool github-yaml "
	state := map[string]bool{"plan": true, "plan-all": true, "refresh": true, "forget": true, "apply": true, "apply-all": true, "rekey": true, "state": true, "rename": true}
	sec := engineSection(t, "docs/upgrading.md", "## v0.3.2 to v0.4.0")
	if !strings.Contains(sec, "`"+strings.TrimSpace(prefix)+"`") {
		t.Errorf("docs/upgrading.md v0.3.2 to v0.4.0: does not give the prefix %q", prefix)
	}
	n := 0
	for name, task := range tf.Tasks {
		var lines []string
		for _, l := range task.Cmds {
			_, rest, ok := strings.Cut(l, cli)
			if !ok || !state[strings.Fields(rest)[0]] {
				continue
			}
			if !strings.HasPrefix(l, prefix+cli) {
				t.Errorf("Taskfile task %s: %q lacks the prefix", name, l)
			}
			rest = strings.TrimSuffix(strings.TrimSpace(rest), " {{.CLI_ARGS}}")
			lines = append(lines, strings.ReplaceAll(rest, "{{.CLI_ARGS}}", "…"))
		}
		if len(lines) == 0 {
			continue
		}
		n++
		_, after, ok := strings.Cut(sec, "- `"+name+"`: ")
		if !ok {
			t.Errorf("docs/upgrading.md v0.3.2 to v0.4.0: no bullet for task %s (lines %q)", name, lines)
			continue
		}
		if i := strings.Index(after, " - `"); i >= 0 {
			after = after[:i]
		}
		for _, l := range lines {
			if !strings.Contains(after, "`"+l+"`") {
				t.Errorf("docs/upgrading.md v0.3.2 to v0.4.0: task %s bullet lacks `%s`: %q", name, l, after)
			}
		}
	}
	if n < 15 {
		t.Errorf("found %d tasks with a state line in the org git Taskfile, want at least 15", n)
	}
}

// TestEngineUnsafeAutoDocs: ci.unsafe auto is opt-in and changes the gate,
// so docs/ci.md (inputs and gating table), the release notes, the engine
// README's config table and the rendered READMEs of every scope that may
// set it say what it does: apply-skipped never runs for an unsafe plan, a
// merged destructive change applies at once, and scope public refuses it.
func TestEngineUnsafeAutoDocs(t *testing.T) {
	ci := engineDoc(t, "docs/ci.md")
	gating := engineFlat(engineSection(t, "docs/ci.md", "## Gating"))
	for _, want := range []string{"`unsafe`", "--ci-unsafe", "`ci.unsafe: auto`"} {
		if !strings.Contains(ci, want) {
			t.Errorf("docs/ci.md: missing %q", want)
		}
	}
	for _, want := range []string{
		"| push, dispatch without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: auto`, started and re-run by the owner (kind user)",
		"| push without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: auto`, kind user, `github.actor` or `github.triggering_actor` not the owner | as under `hold`",
		"`apply-skipped` never runs for an unsafe plan",
		"a merged destructive change applies immediately",
		"`ci.unsafe: auto` is refused in scope `public`",
	} {
		if !strings.Contains(gating, want) {
			t.Errorf("docs/ci.md Gating: missing %q", want)
		}
	}
	notes := engineDoc(t, "docs/releases/v0.4.0.md")
	for _, want := range []string{"`ci.unsafe`", "--ci-unsafe", "`unsafe`", "applies immediately", "scope `public`"} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/releases/v0.4.0.md: missing %q", want)
		}
	}
	if readme := engineDoc(t, "README.md"); !strings.Contains(readme, "| `ci.unsafe` | no |") {
		t.Error("README.md: the configuration table has no ci.unsafe row")
	}
	// Kind user: only the owner's push applies under auto (the collaborator
	// check cannot see an App or a deploy key); the docs say so.
	for name, doc := range map[string]string{
		"docs/ci.md Gating":            gating,
		"docs/releases/v0.4.0.md":      engineFlat(notes),
		"README.md":                    engineFlat(engineDoc(t, "README.md")),
		"init_user_git_private README": engineFlat(templateREADME(t, "init_user_git_private")),
	} {
		if !strings.Contains(doc, "held as under `hold`") && !strings.Contains(doc, "falls back to `hold`") {
			t.Errorf("%s: does not say a push by anyone but the owner is held under ci.unsafe auto", name)
		}
	}
	for _, golden := range []string{"init_user_git_private", "init_org_git_ci"} {
		readme := engineFlat(templateREADME(t, golden))
		for _, want := range []string{"`ci.unsafe: auto`", "`apply-skipped` never runs", "applies immediately"} {
			if !strings.Contains(readme, want) {
				t.Errorf("%s README: missing %q", golden, want)
			}
		}
	}
	if readme := engineFlat(templateREADME(t, "init_user_git_public")); !strings.Contains(readme, "`ci.unsafe: auto` is refused in scope `public`") {
		t.Error("init_user_git_public README: does not say ci.unsafe auto is refused in scope public")
	}
}

// TestEngineUnsafeAutoScope: ci.unsafe auto applies the plan current at the
// push or dispatch, so it reverts drift the pull request never showed (the
// collaborators and labels resources are authoritative), and a push straight
// to main skips the pull request. Every doc that describes auto says both,
// and names the ruleset as a prerequisite; none calls the pull request
// review the only gate, and the held-plan sentence is scoped to hold.
func TestEngineUnsafeAutoScope(t *testing.T) {
	access := engineRead(t, "terraform/modules/repository/access.tf")
	labels := engineRead(t, "terraform/modules/repository/labels.tf")
	if !strings.Contains(access, `resource "github_repository_collaborators" "this"`) || !strings.Contains(labels, `resource "github_issue_labels" "this"`) {
		t.Fatal("the repository module no longer manages collaborators and labels with the authoritative resources; update the drift example in the docs and this test")
	}
	const (
		drift   = "including drift the pull request did not show"
		ruleset = "a ruleset on main that requires a pull request, with no bypass"
	)
	plain := func(s string) string { return strings.ReplaceAll(engineFlat(s), "`", "") }
	var schema struct {
		Properties struct {
			CI struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"ci"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(engineRead(t, "schema/config.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	row := engineBetween(t, "README.md", engineRead(t, "README.md"), "| `ci.unsafe` | no |", "\n")
	docs := map[string]string{
		"docs/ci.md Gating":            plain(engineSection(t, "docs/ci.md", "## Gating")),
		"README.md ci.unsafe row":      plain(row),
		"docs/releases/v0.4.0.md":      plain(engineRead(t, "docs/releases/v0.4.0.md")),
		"schema ci.unsafe description": plain(schema.Properties.CI.Properties["unsafe"].Description),
		"init_user_git_private README": plain(templateREADME(t, "init_user_git_private")),
		"init_org_git_ci README":       plain(templateREADME(t, "init_org_git_ci")),
	}
	for name, doc := range docs {
		for _, want := range []string{drift, ruleset} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
	}
	for _, rel := range []string{
		"README.md", "docs/ci.md", "docs/releases/v0.4.0.md", "schema/config.schema.json",
		"internal/scaffold/templates/README.md.tmpl",
		"internal/scaffold/templates/github-yaml.yaml.tmpl",
		"internal/scaffold/templates/workflow-github-as-code.yml.tmpl",
	} {
		if s := engineDoc(t, rel); strings.Contains(strings.ReplaceAll(s, "# ", ""), "pull request review is the only gate") {
			t.Errorf("%s: calls the pull request review the only gate; auto also applies drift and anything merged since", rel)
		}
	}
	for _, golden := range []string{"init_user_git_private", "init_org_git_ci"} {
		readme := engineFlat(templateREADME(t, golden))
		all := strings.Count(strings.ToLower(readme), "an unsafe plan is never applied on push")
		scoped := strings.Count(readme, "With the default `ci.unsafe: hold`, an unsafe plan is never applied on push")
		if all == 0 || all != scoped {
			t.Errorf("%s README: %d of %d \"never applied on push\" sentences are scoped to the default ci.unsafe: hold", golden, scoped, all)
		}
	}
	if strings.Contains(engineDoc(t, "docs/ci.md"), "`workflows` permission") {
		t.Error("docs/ci.md: claims pushing a workflow file needs the workflows permission; docs.github.com does not say so for deploy keys or every token kind")
	}
}

// TestEngineRepositoryDeletionDocs: the repository module always sets
// archive_on_destroy (the provider's default deletes), a plan that deletes
// or replaces a repository fails, a deleted repo file fails the git-mode
// plan, and archived: true is the way to retire one. How it works, the
// release notes and the config repo runbook say so, and name the
// organization setting github-yaml cannot manage.
func TestEngineRepositoryDeletionDocs(t *testing.T) {
	mainTF := engineRead(t, "terraform/modules/repository/main.tf")
	if !regexp.MustCompile(`(?m)^  archive_on_destroy = true$`).MatchString(mainTF) {
		t.Fatal("terraform/modules/repository/main.tf: archive_on_destroy is no longer the literal true; update the docs and this test")
	}
	if !strings.Contains(engineRead(t, "internal/runner/gates.go"), "to retire a repository set archived: true") {
		t.Fatal("internal/runner/gates.go: the replace refusal no longer points to archived: true")
	}
	if !strings.Contains(engineRead(t, "internal/runner/orphan.go"), "state exists but repos/%s.yaml is gone; restore the file") {
		t.Fatal("internal/runner/orphan.go: the orphaned-state error changed; update the docs and this test")
	}
	const orgSetting = "Allow members to delete or transfer repositories for this organization"
	sec := engineSection(t, "docs/explanation/how-it-works.md", "## Repositories are archived, never deleted")
	for _, want := range []string{
		"`archive_on_destroy = true`", "default is `false`", "`archived: true`",
		"deletes or replaces a repository", "is gone; restore the file",
		orgSetting, "`members_can_delete_repositories`",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("docs/explanation/how-it-works.md Repositories are archived, never deleted: missing %q", want)
		}
	}
	notes := engineDoc(t, "docs/releases/v0.4.0.md")
	for _, want := range []string{"`archive_on_destroy = true`", "default is `false`", orgSetting} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/releases/v0.4.0.md: missing %q", want)
		}
	}
	for _, golden := range []string{"init_user", "init_org", "init_user_git_private", "init_user_git_public", "init_org_git_ci"} {
		readme := templateREADME(t, golden)
		// templateSection stops at the first "# " comment in a code block.
		archive := engineFlat(engineBetween(t, golden, readme, "### Archive a repository\n", "\n### "))
		wants := []string{"`archive_on_destroy = true`", "deletes or replaces a repository", "does not retire it"}
		if strings.Contains(golden, "git") {
			wants = append(wants, "the next plan fails")
		}
		if strings.Contains(golden, "org") {
			wants = append(wants, orgSetting)
		}
		for _, want := range wants {
			if !strings.Contains(archive, want) {
				t.Errorf("%s README Archive a repository: missing %q", golden, want)
			}
		}
	}
}

// TestEngineUpgradingCallerKeys: docs/upgrading.md "What `upgrade` writes"
// names every github-yaml.yaml key the caller render takes. upgrade passes
// ci.unsafe to the caller (unsafe: auto in its with:), so switching
// ci.unsafe rewrites github-as-code.yml and a hand-added unsafe: line is a
// hand edit; the v0.3.2 to v0.4.0 section says so too.
func TestEngineUpgradingCallerKeys(t *testing.T) {
	src := engineRead(t, "internal/scaffold/upgrade.go")
	tmpl := engineRead(t, "internal/scaffold/templates/workflow-github-as-code.yml.tmpl")
	if !strings.Contains(src, "Unsafe: cfg.CI.Unsafe") || !strings.Contains(tmpl, "unsafe: auto") {
		t.Fatal("upgrade no longer renders ci.unsafe into the caller; update docs/upgrading.md and this test")
	}
	writes := engineFlat(engineSection(t, "docs/upgrading.md", "## What `upgrade` writes"))
	for _, want := range []string{"`ci.runner`", "`repos.visibility`", "`ci.unsafe`", "`unsafe: auto`"} {
		if !strings.Contains(writes, want) {
			t.Errorf("docs/upgrading.md What `upgrade` writes: missing %s", want)
		}
	}
	if sec := engineFlat(engineSection(t, "docs/upgrading.md", "## v0.3.2 to v0.4.0")); !strings.Contains(sec, "`ci.unsafe`") {
		t.Error("docs/upgrading.md v0.3.2 to v0.4.0: does not mention ci.unsafe")
	}
}

// TestEngineAppClientIDDocs: the org Apps are named by their client ID
// (create-github-app-token's client-id input; app-id is deprecated), so
// docs/ci.md, the org README and the release notes say where it is found,
// that the v0.4.0 GHYAML_*_APP_ID secrets are no longer read, and how a
// v0.4.0 org config repository moves over.
func TestEngineAppClientIDDocs(t *testing.T) {
	wf := engineRead(t, ".github/workflows/ghyaml-plan-apply.yml")
	if !strings.Contains(wf, "client-id: ${{ secrets.GHYAML_READ_APP_CLIENT_ID }}") || strings.Contains(wf, "app-id:") {
		t.Fatal("ghyaml-plan-apply.yml no longer mints with client-id; update the docs and this test")
	}
	org := engineFlat(engineSection(t, "docs/ci.md", "## Organizations"))
	readme := engineFlat(templateREADME(t, "init_org_git_ci"))
	notes := engineDoc(t, "docs/releases/v0.4.1.md")
	up := engineFlat(engineSection(t, "docs/upgrading.md", "## v0.4.0 to v0.4.1"))
	for name, doc := range map[string]string{"docs/ci.md Organizations": org, "init_org_git_ci README": readme, "docs/releases/v0.4.1.md": notes, "docs/upgrading.md v0.4.0 to v0.4.1": up} {
		for _, want := range []string{"`GHYAML_READ_APP_CLIENT_ID`", "`GHYAML_WRITE_APP_CLIENT_ID`", "Client ID"} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
	}
	for name, doc := range map[string]string{"docs/ci.md Organizations": org, "docs/releases/v0.4.1.md": notes, "docs/upgrading.md v0.4.0 to v0.4.1": up} {
		for _, want := range []string{"`client-id`", "`GHYAML_READ_APP_ID`", "`GITHUB_APP_ID`"} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
	}
	if !strings.Contains(up, "go tool github-yaml upgrade") {
		t.Error("docs/upgrading.md v0.4.0 to v0.4.1: does not say to run upgrade")
	}
}

// TestEngineApplyReviewReviewerDocs: in a public config repository the
// preflight of ghyaml-plan-apply.yml and ghyaml-rotate.yml fails when the
// environment apply-review is missing, has no required reviewer, or cannot
// be read (step "apply-review has a required reviewer"). docs/ci.md, the
// v0.4.2 upgrade note and the public config repo README quote its errors;
// each quote must be what both workflows print.
func TestEngineApplyReviewReviewerDocs(t *testing.T) {
	quotes := []string{
		"this repository is public and has no environment apply-review",
		"the environment apply-review has no required reviewer",
		"cannot read the environment apply-review with GHYAML_READ_TOKEN",
	}
	for _, wf := range []string{".github/workflows/ghyaml-plan-apply.yml", ".github/workflows/ghyaml-rotate.yml"} {
		src := engineRead(t, wf)
		if !strings.Contains(src, "- name: apply-review has a required reviewer") {
			t.Errorf("%s: no step apply-review has a required reviewer", wf)
		}
		for _, q := range quotes {
			if !strings.Contains(src, "::error::"+q) {
				t.Errorf("%s: no ::error:: line starting %q", wf, q)
			}
		}
	}
	docs := []struct{ name, text string }{
		{"docs/ci.md", engineDoc(t, "docs/ci.md")},
		{"docs/upgrading.md v0.4.1 to v0.4.2", engineSection(t, "docs/upgrading.md", "## v0.4.1 to v0.4.2")},
		{"init_user_git_public README", engineFlat(templateREADME(t, "init_user_git_public"))},
	}
	for _, d := range docs {
		for _, q := range quotes {
			if !strings.Contains(d.text, q) {
				t.Errorf("%s: missing %q", d.name, q)
			}
		}
	}
	// A private config repository is not checked, and its README does not
	// say it is.
	if strings.Contains(templateREADME(t, "init_user_git_private"), "has no required reviewer") {
		t.Error("init_user_git_private README: describes the apply-review reviewer check")
	}
}

// engineCallSecrets returns the names under on.workflow_call.secrets of the
// engine workflow rel, sorted.
func engineCallSecrets(t *testing.T, rel string) []string {
	t.Helper()
	var wf struct {
		On struct {
			WorkflowCall struct {
				Secrets map[string]any `yaml:"secrets"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(engineRead(t, rel)), &wf); err != nil {
		t.Fatal(err)
	}
	var names []string
	for n := range wf.On.WorkflowCall.Secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// TestEngineAdoptRotateOrgDocs: since v0.5.0 ghyaml-adopt.yml and
// ghyaml-rotate.yml serve kind org too. docs/ci.md names every secret they
// declare, no longer calls them kind user only or says an organization has
// no such caller, and describes the approved adopt pull request (the owner
// check, docs/ci.md#adopt), rotate's dispatch-on-main rule and the
// public-scope baseline push, each backed by the workflow that does it.
func TestEngineAdoptRotateOrgDocs(t *testing.T) {
	adopt := engineRead(t, ".github/workflows/ghyaml-adopt.yml")
	rotate := engineRead(t, ".github/workflows/ghyaml-rotate.yml")
	plan := engineRead(t, ".github/workflows/ghyaml-plan-apply.yml")
	for _, c := range []struct{ name, src, want string }{
		{"ghyaml-rotate.yml", rotate, "::error::rotate runs only from a workflow_dispatch on main"},
		{"ghyaml-adopt.yml", adopt, "go tool github-yaml state push --baseline-only"},
		{"ghyaml-adopt.yml", adopt, "Approve workflows to run"},
		{"ghyaml-adopt.yml", adopt, "Approve it only if its diff touches nothing but repos/*.yaml (and, outside scope public, unsupported.txt)."},
		{"ghyaml-plan-apply.yml", plan, `[ "$ACTOR" = 'github-actions[bot]' ]`},
		{"ghyaml-plan-apply.yml", plan, "case $HEAD_REF in adopt/?*) bot=true ;; esac"},
	} {
		if !strings.Contains(c.src, c.want) {
			t.Fatalf("%s: no longer contains %q; update the docs and this test", c.name, c.want)
		}
	}
	ci := engineDoc(t, "docs/ci.md")
	for _, rel := range []string{".github/workflows/ghyaml-adopt.yml", ".github/workflows/ghyaml-rotate.yml"} {
		names := engineCallSecrets(t, rel)
		if len(names) < 6 {
			t.Fatalf("%s: found %d workflow_call secrets, want at least 6: %v", rel, len(names), names)
		}
		for _, n := range names {
			if !strings.Contains(ci, "`"+n+"`") {
				t.Errorf("docs/ci.md: secret %s of %s not named", n, rel)
			}
		}
	}
	for _, stale := range []string{"kind user only", "There is no `rotate-state-key.yml` or `adopt.yml` for an"} {
		if strings.Contains(ci, stale) {
			t.Errorf("docs/ci.md: still says %q", stale)
		}
	}
	for _, want := range []string{
		"Approve workflows to run",
		"github-actions[bot]",
		"adopt/",
		"rotate runs only from a workflow_dispatch on main",
		"state push --baseline-only",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("docs/ci.md: missing %q", want)
		}
	}
}

// TestEngineAdoptPublicDocs: in scope public adopt.yml commits the
// unsupported baseline in the state clone (export --no-push) and pushes it
// with the read PAT (Push the baseline), so docs/ci.md says
// that the read PAT needs Contents read and write on the state repository
// there, and name export --no-push.
func TestEngineAdoptPublicDocs(t *testing.T) {
	adopt := engineRead(t, ".github/workflows/ghyaml-adopt.yml")
	push := engineBetween(t, "ghyaml-adopt.yml", adopt, "- name: Push the baseline", "- name: Upload the adopted files")
	if !strings.Contains(adopt, `go tool github-yaml export --repo "$n" --no-push`) ||
		!strings.Contains(push, "secrets.GHYAML_READ_TOKEN") {
		t.Fatal("ghyaml-adopt.yml: export no longer passes --no-push, or Push the baseline no longer uses the read PAT; update the docs and this test")
	}
	const want = "the read PAT's selection must include the state repository with Contents read and write"
	doc := engineDoc(t, "docs/ci.md")
	for _, w := range []string{want, "`export --no-push`"} {
		if !strings.Contains(doc, w) {
			t.Errorf("docs/ci.md: missing %q", w)
		}
	}
}

// TestEngineReleaseNotesV050: the v0.5.0 notes say what this release adds
// for organizations and public scope, its new flags and its behaviour
// changes; docs/upgrading.md has the v0.4.3 to v0.5.0 section.
func TestEngineReleaseNotesV050(t *testing.T) {
	notes := engineDoc(t, "docs/releases/v0.5.0.md")
	for _, want := range []string{
		"kind: org", "adopt.yml", "rotate-state-key.yml", "--no-push",
		"--baseline-only", "--log", "workflow_dispatch on main", "Approve workflows to run",
		// docs/ci.md#adopt: which adopt diff to approve, as the PR body says.
		"whose diff touches nothing but `repos/*.yaml` (and, outside scope `public`, `unsupported.txt`)",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/releases/v0.5.0.md: missing %q", want)
		}
	}
	if !strings.Contains(engineRead(t, "docs/upgrading.md"), "\n## v0.4.3 to v0.5.0\n") {
		t.Error("docs/upgrading.md: no v0.4.3 to v0.5.0 section")
	}
}

// TestEngineUntaintDocs: untaint is in the release notes, the upgrade
// section (upgrade does not add the task to an existing Taskfile), the
// README's command table and docs/reference/planning.md, and the tainted-replace refusal in gates.go points to it.
func TestEngineUntaintDocs(t *testing.T) {
	if !strings.Contains(engineRead(t, "internal/runner/gates.go"), "then run github-yaml untaint --repo %s") {
		t.Fatal("internal/runner/gates.go: the tainted-replace refusal no longer points to untaint; update the docs and this test")
	}
	notes := engineFlat(engineDoc(t, "docs/releases/v0.5.0.md"))
	for _, want := range []string{"`untaint --repo R`", "fine-grained PAT limited to selected repositories", "clearing the taint is a manual owner action"} {
		if !strings.Contains(notes, want) {
			t.Errorf("docs/releases/v0.5.0.md: missing %q", want)
		}
	}
	up := engineFlat(engineSection(t, "docs/upgrading.md", "## v0.4.3 to v0.5.0"))
	for _, want := range []string{"`go tool github-yaml untaint --repo R`", "`upgrade` does not add"} {
		if !strings.Contains(up, want) {
			t.Errorf("docs/upgrading.md v0.4.3 to v0.5.0: missing %q", want)
		}
	}
	if !strings.Contains(engineFlat(engineDoc(t, "README.md")), "| `untaint --repo R` |") {
		t.Error("README.md: the command table has no untaint row")
	}
	planning := engineFlat(engineDoc(t, "docs/reference/planning.md"))
	for _, want := range []string{"**A create that failed part-way.**", "`tofu untaint module.repository.github_repository.this`"} {
		if !strings.Contains(planning, want) {
			t.Errorf("docs/reference/planning.md: missing %q", want)
		}
	}
}

// TestEngineUpgradingV050ProviderDeprecations: v0.5.0 moves Dependabot
// alerts and Pages to their own resources and removes features.downloads.
// The upgrade note says what upgrade deletes, that the first plan imports
// only (naming both new addresses), that the imports of a self repository
// are held and fail the drift run, and that Pages needs a token permission;
// the docs/ci.md and scaffold token tables carry the Pages row, and
// docs/reference/plan-output.md lists the classify reason alerts-disabled.
func TestEngineUpgradingV050ProviderDeprecations(t *testing.T) {
	up := engineSection(t, "docs/upgrading.md", "## v0.4.3 to v0.5.0")
	for _, want := range []string{
		"`features.downloads`",
		"imports only",
		"`module.repository.github_repository_vulnerability_alerts.this[0]`",
		"`module.repository.github_repository_pages.this[0]`",
		"`unsafe(self)`",
		"`--require no-changes`",
		"`unsafe(alerts-disabled)`",
	} {
		if !strings.Contains(up, want) {
			t.Errorf("docs/upgrading.md v0.4.3 to v0.5.0: missing %s", want)
		}
	}
	if !regexp.MustCompile(`Pages[^.]{0,80}GHYAML_READ_TOKEN`).MatchString(up) {
		t.Error("docs/upgrading.md v0.4.3 to v0.5.0: does not name the Pages permission of GHYAML_READ_TOKEN")
	}
	if !strings.Contains(engineSection(t, "docs/upgrading.md", "## Proof before release"), "`features.downloads`") {
		t.Error("docs/upgrading.md Proof before release: no v0.5.0 fixture exception for features.downloads")
	}
	const row = "| Pages | read (only when a repository sets pages) | read and write (only when a repository sets pages) | GitHub Pages sites |"
	docs := map[string]string{
		"docs/ci.md":                   engineRead(t, "docs/ci.md") + engineSection(t, "docs/reference/plan-output.md", "## Reasons"),
		"init_user_git_private README": templateREADME(t, "init_user_git_private"),
		"init_user_git_public README":  templateREADME(t, "init_user_git_public"),
	}
	for name, doc := range docs {
		if !strings.Contains(doc, "\n"+row+"\n") {
			t.Errorf("%s: the token table has no row %q", name, row)
		}
		if !strings.Contains(doc, "alerts-disabled") {
			t.Errorf("%s: the classify reasons omit alerts-disabled", name)
		}
	}
	if strings.Contains(engineBetween(t, "docs/reference/export.md", engineDoc(t, "docs/reference/export.md"), "Archived repositories omit", "which the provider"), "features.downloads") {
		t.Error("docs/reference/export.md: archived repositories still omit features.downloads, which no longer exists")
	}
}

// TestEngineUpgradingV050CompatNote: v0.5.0 regenerated every compat
// fixture's expected.json, so the Proof note says what changed in them
// rather than that they did not change.
func TestEngineUpgradingV050CompatNote(t *testing.T) {
	proof := engineSection(t, "docs/upgrading.md", "## Proof before release")
	if strings.Contains(proof, "`expected.json` did not change for it") {
		t.Error("docs/upgrading.md Proof before release: says the v0.5.0 compat expected.json did not change")
	}
	for _, v := range []string{"v0.1.0", "v0.2.0", "v0.3.0", "v0.4.0"} {
		if !strings.Contains(engineRead(t, "compat/"+v+"/expected.json"), "module.repository.github_repository_vulnerability_alerts.this[0]") {
			t.Fatalf("compat/%s/expected.json: no alerts resource; this test's premise is stale", v)
		}
	}
	for _, want := range []string{"`has_downloads` null", "`vulnerability_alerts` false", "the mock provider's value",
		"`module.repository.github_repository_vulnerability_alerts.this[0]`"} {
		if !strings.Contains(proof, want) {
			t.Errorf("docs/upgrading.md Proof before release: the v0.5.0 compat note lacks %s", want)
		}
	}
}

// TestEngineUpgradingV050AlertsCheckScript runs the pre-upgrade alerts
// check of docs/upgrading.md against a fake gh: 204 is on, 404 is off, an
// archived repository is skipped, and any other error stops the script
// with the error instead of reading as off.
func TestEngineUpgradingV050AlertsCheckScript(t *testing.T) {
	up := engineRead(t, "docs/upgrading.md")
	_, rest, ok := strings.Cut(up, "\n## v0.4.3 to v0.5.0\n")
	if !ok {
		t.Fatal("docs/upgrading.md: no v0.4.3 to v0.5.0 section")
	}
	_, rest, ok = strings.Cut(rest, "Check before upgrading")
	if !ok {
		t.Fatal("docs/upgrading.md v0.4.3 to v0.5.0: no alerts check")
	}
	_, rest, ok = strings.Cut(rest, "```sh\n")
	block, _, ok2 := strings.Cut(rest, "```")
	if !ok || !ok2 {
		t.Fatal("docs/upgrading.md v0.4.3 to v0.5.0: the alerts check has no sh block")
	}
	script := strings.ReplaceAll(block, "<owner>", "o")
	bin := t.TempDir()
	fake := `#!/bin/sh
for a; do case $a in repos/*) p=$a ;; esac; done
case $p in
  repos/o/*/vulnerability-alerts)
    r=${p#repos/o/}; r=${r%/vulnerability-alerts}
    case $r in
      on) exit 0 ;;
      off) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
      *) echo "gh: Resource not accessible by personal access token (HTTP 403)" >&2; exit 1 ;;
    esac ;;
  repos/o/arch) echo true ;;
  repos/o/*) echo false ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(repos ...string) (string, string, error) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "repos"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, r := range repos {
			if err := os.WriteFile(filepath.Join(dir, "repos", r+".yaml"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		var out, errb strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		return out.String(), errb.String(), err
	}
	out, stderr, err := run("arch", "off", "on")
	if err != nil || out != "arch archived, skipped\noff off\non on\n" {
		t.Errorf("on/off/archived: err %v, stdout %q, stderr %q", err, out, stderr)
	}
	out, stderr, err = run("denied")
	if err == nil || strings.Contains(out, "off") || !strings.Contains(stderr, "HTTP 403") {
		t.Errorf("a 403 must stop the script with the error, not read as off: err %v, stdout %q, stderr %q", err, out, stderr)
	}
}
