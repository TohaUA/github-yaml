package docfacts

// Facts the config repo README states, checked against the engine code.
// The README is internal/scaffold/templates/README.md.tmpl; these tests read
// its rendered goldens under internal/scaffold/testdata/ (one per variant),
// which the scaffold golden tests keep equal to the template.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/runner"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// templateVariants are the golden directories, by state mode and scope.
var (
	templateGitVariants = []string{"init_user_git_private", "init_user_git_public"}
	templateS3Variants  = []string{"init_user", "init_org"}
)

// templateREADME returns the rendered README of one golden variant.
func templateREADME(t *testing.T, variant string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "scaffold", "testdata", variant, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// templateSection returns the text under the first heading line equal to
// heading, up to the next heading of the same or a higher level.
func templateSection(t *testing.T, doc, heading string) string {
	t.Helper()
	lines := strings.Split(doc, "\n")
	level := strings.Index(heading, " ")
	for i, l := range lines {
		if l != heading {
			continue
		}
		var out []string
		for _, m := range lines[i+1:] {
			if n := strings.Index(m, " "); n > 0 && n <= level && strings.Trim(m[:n], "#") == "" {
				break
			}
			out = append(out, m)
		}
		return strings.Join(out, "\n")
	}
	t.Fatalf("no heading %q", heading)
	return ""
}

// templateBullet returns the list item that starts with "- **<name>.**",
// up to the next item at the same indentation.
func templateBullet(t *testing.T, sec, name string) string {
	t.Helper()
	start := strings.Index(sec, "- **"+name+".**")
	if start < 0 {
		t.Fatalf("no bullet %q", name)
	}
	rest := sec[start+2:]
	if end := strings.Index(rest, "\n- "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// templateWorkflow returns the engine's plan-and-apply reusable workflow.
func templateWorkflow(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ghyaml-plan-apply.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// templateStep returns one workflow step, from its "- name:" line to the
// next one.
func templateStep(t *testing.T, wf, name string) string {
	t.Helper()
	start := strings.Index(wf, "- name: "+name+"\n")
	if start < 0 {
		t.Fatalf("workflow has no step %q", name)
	}
	rest := wf[start+1:]
	if end := strings.Index(rest, "- name: "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

const templatePassphrase = "abcdefghijklmnopqrstuvwxyz012345" // 32 characters

// The key-id rule the README states must accept and refuse exactly the ids
// runner.ParseStateKey does. A date id such as 2026-12 is refused.
func TestTemplateKeyIDRule(t *testing.T) {
	ids := []string{"a", "k1", "key-2026-12", "2026-12", "-a", "A", "aB", "a_b",
		"a" + strings.Repeat("b", 31), "a" + strings.Repeat("b", 32), ""}
	ruleRe := regexp.MustCompile("`key-id` matches `(\\^[^`]+\\$)`")
	for _, v := range templateGitVariants {
		enc := templateBullet(t, templateSection(t, templateREADME(t, v), "### State in git"), "Encryption")
		if strings.Contains(enc, "1 to 32 of") {
			t.Errorf("%s: Encryption still states the old key-id rule \"1 to 32 of\"", v)
		}
		m := ruleRe.FindStringSubmatch(strings.Join(strings.Fields(enc), " "))
		if m == nil {
			t.Errorf("%s: Encryption states no \"`key-id` matches `^…$`\" rule:\n%s", v, enc)
			continue
		}
		stated := regexp.MustCompile(m[1])
		for _, id := range ids {
			_, err := runner.ParseStateKey(id + ":" + templatePassphrase)
			if got, want := stated.MatchString(id), err == nil; got != want {
				t.Errorf("%s: key id %q: README rule %s says %v, ParseStateKey accepts=%v (%v)", v, id, m[1], got, want, err)
			}
		}
		if !strings.Contains(enc, "a lower-case letter first") {
			t.Errorf("%s: Encryption does not say in words that the id starts with a lower-case letter", v)
		}
	}
}

// ParseStateKey refuses "${" and "%{" in the passphrase; the README says so.
func TestTemplatePassphraseBan(t *testing.T) {
	for _, seq := range []string{"${", "%{"} {
		if _, err := runner.ParseStateKey("k1:" + templatePassphrase + seq); err == nil {
			t.Fatalf("ParseStateKey accepts a passphrase with %q; the README fact is stale", seq)
		}
	}
	if _, err := runner.ParseStateKey("k1:" + templatePassphrase + "$%"); err != nil {
		t.Fatalf("ParseStateKey refuses a passphrase with a bare $ or %%: %v", err)
	}
	for _, v := range templateGitVariants {
		enc := templateBullet(t, templateSection(t, templateREADME(t, v), "### State in git"), "Encryption")
		for _, seq := range []string{"`${`", "`%{`"} {
			if !strings.Contains(enc, seq) {
				t.Errorf("%s: Encryption does not name %s as refused in the passphrase", v, seq)
			}
		}
	}
}

// The apply job uploads the encrypted state only when the scope is not
// public and the repository is not public; the README names both cases.
func TestTemplateArtifactUploadRule(t *testing.T) {
	wf := templateWorkflow(t)
	keep := templateStep(t, wf, "Keep the unpushed state")
	for _, cond := range []string{"inputs.scope != 'public'", "github.event.repository.visibility != 'public'", "name: encrypted-state"} {
		if !strings.Contains(keep, cond) {
			t.Fatalf("workflow step \"Keep the unpushed state\" lacks %q; the README fact is stale", cond)
		}
	}
	after := templateSection(t, templateREADME(t, "init_user_git_private"), "### After exit 75")
	flat := strings.Join(strings.Fields(after), " ")
	if !strings.Contains(flat, "`encrypted-state`") {
		t.Fatalf("init_user_git_private: After exit 75 does not name the artifact encrypted-state")
	}
	if !strings.Contains(flat, "only while this repository is private") {
		t.Errorf("init_user_git_private: After exit 75 does not say the artifact is uploaded only while this repository is private:\n%s", after)
	}
	// Scope public never uploads; its README must not promise an artifact.
	if pub := templateREADME(t, "init_user_git_public"); strings.Contains(pub, "encrypted-state") {
		t.Errorf("init_user_git_public: names the artifact encrypted-state, which scope public never uploads")
	}
}

// The README tells the owner that local plan-all prints the digest (I1) and
// how the CI plan log shows it.
func TestTemplatePlanAllDigest(t *testing.T) {
	batch := modulesRead(t, filepath.Join("..", "runner", "batch.go"))
	// I1 prints `"digest: "+digest`, where digest is built as "sha256:"+hex.
	if !regexp.MustCompile(`Fprint[a-z]*\(stdWriter\{\}, "digest: "\s*\+\s*digest\)`).MatchString(batch) ||
		!regexp.MustCompile(`\bdigest := "sha256:" \+ `).MatchString(batch) {
		t.Errorf("internal/runner/batch.go prints no \"digest: sha256:\" line to stdout; the README's plan-all digest fact needs it (I1)")
	}
	wf := templateWorkflow(t)
	if !strings.Contains(templateStep(t, wf, "Plan"), `echo "changes=$changes class=$class digest=$digest"`) {
		t.Fatalf("the Plan step no longer ends its log with changes=… class=… digest=…; the README fact is stale")
	}
	ci := strings.Join(strings.Fields(templateSection(t, templateREADME(t, "init_user_git_private"), "### CI")), " ")
	for _, want := range []string{
		"`task plan-all -- --classify` prints it locally as `digest: sha256:<hex>`",
		"`changes=<true|false> class=<safe|unsafe> digest=<hex>`",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("init_user_git_private: CI does not state %q", want)
		}
	}
	if strings.Contains(ci, "ends with `# digest: sha256:<hex>`") {
		t.Errorf("init_user_git_private: CI still says the plan log ends with the summary.txt trailer")
	}
	// plan-all prints the retries line just before the digest line.
	if !regexp.MustCompile(`stats := fmt\.Sprintf\("retries: %d, waited: %s"`).MatchString(batch) ||
		!regexp.MustCompile(`Fprintln\(stdWriter\{\}, stats\)\s*\n(\s*//.*\n)*\s*fmt\.Fprintln\(stdWriter\{\}, "digest: "\+digest\)`).MatchString(batch) {
		t.Fatalf("internal/runner/batch.go no longer prints `retries: <n>, waited: <d>` right before `digest: sha256:<hex>`; the README fact is stale")
	}
	if want := "then `retries: <n>, waited: <d>` and `digest: sha256:<hex>`, and ends with"; !strings.Contains(ci, want) {
		t.Errorf("init_user_git_private: CI Plan does not state %q", want)
	}
}

// In git mode the lock runbook never sends the owner to force-unlock (I4);
// in S3 mode it does. Both name the section the lock message cites.
func TestTemplateLockRunbook(t *testing.T) {
	entry := func(t *testing.T, v string) string {
		after := templateSection(t, templateREADME(t, v), "### After exit 75")
		i := strings.Index(after, "- `state locked by another run`")
		if i < 0 {
			t.Fatalf("%s: After exit 75 has no `state locked by another run` entry", v)
		}
		return after[i:]
	}
	for _, v := range templateGitVariants {
		if e := entry(t, v); strings.Contains(e, "force-unlock") {
			t.Errorf("%s: the git-mode lock entry mentions force-unlock:\n%s", v, e)
		}
	}
	for _, v := range templateS3Variants {
		if e := entry(t, v); !strings.Contains(e, "tofu force-unlock <ID>") {
			t.Errorf("%s: the S3 lock entry does not name tofu force-unlock <ID>", v)
		}
	}
	if !strings.Contains((&runner.LockedError{Stack: runner.Stack{Kind: "repo", Repo: "web"}, LockID: "x"}).Error(), `"After exit 75"`) {
		t.Errorf("LockedError no longer names the README section \"After exit 75\"")
	}
}

// Git state finds this repository through origin, so the README creates the
// GitHub repository and pushes it before the first run.
func TestTemplateFirstAdoptionCreatesRepo(t *testing.T) {
	noOrigin := func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("fatal: No such remote 'origin'")
	}
	t.Setenv("GITHUB_REPOSITORY", "")
	t.Setenv(statestore.EnvStateRepo, "")
	self := statestore.SelfRepo(context.Background(), t.TempDir(), noOrigin)
	cfg := config.Config{State: config.State{Mode: config.StateGit}, Repos: config.Repos{Visibility: config.ScopePrivate}}
	if _, err := statestore.LocationFromEnv(cfg, self); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("git state without origin: err = %v; the README fact (origin is required) is stale", err)
	}
	for _, v := range templateGitVariants {
		first := strings.Join(strings.Fields(templateSection(t, templateREADME(t, v), "### First adoption")), " ")
		for _, want := range []string{"gh repo create", "--source . --push", "`origin`"} {
			if !strings.Contains(first, want) {
				t.Errorf("%s: First adoption lacks %q", v, want)
			}
		}
		if strings.Index(first, "gh repo create") > strings.Index(first, "task adopt") {
			t.Errorf("%s: First adoption creates the repository after task adopt", v)
		}
	}
}

// The First adoption push to main starts github-as-code.yml before any CI
// secret exists; its preflight then fails on the empty read PAT, which the
// README says is expected.
func TestTemplateFirstPushCIFails(t *testing.T) {
	for _, v := range templateGitVariants {
		b, err := os.ReadFile(filepath.Join("..", "scaffold", "testdata", v, ".github", "workflows", "github-as-code.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`(?m)^  push:\n    branches: \[main\]$`).Match(b) {
			t.Fatalf("%s: github-as-code.yml no longer runs on push to main; the README fact is stale", v)
		}
	}
	step := templateStep(t, templateWorkflow(t), "Secrets present")
	// The user caller's first checked name is the read PAT, and the kind
	// user path never skips it (the org path does).
	if !regexp.MustCompile(`NEED: GHYAML_READ_TOKEN[ \n]`).MatchString(step) || !strings.Contains(step, `echo "::error::$n is empty"`) ||
		strings.Contains(step, "user:GHYAML_READ_TOKEN") {
		t.Fatalf("the preflight's Secrets present step changed; the README fact is stale:\n%s", step)
	}
	for _, v := range templateGitVariants {
		first := strings.Join(strings.Fields(templateSection(t, templateREADME(t, v), "### First adoption")), " ")
		for _, want := range []string{"starts `github-as-code.yml`", "`GHYAML_READ_TOKEN is empty`", "this is expected"} {
			if !strings.Contains(first, want) {
				t.Errorf("%s: First adoption lacks %q", v, want)
			}
		}
	}
}

// CI applies in the environment apply; GitHub Free has environments only on
// public repositories, which the README tells a private config repo's owner.
func TestTemplateCIEnvironmentPlan(t *testing.T) {
	if !regexp.MustCompile(`(?m)^    environment: .*'apply' \}\}$`).MatchString(templateWorkflow(t)) {
		t.Fatalf("the apply job no longer runs in environment apply; the README fact is stale")
	}
	ci := strings.Join(strings.Fields(templateSection(t, templateREADME(t, "init_user_git_private"), "### CI")), " ")
	if !strings.Contains(ci, "GitHub Free configures environments only for public repositories") {
		t.Errorf("init_user_git_private: CI does not say that GitHub Free has environments only for public repositories")
	}
}
