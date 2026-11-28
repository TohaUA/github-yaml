package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/changes"
	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// Stack is one Terraform stack: a repo stack or the org stack.
type Stack = changes.Stack

// RepoStack is the stack of repos/<name>.yaml.
func RepoStack(name string) Stack { return Stack{Kind: "repo", Repo: name} }

// OrgStack is the organization stack.
func OrgStack() Stack { return Stack{Kind: "org"} }

// StackName is the stack's name in summaries: repos/<name> or org.
func StackName(s Stack) string {
	if s.Kind == "org" {
		return "org"
	}
	return "repos/" + s.Repo
}

// Result is the outcome of planning one stack.
type Result struct {
	Summary    string   // the "Plan: …" or "No changes." line
	AdoptClean bool     // Classify found only imports and allowlisted updates
	Offending  []string // resource.attr paths (or "<address> (create)" …)
	Warnings   []string // preflight and plan warnings
	Text       string   // terraform show -no-color output
}

// Stdout and Stderr receive streamed Terraform output (apply, state moves).
var (
	Stdout io.Writer = os.Stdout
	Stderr io.Writer = os.Stderr
)

// now is the clock (tests replace it).
var now = time.Now

// StateOnly is the engine's state-only allowlist: attributes that exist only
// in Terraform state and are never sent to or read from GitHub. Callers pass
// it to Classify.
var StateOnly = []string{"archive_on_destroy", "ignore_vulnerability_alerts_during_read", "downgrade_on_destroy"}

// engine is one prepared run: absolute config dir, extracted tree, caches.
type engine struct {
	cfg     config.Config
	dir     string // absolute cfg.Dir
	root    string // extracted engine tree
	plugins string // TF_PLUGIN_CACHE_DIR
}

// prepare checks the Terraform version and extracts the engine tree.
func prepare(cfg config.Config) (*engine, error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	if err := CheckTerraformVersion(); err != nil {
		return nil, err
	}
	root, err := Extract(EngineVersion)
	if err != nil {
		return nil, err
	}
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	plugins := filepath.Join(cache, "plugins")
	if err := os.MkdirAll(plugins, 0o755); err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	return &engine{cfg: cfg, dir: dir, root: root, plugins: plugins}, nil
}

// childEnv is the environment of every Terraform child for an owner of kind
// ownerKind, with the given TF_DATA_DIR:
//
//   - always: GITHUB_OWNER and GITHUB_ORGANIZATION removed (provider 6.13.0
//     prefers them over the `owner` argument);
//   - org owners (the org stack and an org's repo stacks): GITHUB_TOKEN and
//     GH_TOKEN removed and GH_PATH=/nonexistent, so the provider can only use
//     the org's GitHub App and never falls back to a token or `gh auth token`;
//   - user owners: GITHUB_APP_ID, GITHUB_APP_INSTALLATION_ID and
//     GITHUB_APP_PEM_FILE removed (provider 6.13.0 reads them even without
//     an app_auth block, so a user stack would silently use App auth);
//   - TF_CLI_ARGS, TF_CLI_ARGS_<cmd> and TF_WORKSPACE removed: they would
//     add flags to or retarget the engine's exact argv;
//   - TF_PLUGIN_CACHE_DIR shared by all stacks, TF_DATA_DIR per stack.
func (e *engine) childEnv(dataDir string) []string {
	drop := map[string]bool{
		"GITHUB_OWNER": true, "GITHUB_ORGANIZATION": true,
		"TF_DATA_DIR": true, "TF_PLUGIN_CACHE_DIR": true, "GH_PATH": true,
	}
	if e.cfg.Kind == "org" {
		drop["GITHUB_TOKEN"], drop["GH_TOKEN"] = true, true
	} else {
		drop["GITHUB_APP_ID"], drop["GITHUB_APP_INSTALLATION_ID"], drop["GITHUB_APP_PEM_FILE"] = true, true, true
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] && !tfOverride(k) {
			out = append(out, kv)
		}
	}
	out = append(out, "TF_PLUGIN_CACHE_DIR="+e.plugins, "TF_DATA_DIR="+dataDir)
	if e.cfg.Kind == "org" {
		out = append(out, "GH_PATH=/nonexistent")
	}
	return out
}

// tfOverride reports Terraform-wide environment overrides of argv or
// workspace, dropped for every Terraform child.
func tfOverride(k string) bool {
	return k == "TF_CLI_ARGS" || strings.HasPrefix(k, "TF_CLI_ARGS_") || k == "TF_WORKSPACE"
}

// credentialFreeEnv is the environment without any GitHub credential or
// owner override, for the one Terraform call that is not tied to a stack
// (`terraform version`).
func credentialFreeEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if tfOverride(k) {
			continue
		}
		switch k {
		case "GITHUB_TOKEN", "GH_TOKEN", "GITHUB_OWNER", "GITHUB_ORGANIZATION",
			"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE":
			continue
		}
		out = append(out, kv)
	}
	return out
}

// tf runs terraform -chdir=<chdir> args… with the stack environment.
// stdout goes to out; stderr to errw (both may be the same buffer).
func (e *engine) tf(chdir, dataDir string, out, errw io.Writer, args ...string) error {
	cmd := exec.Command("terraform", append([]string{"-chdir=" + chdir}, args...)...)
	cmd.Env = e.childEnv(dataDir)
	cmd.Stdout, cmd.Stderr = out, errw
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("terraform %s: %w", args[0], err)
	}
	return nil
}

// tfOut runs terraform and returns stdout; stderr is appended to log.
func (e *engine) tfOut(chdir, dataDir string, log io.Writer, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := e.tf(chdir, dataDir, &out, log, args...)
	return out.Bytes(), err
}

func (e *engine) key(s Stack) string {
	p := strings.TrimRight(e.cfg.Backend.KeyPrefix, "/")
	if s.Kind == "org" {
		return p + "/org.tfstate"
	}
	return p + "/repos/" + s.Repo + ".tfstate"
}

func (e *engine) rootDir(s Stack) string {
	if s.Kind == "org" {
		return filepath.Join(e.root, "terraform", "root", "org")
	}
	return filepath.Join(e.root, "terraform", "root", "repo")
}

func (e *engine) dataDir(s Stack) string {
	if s.Kind == "org" {
		return filepath.Join(e.dir, ".terraform-data", "org")
	}
	return filepath.Join(e.dir, ".terraform-data", "repos", s.Repo)
}

// PlanFile is where plan saves a stack's plan, relative to the config dir.
func PlanFile(s Stack) string {
	if s.Kind == "org" {
		return filepath.Join(".plans", "org.tfplan")
	}
	return filepath.Join(".plans", "repos", s.Repo+".tfplan")
}

func (e *engine) planFile(s Stack) string { return filepath.Join(e.dir, PlanFile(s)) }

// initArgs is `init` against the S3 backend at key. Locking (use_lockfile)
// is deliberately not set: it is unverified on the state store (README).
func (e *engine) initArgs(key string) []string {
	b := e.cfg.Backend
	return []string{"init", "-input=false", "-reconfigure",
		"-backend-config=bucket=" + b.Bucket,
		"-backend-config=key=" + key,
		"-backend-config=region=" + b.Region,
		`-backend-config=endpoints={s3="` + b.Endpoint + `"}`,
		"-backend-config=use_path_style=true",
		"-backend-config=skip_region_validation=true",
		"-backend-config=skip_credentials_validation=true",
		"-backend-config=skip_requesting_account_id=true",
		"-backend-config=skip_metadata_api_check=true",
	}
}

func (e *engine) planArgs(s Stack) []string {
	args := []string{"plan", "-input=false", "-out=" + e.planFile(s)}
	if s.Kind == "org" {
		return append(args, "-var", "org="+e.cfg.Owner, "-var", "config_dir="+e.dir)
	}
	return append(args, "-var", "owner="+e.cfg.Owner, "-var", "owner_kind="+e.cfg.Kind,
		"-var", "repo="+s.Repo, "-var", "config_dir="+e.dir)
}

// checkStack refuses a stack the config does not describe.
func checkStack(cfg config.Config, s Stack) error {
	switch s.Kind {
	case "org":
		if cfg.Kind != "org" {
			return fmt.Errorf("runner: %s is a %s; only an organization has an org stack", cfg.Owner, cfg.Kind)
		}
	case "repo":
		if !repoNameRe.MatchString(s.Repo) {
			return fmt.Errorf("runner: invalid repository name %q", s.Repo)
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", s.Repo+".yaml")); err != nil {
			return fmt.Errorf("runner: repos/%s.yaml: %w", s.Repo, err)
		}
	default:
		return fmt.Errorf("runner: unknown stack kind %q", s.Kind)
	}
	return nil
}

var repoNameRe = regexp.MustCompile(`^[-a-zA-Z0-9_.]{1,100}$`)

// validateTree fails on any validate problem that is not a warning.
func validateTree(cfg config.Config) error {
	probs, err := validate.TreeOptions(cfg.Dir, githubyaml.FS, validate.Options{RunningVersion: EngineVersion})
	if err != nil {
		return fmt.Errorf("runner: validate: %w", err)
	}
	var lines []string
	for _, p := range probs {
		if !p.Warning {
			lines = append(lines, p.String())
		}
	}
	if len(lines) > 0 {
		return fmt.Errorf("validate failed; nothing planned:\n%s", strings.Join(lines, "\n"))
	}
	return nil
}

// preflightEnv runs Preflight with a client from the environment
// (GH_TOKEN or GITHUB_TOKEN, GITHUB_API_URL).
func preflightEnv(cfg config.Config, stacks []Stack) ([]string, error) {
	c, err := ghapi.NewFromEnv()
	if err != nil {
		return nil, fmt.Errorf("preflight: %w (a read token is needed for the GitHub checks)", err)
	}
	return Preflight(c, cfg, stacks)
}

// Plan validates the tree, runs the preflight checks, then init + plan for
// one stack into .plans/…tfplan, and classifies the plan. Nothing reaches
// Terraform when validation or preflight fails.
//
// The stack's line in .plans/summary.txt (when plan-all wrote one) is
// rewritten with the outcome, an error included. Any failure leaves no plan
// file for the stack, also when it stops before Terraform.
func Plan(cfg config.Config, s Stack) (Result, error) {
	if err := checkStack(cfg, s); err != nil {
		return Result{}, err
	}
	res, err := plan(cfg, s)
	if err != nil {
		_ = os.Remove(filepath.Join(cfg.Dir, PlanFile(s)))
	}
	if uerr := updateSummary(cfg.Dir, s, summaryEntry(s, res, err)); uerr != nil && err == nil {
		err = fmt.Errorf("%s: %w", SummaryFile, uerr)
	}
	return res, err
}

func plan(cfg config.Config, s Stack) (Result, error) {
	if err := validateTree(cfg); err != nil {
		return Result{}, err
	}
	warns, err := preflightEnv(cfg, []Stack{s})
	if err != nil {
		return Result{}, err
	}
	e, err := prepare(cfg)
	if err != nil {
		return Result{}, err
	}
	var log bytes.Buffer
	res, err := e.planStack(s, &log)
	res.Warnings = append(warns, res.Warnings...)
	return res, wrapStackErr(s, err, &log)
}

// planStack is init, plan, show and classification of one stack. Terraform
// output is collected in log.
func (e *engine) planStack(s Stack, log *bytes.Buffer) (res Result, err error) {
	chdir, dd, pf := e.rootDir(s), e.dataDir(s), e.planFile(s)
	if err := os.MkdirAll(filepath.Dir(pf), 0o755); err != nil {
		return res, err
	}
	_ = os.Remove(pf) // never leave an older plan behind a failed one
	// Fail closed: once plan may have written pf, any error removes it, so
	// apply never finds a plan that was not fully checked.
	defer func() {
		if err != nil {
			_ = os.Remove(pf)
		}
	}()
	if err := e.tf(chdir, dd, log, log, e.initArgs(e.key(s))...); err != nil {
		return res, err
	}
	if err := e.tf(chdir, dd, log, log, e.planArgs(s)...); err != nil {
		return res, err
	}
	text, err := e.tfOut(chdir, dd, log, "show", "-no-color", pf)
	if err != nil {
		return res, err
	}
	res.Text = string(text)
	res.Summary = summaryLine(res.Text)
	js, err := e.tfOut(chdir, dd, log, "show", "-json", pf)
	if err != nil {
		return res, err
	}
	pc, err := parsePlan(js)
	if err != nil {
		return res, fmt.Errorf("terraform show -json: %w", err)
	}
	res.AdoptClean, res.Offending = Classify(js, StateOnly)
	if s.Kind == "repo" {
		res.Warnings = append(res.Warnings, visibilityWarnings(pc, e.cfg.Owner, s.Repo)...)
		if pc.createsRepository() {
			has, err := e.stateHasResources(chdir, dd, log)
			if err != nil {
				return res, err
			}
			if has {
				return res, e.vanished(s)
			}
		}
	}
	return res, nil
}

// VanishedError is a repository that the stack's state holds but GitHub
// does not: the plan creates github_repository.this while the state holds
// managed resources. (A failed plan is never taken for this: provider
// 6.13.0's data.github_repository returns null attributes, not a 404 error,
// for a missing repository.)
type VanishedError struct{ Owner, Repo string }

func (v *VanishedError) Error() string {
	return fmt.Sprintf("vanished: %s/%s exists in state but not on GitHub — investigate; use forget if it was transferred", v.Owner, v.Repo)
}

func (e *engine) vanished(s Stack) error { return &VanishedError{Owner: e.cfg.Owner, Repo: s.Repo} }

// wrapStackErr adds the stack name and Terraform's full output to err.
// Every stack error goes through it, a VanishedError too (errors.As still
// finds it), so no failure loses the Terraform log.
func wrapStackErr(s Stack, err error, log *bytes.Buffer) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w\n%s", StackName(s), err, strings.TrimSpace(log.String()))
}

// stateHasResources pulls the stack's state (`terraform state pull`, same
// env) and reports whether it holds any managed resource. A missing state,
// and one emptied by forget (no resources) or holding only data sources,
// count as empty.
func (e *engine) stateHasResources(chdir, dataDir string, log io.Writer) (bool, error) {
	st, err := e.pullState(chdir, dataDir, log)
	if err != nil || st == nil {
		return false, err
	}
	for _, r := range st.Resources {
		if r.Mode == "managed" {
			return true, nil
		}
	}
	return false, nil
}

// tfState is the part of a state file the engine reads.
type tfState struct {
	Version          int    `json:"version"`
	TerraformVersion string `json:"terraform_version"`
	Serial           int    `json:"serial"`
	Lineage          string `json:"lineage"`
	Resources        []struct {
		Mode      string `json:"mode"`
		Type      string `json:"type"`
		Name      string `json:"name"`
		Module    string `json:"module"`
		Instances []struct {
			Attributes map[string]any `json:"attributes"`
		} `json:"instances"`
	} `json:"resources"`
	raw []byte
}

// repoID is the GitHub repository ID of module.repository's
// github_repository.this in the state, 0 when absent.
func (st *tfState) repoID() int64 {
	for _, r := range st.Resources {
		if r.Mode != "managed" || r.Type != "github_repository" || r.Name != "this" || r.Module != "module.repository" {
			continue
		}
		for _, in := range r.Instances {
			if f, ok := in.Attributes["repo_id"].(float64); ok && f > 0 {
				return int64(f)
			}
		}
	}
	return 0
}

// pullState returns the state at the initialised backend, nil when none.
func (e *engine) pullState(chdir, dataDir string, log io.Writer) (*tfState, error) {
	out, err := e.tfOut(chdir, dataDir, log, "state", "pull")
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var st tfState
	if err := json.Unmarshal(out, &st); err != nil || st.Lineage == "" {
		return nil, errors.New("runner: `terraform state pull` did not return a Terraform state")
	}
	st.raw = out
	return &st, nil
}

// summaryLine is the "Plan: …" or "No changes." line of `terraform show`.
func summaryLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "Plan: ") {
			return l
		}
		if strings.HasPrefix(l, "No changes.") {
			return "No changes."
		}
	}
	return "Changes to outputs only (no Plan: line)."
}

// Apply applies the stack's saved plan and deletes it. It refuses when no
// saved plan exists; it never plans.
func Apply(cfg config.Config, s Stack) error {
	if err := checkStack(cfg, s); err != nil {
		return err
	}
	pf := filepath.Join(cfg.Dir, PlanFile(s))
	if _, err := os.Stat(pf); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: no saved plan at %s; run plan first", StackName(s), PlanFile(s))
		}
		return err
	}
	e, err := prepare(cfg)
	if err != nil {
		return err
	}
	return e.apply(s)
}

func (e *engine) apply(s Stack) error {
	chdir, dd, pf := e.rootDir(s), e.dataDir(s), e.planFile(s)
	if _, err := os.Stat(pf); err != nil {
		return fmt.Errorf("%s: no saved plan at %s; run plan first", StackName(s), PlanFile(s))
	}
	if err := e.tf(chdir, dd, Stdout, Stderr, e.initArgs(e.key(s))...); err != nil {
		return fmt.Errorf("%s: %w", StackName(s), err)
	}
	if err := e.tf(chdir, dd, Stdout, Stderr, "apply", "-input=false", pf); err != nil {
		return fmt.Errorf("%s: %w", StackName(s), err)
	}
	return os.Remove(pf)
}

// requiredVersion is the `required_version` both embedded roots declare.
func requiredVersion() (string, error) {
	re := regexp.MustCompile(`(?m)^\s*required_version\s*=\s*"([^"]+)"`)
	var found string
	for _, f := range []string{"terraform/root/repo/versions.tf", "terraform/root/org/versions.tf"} {
		b, err := fs.ReadFile(githubyaml.FS, f)
		if err != nil {
			return "", fmt.Errorf("runner: %w", err)
		}
		m := re.FindSubmatch(b)
		if m == nil {
			return "", fmt.Errorf("runner: %s has no required_version", f)
		}
		if found != "" && found != string(m[1]) {
			return "", fmt.Errorf("runner: roots disagree on required_version: %q vs %q", found, m[1])
		}
		found = string(m[1])
	}
	return found, nil
}

// CheckTerraformVersion fails unless `terraform version -json` satisfies the
// roots' required_version. Only ">= X.Y[.Z]" constraints are supported, the
// form the roots use.
func CheckTerraformVersion() error {
	constraint, err := requiredVersion()
	if err != nil {
		return err
	}
	minV, ok := strings.CutPrefix(constraint, ">=")
	if !ok {
		return fmt.Errorf("runner: unsupported required_version %q", constraint)
	}
	want, err := parseVersion(strings.TrimSpace(minV))
	if err != nil {
		return fmt.Errorf("runner: required_version %q: %w", constraint, err)
	}
	cmd := exec.Command("terraform", "version", "-json")
	cmd.Env = credentialFreeEnv()
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("runner: terraform version: %w", err)
	}
	var v struct {
		Version string `json:"terraform_version"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return fmt.Errorf("runner: terraform version -json: %w", err)
	}
	have, err := parseVersion(v.Version)
	if err != nil {
		return fmt.Errorf("runner: terraform version %q: %w", v.Version, err)
	}
	for i := range 3 {
		if have[i] != want[i] {
			if have[i] < want[i] {
				return fmt.Errorf("terraform %s does not satisfy the engine's required_version %q", v.Version, constraint)
			}
			return nil
		}
	}
	return nil
}

// parseVersion reads X.Y[.Z][-pre]; a pre-release counts as its release.
func parseVersion(s string) ([3]int, error) {
	var v [3]int
	s, _, _ = strings.Cut(s, "-")
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return v, fmt.Errorf("not a version")
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, fmt.Errorf("not a version")
		}
		v[i] = n
	}
	return v, nil
}
