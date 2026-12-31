package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/apistep"
	"github.com/TohaUA/github-yaml/internal/changes"
	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
	"github.com/TohaUA/github-yaml/internal/repofile"
	"github.com/TohaUA/github-yaml/internal/statestore"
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
	Text       string   // tofu show -no-color output

	// VisibilityChanges is `visibility of <owner>/<repo> changes from <a> to
	// <b>` for a planned visibility change of an existing repository (a
	// warning). It names the repository, so --log summary prints only the
	// visibility-change token and a stack count for it.
	VisibilityChanges []string

	// Unmanaged is the root's `unmanaged` output (`<section>[<key>]`, sorted)
	// minus the keys the plan deletes: live objects the YAML does not declare.
	Unmanaged []string
	// CreatesRepo: the plan creates module.repository.github_repository.this.
	CreatesRepo bool
	// Changes is `<address> (<action>)` for every resource change that is not
	// a no-op or read, and `<address> (import)` for every import (planChanges);
	// output changes never count.
	Changes []string
	// APIChanges is `community.<key>` for every write the API step planned
	// (APIFile); the gates count them, and they never carry a value.
	APIChanges []string
	// Safe and Unsafe are ClassifyStack of the plan and its API diff, set
	// only with Options.Classify: Unsafe holds the reasons (fixed tokens),
	// empty when Safe. The summary then ends in ` class=safe` or
	// ` class=unsafe(<reasons, comma-joined>)`.
	Safe   bool
	Unsafe []string
	// ChangeLines are the stack's lines of ChangesFile (changeLines): one
	// per resource change that is not a no-op and per API write, sorted.
	ChangeLines []string

	// stateBlob is the git blob ID of the stack's state file when it was
	// planned ("" for none); git mode only (StateBlobsFile).
	stateBlob string
	// hiddenBypass are the addresses of the rulesets kept in the plan whose
	// bypass actors this token cannot read (excludeUnreadableBypass);
	// --classify never calls their update safe while the ruleset is
	// active (classifyStack).
	hiddenBypass []string
}

// Stdout and Stderr receive streamed OpenTofu output (apply, state moves).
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

// engine is one prepared run: absolute config dir, extracted tree, caches,
// and the invocation's options, client, budget and gates.
type engine struct {
	cfg     config.Config
	dir     string // absolute cfg.Dir
	root    string // extracted engine tree
	plugins string // TF_PLUGIN_CACHE_DIR

	opt    Options
	gh     *ghapi.Client // nil for Apply, ApplyAll, Rename, Forget
	budget *ghapi.Budget
	ghGate *ghapi.Gate // gh's gate; nil without gh
	tfGate *ghapi.Gate // held by every job before a terraform plan or apply; never nil

	store stateStore // git mode: the state clone; nil in s3 mode

	apiGH *ghapi.Client // the API step's writer (apiClient); built on first use
	depGH dependabotGH  // the Dependabot step's own client (dependabotClient)

	// encryption is the TF_ENCRYPTION every OpenTofu child gets (nil: none)
	// and keyID the id of its key (stateEncryption).
	encryption []byte
	keyID      string

	// self is selfRepos, read once by prepare when opt.Classify is set.
	self []string

	// meters holds each planned stack's *meter (phases.go).
	meters sync.Map
}

// prepare reads the state key (stateEncryption: required in state mode
// git), checks the OpenTofu version, extracts the engine tree and, in
// state mode git, opens the state clone (openStore: the state repository is
// checked on GitHub before anything is cloned). gh is
// the invocation's client (nil when the command reads nothing from GitHub)
// and budget the one budget its gates charge. With gh, ghGate is gh's gate;
// tfGate is that same gate for a user (the provider and the CLI share one
// PAT) and a separate gate on budget for an org (the App installation and the
// owner's token have separate quotas). Without gh, tfGate is a new gate.
func prepare(cfg config.Config, opt Options, gh *ghapi.Client, budget *ghapi.Budget) (*engine, error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	// The key comes first: a missing or malformed key fails before any
	// OpenTofu call or clone.
	enc, keyID, err := stateEncryption(cfg)
	if err != nil {
		return nil, err
	}
	if err := CheckTofuVersion(); err != nil {
		return nil, err
	}
	root, err := Extract(EngineVersion, cfg.StateMode())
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
	if budget == nil {
		budget = ghapi.NewBudget(opt.RetryBudget)
	}
	e := &engine{cfg: cfg, dir: dir, root: root, plugins: plugins, opt: opt, gh: gh, budget: budget,
		encryption: enc, keyID: keyID}
	if cfg.StateMode() == config.StateGit {
		st, err := openStore(opt.ctx(), cfg, dir, gh)
		if err != nil {
			return nil, err
		}
		e.store = st
	}
	if opt.Classify {
		e.self = selfRepos(opt.ctx(), cfg, dir)
	}
	if gh != nil {
		e.ghGate = gh.Gate()
	}
	if gh != nil && cfg.Kind == "user" {
		e.tfGate = e.ghGate
	} else {
		e.tfGate = ghapi.NewGate(budget, clockNow, clockSleep, logf)
	}
	return e, nil
}

// childEnv is the environment of every OpenTofu child for an owner of kind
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
//   - GITHUB_LEGACY_CLIENT removed (the roots pin legacy_client = true);
//   - TF_LOG, TF_LOG_CORE, TF_LOG_PATH and TF_LOG_PROVIDER replaced by
//     TF_LOG_PROVIDER=WARN, so the legacy client's own rate-limit waits reach
//     stderr (providerWarnWriter forwards them); show -json stdout stays clean;
//   - TF_PLUGIN_CACHE_DIR shared by all stacks, TF_DATA_DIR per stack;
//   - TF_ENCRYPTION, GITHUB_YAML_STATE_KEY and GITHUB_YAML_STATE_KEY_NEXT
//     removed; TF_ENCRYPTION is then the engine's own (e.encryption) when it
//     has one: always in state mode git, in s3 mode when the key is set.
func (e *engine) childEnv(dataDir string) []string {
	drop := map[string]bool{
		"GITHUB_OWNER": true, "GITHUB_ORGANIZATION": true,
		"TF_DATA_DIR": true, "TF_PLUGIN_CACHE_DIR": true, "GH_PATH": true,
		"GITHUB_LEGACY_CLIENT": true, EnvDependabotToken: true,
		"TF_LOG": true, "TF_LOG_CORE": true, "TF_LOG_PATH": true, "TF_LOG_PROVIDER": true,
	}
	if e.cfg.Kind == "org" {
		drop["GITHUB_TOKEN"], drop["GH_TOKEN"] = true, true
	} else {
		drop["GITHUB_APP_ID"], drop["GITHUB_APP_INSTALLATION_ID"], drop["GITHUB_APP_PEM_FILE"] = true, true, true
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] && !tfOverride(k) && !encryptionEnv(k) {
			out = append(out, kv)
		}
	}
	out = append(out, "TF_PLUGIN_CACHE_DIR="+e.plugins, "TF_DATA_DIR="+dataDir, "TF_LOG_PROVIDER=WARN")
	if e.encryption != nil {
		out = append(out, "TF_ENCRYPTION="+string(e.encryption))
	}
	if e.cfg.Kind == "org" {
		out = append(out, "GH_PATH=/nonexistent")
	}
	return out
}

// tfOverride reports TF_* environment overrides of argv or workspace
// (OpenTofu reads the same names), dropped for every OpenTofu child.
func tfOverride(k string) bool {
	return k == "TF_CLI_ARGS" || strings.HasPrefix(k, "TF_CLI_ARGS_") || k == "TF_WORKSPACE"
}

// credentialFreeEnv is the environment without any GitHub credential,
// owner override or state key (encryptionEnv), for the one OpenTofu call
// that is not tied to a stack (`tofu version`).
func credentialFreeEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if tfOverride(k) || encryptionEnv(k) {
			continue
		}
		switch k {
		case "GITHUB_TOKEN", "GH_TOKEN", "GITHUB_OWNER", "GITHUB_ORGANIZATION",
			"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE", EnvDependabotToken:
			continue
		}
		out = append(out, kv)
	}
	return out
}

// tf runs tofu -chdir=<chdir> args… with the stack environment.
// stdout goes to out; stderr to errw (both may be the same buffer).
func (e *engine) tf(chdir, dataDir string, out, errw io.Writer, args ...string) error {
	_, err := e.tfCall("", chdir, dataDir, out, errw, args...)
	return err
}

// tfCall runs one tofu child for the stack named stack ("" for a state
// move). stdout goes to out and stderr, through a providerWarnWriter, to errw;
// both are also captured and returned, so retryStack sees this call's own
// output. While the child runs, a heartbeat is logged every heartbeatEvery.
func (e *engine) tfCall(stack, chdir, dataDir string, out, errw io.Writer, args ...string) (string, error) {
	return e.tfCallIn(stack, chdir, dataDir, nil, out, errw, args...)
}

// tfCallIn is tfCall with in as the child's stdin (nil: none), for
// `state push -`: the state then never touches a file.
func (e *engine) tfCallIn(stack, chdir, dataDir string, in io.Reader, out, errw io.Writer, args ...string) (string, error) {
	if out == nil {
		out = io.Discard
	}
	if errw == nil {
		errw = io.Discard
	}
	c := &callOut{}
	pw := &providerWarnWriter{w: sink{c, errw}, stack: stack}
	cmd := exec.Command(tofuBin, append([]string{"-chdir=" + chdir}, args...)...)
	cmd.Env = e.childEnv(dataDir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, sink{c, out}, pw
	if stack != "" {
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() { defer close(done); heartbeat(stack, args[0], stop) }()
		defer func() { close(stop); <-done }()
	}
	err := cmd.Run()
	_ = pw.Close()
	if err != nil {
		return c.String(), fmt.Errorf("tofu %s: %w", args[0], err)
	}
	return c.String(), nil
}

// tfOut runs tofu and returns stdout; stderr is appended to log.
func (e *engine) tfOut(chdir, dataDir string, log io.Writer, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := e.tf(chdir, dataDir, &out, log, args...)
	return out.Bytes(), err
}

// key is the stack's state key: org.tfstate or repos/<repo>.tfstate, under
// backend.key_prefix in s3 mode. In git mode it is relative to the state
// path in the clone.
func (e *engine) key(s Stack) string {
	k := "repos/" + s.Repo + ".tfstate"
	if s.Kind == "org" {
		k = "org.tfstate"
	}
	if e.cfg.StateMode() == config.StateGit {
		return k
	}
	return strings.TrimRight(e.cfg.Backend.KeyPrefix, "/") + "/" + k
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

// NoChangesFile is the record, next to a stack's saved plan, that the plan
// file's `tofu show` said "No changes.": it holds that file's SHA-256, hex.
// apply-all skips a stack (no init, no show) while its plan file still has
// that hash; any other plan file is read with `tofu show` as before.
func NoChangesFile(s Stack) string { return PlanFile(s) + ".nochanges" }

func (e *engine) noChangesFile(s Stack) string { return filepath.Join(e.dir, NoChangesFile(s)) }

// ImportsFile is where plan writes a stack's import map, resolved from live
// GitHub, relative to the config dir. It lives under the git-ignored .plans/
// and survives plan-all's cleanup: a saved plan re-reads it at apply.
func ImportsFile(s Stack) string {
	if s.Kind == "org" {
		return filepath.Join(".plans", "imports", "org.json")
	}
	return filepath.Join(".plans", "imports", "repos", s.Repo+".json")
}

func (e *engine) importsFile(s Stack) string { return filepath.Join(e.dir, ImportsFile(s)) }

// initArgs is `init` against the state at key. In git mode that is the local
// backend at the key's file in the state clone. In s3 mode it is the S3
// backend, with the SDK's own retries raised to 10; state locking
// (use_lockfile) is off unless backend.lock: true is set, once the lock probe
// has passed on the state store (docs/reference/limits.md).
func (e *engine) initArgs(key string) []string {
	if e.cfg.StateMode() == config.StateGit {
		return []string{"init", "-input=false", "-reconfigure", "-backend-config=path=" + e.store.File(key)}
	}
	b := e.cfg.Backend
	args := []string{"init", "-input=false", "-reconfigure",
		"-backend-config=bucket=" + b.Bucket,
		"-backend-config=key=" + key,
		"-backend-config=region=" + b.Region,
		`-backend-config=endpoints={s3="` + b.Endpoint + `"}`,
		"-backend-config=use_path_style=true",
		"-backend-config=skip_region_validation=true",
		"-backend-config=skip_credentials_validation=true",
		"-backend-config=skip_requesting_account_id=true",
		"-backend-config=skip_metadata_api_check=true",
		"-backend-config=max_retries=10",
	}
	if b.Lock {
		args = append(args, "-backend-config=use_lockfile=true")
	}
	return args
}

func (e *engine) lockTimeoutArg() string { return "-lock-timeout=" + e.opt.LockTimeout.String() }

func (e *engine) planArgs(s Stack) []string {
	return append([]string{"plan", "-input=false", e.lockTimeoutArg(), "-out=" + e.planFile(s)}, e.planVars(s)...)
}

// planVars are the root variables of a plan (and a refresh-only plan).
func (e *engine) planVars(s Stack) []string {
	if s.Kind == "org" {
		return []string{"-var", "org=" + e.cfg.Owner, "-var", "config_dir=" + e.dir, "-var", "imports_file=" + e.importsFile(s)}
	}
	return []string{"-var", "owner=" + e.cfg.Owner, "-var", "owner_kind=" + e.cfg.Kind,
		"-var", "repo=" + s.Repo, "-var", "config_dir=" + e.dir, "-var", "imports_file=" + e.importsFile(s)}
}

// checkStack refuses a stack the config does not describe.
func checkStack(cfg config.Config, s Stack) error {
	switch s.Kind {
	case "org":
		if cfg.Kind != "org" {
			return fmt.Errorf("runner: %s is a %s; only an organization has an org stack", cfg.Owner, cfg.Kind)
		}
	case "repo":
		if err := config.ValidRepoName(s.Repo); err != nil {
			return fmt.Errorf("runner: %w", err)
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", s.Repo+".yaml")); err != nil {
			return fmt.Errorf("runner: repos/%s.yaml: %w", s.Repo, err)
		}
	default:
		return fmt.Errorf("runner: unknown stack kind %q", s.Kind)
	}
	return nil
}

// validateTree fails on any validate problem that is not a warning.
func validateTree(cfg config.Config) error {
	probs, err := validate.TreeOptions(cfg.Dir, githubyaml.FS, validate.Options{RunningVersion: EngineVersion, Scope: cfg.Scope()})
	if err != nil {
		return fmt.Errorf("runner: validate: %w", err)
	}
	var failed []validate.Problem
	for _, p := range probs {
		if !p.Warning {
			failed = append(failed, p)
		}
	}
	if len(failed) > 0 {
		return &ValidateError{Problems: failed}
	}
	return nil
}

// ValidateError is a validate failure before any plan: Error is every
// problem in full, one per line after `validate failed; nothing planned:`.
type ValidateError struct {
	Problems []validate.Problem
}

func (e *ValidateError) Error() string {
	lines := []string{"validate failed; nothing planned:"}
	for _, p := range e.Problems {
		lines = append(lines, p.String())
	}
	return strings.Join(lines, "\n")
}

// Summary is the error as one --log summary line: the problem count and
// each problem's `file:path`, never its message, which can quote a YAML
// value.
func (e *ValidateError) Summary() string {
	where := make([]string, 0, len(e.Problems))
	for _, p := range e.Problems {
		where = append(where, p.File+":"+p.Path)
	}
	noun := "problems"
	if len(where) == 1 {
		noun = "problem"
	}
	return fmt.Sprintf("validate failed; nothing planned: %d %s: %s", len(where), noun, strings.Join(where, ", "))
}

// Plan validates the tree, runs the preflight checks, then init + plan for
// one stack into .plans/…tfplan, and classifies the plan. Nothing reaches
// Terraform when validation or preflight fails. A repo stack without its
// repo file fails first; in state mode git that error names an orphaned
// state of the repo instead (checkPlanStack).
//
// The stack's line in .plans/summary.txt (when plan-all wrote one) is
// rewritten with the outcome, an error included. Any failure leaves no plan
// file for the stack, also when it stops before Terraform.
//
// One budget, one GitHub client on its gate and the terraform gate serve the
// whole invocation (opt.RetryBudget; see prepare).
//
// With opt.Require, the gate (CheckRequire) is decided here, never by the
// caller: a stack that fails it has its plan file removed, its summary line
// becomes `<stack>: error: gate <req> failed: <reason>`, the same text goes to
// Stderr, and Plan returns *GateError. Under no-changes, a token expiring
// within 14 days also fails it (Failed holds "token"); that alone keeps the
// plan and the summary line.
func Plan(cfg config.Config, s Stack, opt Options) (Result, error) {
	if err := checkPlanStack(cfg, s, opt); err != nil {
		return Result{}, err
	}
	if err := checkRequireValue(opt.Require, true); err != nil {
		return Result{}, err
	}
	res, gh, err := plan(cfg, s, opt)
	entry := summaryEntry(s, res, err)
	var failed []string
	if err == nil {
		if ok, reason := CheckRequire(opt.Require, res); !ok {
			ge := &stackGateError{require: opt.Require, reason: reason}
			logStackGate(s, ge)
			entry = StackName(s) + ": error: " + ge.Error()
			failed = append(failed, StackName(s))
		}
		exp, known := gh.TokenExpiry()
		if date, bad := expiryGate(opt.Require, exp, known); bad {
			logExpiryGate(date)
			failed = append(failed, "token")
		}
	}
	if err != nil || (len(failed) > 0 && failed[0] != "token") {
		removePlanFiles(cfg.Dir, s)
	}
	if uerr := updateSummary(cfg.Dir, s, entry); uerr != nil && err == nil {
		err = fmt.Errorf("%s: %w", SummaryFile, uerr)
	}
	if err == nil && len(failed) > 0 {
		err = &GateError{Require: opt.Require, Failed: failed}
	}
	return res, err
}

// checkRequireValue refuses an unknown gate, and creates-repo for plan-all.
func checkRequireValue(req string, single bool) error {
	switch req {
	case "", RequireAdoptClean, RequireNoChanges:
		return nil
	case RequireCreatesRepo:
		if single {
			return nil
		}
		return fmt.Errorf("runner: --require %s applies to a single plan only", req)
	}
	return fmt.Errorf("runner: unknown --require %q (adopt-clean, no-changes or creates-repo)", req)
}

func plan(cfg config.Config, s Stack, opt Options) (Result, *ghapi.Client, error) {
	if err := validateTree(cfg); err != nil {
		return Result{}, nil, err
	}
	gh, budget, err := invocationClient(opt)
	if err != nil {
		return Result{}, nil, err
	}
	warns, err := Preflight(gh, cfg, []Stack{s})
	if err != nil {
		return Result{}, gh, err
	}
	e, err := prepare(cfg, opt, gh, budget)
	if err != nil {
		return Result{}, gh, err
	}
	var log bytes.Buffer
	res, err := e.planStack(s, &log)
	res.Warnings = append(warns, res.Warnings...)
	if err == nil && e.store != nil {
		err = writeStateBlobs(e.dir, map[string]string{StackName(s): res.stateBlob})
	}
	return res, gh, wrapStackErr(s, err, &log, opt.summary())
}

// planStack is import resolution, init, the recreated-object guard, plan,
// show and classification of one stack. Terraform output is collected in
// log; init, the state pull and plan are retried on limits and transient
// errors (retryStack). `stack <name>: started` and `… done (<summary line>)
// in <d> [<phases>; <n> engine API calls]` are logged around it.
func (e *engine) planStack(s Stack, log *bytes.Buffer) (res Result, err error) {
	name, start := StackName(s), now()
	mt := e.startMeter(s)
	logf("stack %s: started", name)
	defer func() {
		_, line, _ := strings.Cut(summaryEntry(s, res, err), ": ")
		if e.opt.summary() {
			line = SummaryLine(line)
		}
		mt.enter(phaseOther)
		logf("stack %s: done (%s) in %s [%s]", name, line, now().Sub(start).Round(time.Second), mt.usage())
	}()
	chdir, dd, pf := e.rootDir(s), e.dataDir(s), e.planFile(s)
	if err := os.MkdirAll(filepath.Dir(pf), 0o755); err != nil {
		return res, err
	}
	removePlanFiles(e.dir, s) // never leave an older plan behind a failed one
	// Fail closed: once plan may have written pf, any error removes it (and
	// the API diff), so apply never finds a plan that was not fully checked.
	defer func() {
		if err != nil {
			removePlanFiles(e.dir, s)
		}
	}()
	mt.enter(phaseLookup)
	ids, props, types, err := e.resolveImports(s)
	mt.enter(phaseOther)
	if err != nil {
		return res, err
	}
	replaces, err := e.typeChangeReplaces(s, types)
	if err != nil {
		return res, err
	}
	if res.stateBlob, err = e.stateBlob(s); err != nil {
		return res, err
	}
	mt.enter(phaseInit)
	if err := e.retryStack(s, "init", func() (string, error) {
		return e.tfCall(name, chdir, dd, log, log, e.initArgs(e.key(s))...)
	}); err != nil {
		return res, err
	}
	mt.enter(phaseOther)
	var clears []apistep.PropertyClear
	var st *tfState
	if s.Kind == "repo" {
		mt.enter(phaseState)
		if st, err = e.checkRecreated(s, ids, log); err != nil {
			return res, err
		}
		mt.enter(phaseOther)
		if clears, err = e.repoPropertyClears(s, props, st); err != nil {
			return res, err
		}
		if err := e.dropUnheldSecurityUpdates(s, ids, st); err != nil {
			return res, err
		}
		if err := e.archivedOnGitHubWithAlerts(s, ids, st); err != nil {
			return res, err
		}
	} else {
		// The org state is pulled only for org rulesets (opted in, with a
		// live branch or tag ruleset) and while org.yaml has no
		// oidc.subject_claims (a template in state must then be forgotten,
		// never deleted: unmanagedParts).
		oidc, err := repofile.OrgOIDC(e.dir)
		if err != nil {
			return res, err
		}
		if _, ok := ids["rulesets"]; ok || !oidc.SubjectClaimsSet {
			mt.enter(phaseState)
			if st, err = e.checkRecreated(s, ids, log); err != nil {
				return res, err
			}
			mt.enter(phaseOther)
		}
	}
	// Leaving a part (repo: labels, Pages, alerts; org: the OIDC subject
	// template): plan in the stack root (stackRoot), initialised like the
	// shared one, and record the parts for apply.
	parts, err := e.unmanagedParts(s, st)
	if err != nil {
		return res, err
	}
	if len(parts) > 0 {
		if chdir, err = e.stackRoot(s, parts); err != nil {
			return res, err
		}
		mt.enter(phaseInit)
		if err := e.retryStack(s, "init", func() (string, error) {
			return e.tfCall(name, chdir, dd, log, log, e.initArgs(e.key(s))...)
		}); err != nil {
			return res, err
		}
		mt.enter(phaseOther)
		if err := os.WriteFile(e.unmanageFile(s), []byte(strings.Join(parts, "\n")+"\n"), 0o644); err != nil {
			return res, err
		}
		logf("stack %s: %s no longer managed; planned in a stack root that forgets them", name, strings.Join(parts, ", "))
	}
	planArgs, err := e.withDependabotLabels(s, e.planArgs(s))
	if err != nil {
		return res, err
	}
	planArgs = append(planArgs, replaces...)
	mt.enter(phasePlan)
	if err := e.retryStack(s, "plan", func() (string, error) {
		return e.tfCall(name, chdir, dd, log, log, planArgs...)
	}); err != nil {
		return res, err
	}
	mt.enter(phaseShow)
	text, err := e.tfOut(chdir, dd, log, "show", "-no-color", pf)
	if err != nil {
		return res, err
	}
	js, err := e.tfOut(chdir, dd, log, "show", "-json", pf)
	if err != nil {
		return res, err
	}
	mt.enter(phaseOther)
	// A ruleset whose only change is bypass actors GitHub hides from this
	// token is planned again without it, and one that changes more stays
	// with its address in res.hiddenBypass (bypass.go); everything below
	// reads the final plan file.
	res.Text = string(text)
	res.Text, js, err = e.excludeUnreadableBypass(s, chdir, dd, planArgs, res.Text, js, &res, log)
	if err != nil {
		return res, err
	}
	res.Summary = summaryLine(res.Text)
	noChanges := res.Summary == "No changes."
	pc, err := parsePlan(js)
	if err != nil {
		return res, fmt.Errorf("tofu show -json: %w", err)
	}
	// Before the create check: a replace also creates the repository, and
	// is no vanished repository.
	if err := repositoryDestroyed(pc, e.cfg.Owner, s); err != nil {
		return res, err
	}
	res.AdoptClean, res.Offending = Classify(js, StateOnly)
	res.Changes = planChanges(js)
	if s.Kind == "repo" {
		res.VisibilityChanges = visibilityWarnings(pc, e.cfg.Owner, s.Repo)
		if pc.createsRepository() {
			mt.enter(phaseState)
			has, err := e.stateHasResources(chdir, dd, log)
			mt.enter(phaseOther)
			if err != nil {
				return res, err
			}
			if has {
				return res, e.vanished(s)
			}
			res.CreatesRepo = true
		}
	}
	if res.Unmanaged, err = Unmanaged(js, s); err != nil {
		return res, err
	}
	if s.Kind == "org" {
		if err := orgUnlisted(res.Unmanaged); err != nil {
			return res, err
		}
		if err := caseOnlyRekeys(pc); err != nil {
			return res, err
		}
		if err := orgActionsSelectedSwitch(pc); err != nil {
			return res, err
		}
	}
	// The suffixes are part of the summary itself, so summary.txt, the CLI's
	// result line and the progress line all carry them.
	if res.CreatesRepo {
		res.Summary += " CREATES REPOSITORY"
	}
	if n := len(res.Unmanaged); n > 0 {
		res.Summary += fmt.Sprintf(" live-not-in-yaml=%d", n)
	}
	mt.enter(phaseLookup)
	var api apistep.Diff
	if s.Kind == "repo" {
		if api, err = e.planAPI(s, &res, pf, clears); err != nil {
			return res, err
		}
	} else if api, err = e.planOrgAPI(&res, pf); err != nil {
		return res, err
	}
	mt.enter(phaseOther)
	if res.ChangeLines, err = changeLines(name, js, api); err != nil {
		return res, err
	}
	if e.opt.Classify {
		res.Safe, res.Unsafe = classifyStack(js, api, e.self, res.hiddenBypass)
		if res.Safe {
			res.Summary += " class=safe"
		} else {
			res.Summary += " class=unsafe(" + strings.Join(res.Unsafe, ",") + ")"
		}
	}
	// Last, once every check passed: the record that lets apply-all skip
	// this stack without opening it (planHasChanges).
	if noChanges {
		if err := writeNoChanges(e.noChangesFile(s), pf); err != nil {
			return res, err
		}
	}
	return res, nil
}

// writeNoChanges records the SHA-256 of plan file pf, whose `tofu show`
// said "No changes.", in path (NoChangesFile).
func writeNoChanges(path, pf string) error {
	sum, err := apistep.FileSHA256(pf)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(sum+"\n"), 0o644)
}

// recordedNoChanges reports whether path (NoChangesFile) holds the SHA-256
// of plan file pf: a record written for another plan file, or none, is
// false, and the caller reads pf with `tofu show`.
func recordedNoChanges(path, pf string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum, err := apistep.FileSHA256(pf)
	return err == nil && strings.TrimSpace(string(b)) == sum
}

// selfRepos is ClassifyStack's self: the names of the config repository
// (GITHUB_REPOSITORY, or the origin remote) and of the state repository
// (GITHUB_YAML_STATE_REPO), each owner/name, kept only when its owner is the
// config's owner (compared case-insensitively, as GitHub does), then the
// names in repos.self (other config and state repositories of the owner).
func selfRepos(ctx context.Context, cfg config.Config, dir string) []string {
	var out []string
	for _, r := range []string{statestore.SelfRepo(ctx, dir, gitRunner), os.Getenv(statestore.EnvStateRepo)} {
		owner, name, ok := strings.Cut(r, "/")
		if ok && name != "" && strings.EqualFold(owner, cfg.Owner) {
			out = append(out, name)
		}
	}
	return append(out, cfg.Repos.Self...)
}

// stateBlob is the blob ID of the stack's state file in git mode, before
// any OpenTofu call reads it; "" in s3 mode.
func (e *engine) stateBlob(s Stack) (string, error) {
	if e.store == nil {
		return "", nil
	}
	return e.store.BlobID(e.key(s))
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

// wrapStackErr adds the stack name and OpenTofu's full output to err.
// Every stack error goes through it, a VanishedError too (errors.As still
// finds it), so no failure loses the OpenTofu log. An error whose text
// already starts with the stack name (the retry errors) is not prefixed twice.
// With summary (--log summary) it appends no OpenTofu output: the error is
// summaryErr's one line.
func wrapStackErr(s Stack, err error, log *bytes.Buffer, summary bool) error {
	if err == nil {
		return nil
	}
	if summary {
		return summaryErr(s, err)
	}
	return fmt.Errorf("%w\n%s", stackErr(s, err), strings.TrimSpace(log.String()))
}

// summaryError is a stack error as --log summary prints it: one line,
// `<stack>: <first error line>`, cut at the first quote character (a quoted
// HCL or plan value, or any other quoted text, never reaches the log). It
// unwraps to the error it stands for, so exit codes and errors.As are
// unchanged.
type summaryError struct {
	text string
	err  error
}

func (e *summaryError) Error() string { return e.text }
func (e *summaryError) Unwrap() error { return e.err }

// summaryErr is err as one summary line. A *LockedError or
// *ApplyInterruptedError keeps its text: the engine builds it from the stack
// name, the lock ID and a marker name only, and its runbook pointer is
// needed in CI.
func summaryErr(s Stack, err error) error {
	var le *LockedError
	var ai *ApplyInterruptedError
	if errors.As(err, &le) || errors.As(err, &ai) {
		return err
	}
	return &summaryError{text: SummaryLine(stackErr(s, err).Error()), err: err}
}

// SummaryLine is text's first line cut before its first `"` or backtick
// (a cut line ends in " [...]"), for --log summary.
func SummaryLine(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	if i := strings.IndexAny(first, "\"`"); i >= 0 {
		return strings.TrimRight(first[:i], " :=({[") + " [...]"
	}
	return strings.TrimRight(first, " ")
}

// stackErr prefixes err with `<stack>: ` unless its text already has it.
func stackErr(s Stack, err error) error {
	if strings.HasPrefix(err.Error(), StackName(s)+": ") {
		return err
	}
	return fmt.Errorf("%s: %w", StackName(s), err)
}

// stateHasResources pulls the stack's state (`tofu state pull`, same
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
			IndexKey   any            `json:"index_key"`
			Status     string         `json:"status"`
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

// taintedWithoutID reports whether module.repository's
// github_repository.this is in the state and every instance of it is
// tainted with no repo_id: a create GitHub carried out whose apply failed
// before Read recorded repo_id (provider v6.13.0 sets the resource ID to the
// repository name right after the create call; repo_id is set only in Read).
func (st *tfState) taintedWithoutID() bool {
	found := false
	for _, r := range st.Resources {
		if r.Mode != "managed" || r.Type != "github_repository" || r.Name != "this" || r.Module != "module.repository" {
			continue
		}
		for _, in := range r.Instances {
			if in.Status != "tainted" {
				return false
			}
			if f, ok := in.Attributes["repo_id"].(float64); ok && f > 0 {
				return false
			}
			found = true
		}
	}
	return found
}

// dropUnheldSecurityUpdates rewrites a repo stack's import map without its
// dependabot_security_updates entry when the stack's state holds the
// repository but not github_repository_dependabot_security_updates: the
// repository was created while vulnerability alerts and security updates
// were both off, so the module did not create the resource
// (terraform/modules/repository/security.tf). Without the entry the root
// leaves it unmanaged while both stay off, so the plan after such a create
// is "No changes." instead of an import. A state that holds the resource
// (every repository applied before v0.4.3), and an adoption (no state, or
// none of module.repository), keep the entry.
func (e *engine) dropUnheldSecurityUpdates(s Stack, ids imports.Map, st *tfState) error {
	if st == nil || !st.has("github_repository") || st.has("github_repository_dependabot_security_updates") {
		return nil
	}
	if _, ok := ids["dependabot_security_updates"]; !ok {
		return nil
	}
	delete(ids, "dependabot_security_updates")
	return imports.Write(e.importsFile(s), ids)
}

// archivedOnGitHubWithAlerts refuses a repo stack whose state holds
// github_repository_vulnerability_alerts while GitHub shows the repository
// archived (the import map has the repository but no vulnerability_alerts
// entry: imports.Repo leaves it out for an archived repository). The
// provider's Read of that resource fails on an archived repository, before
// the removed block of the stack root (unmanagedParts) can forget it, so
// the plan could only end in the provider's error. Archiving through the
// YAML archives in the same apply that forgets the resource.
func (e *engine) archivedOnGitHubWithAlerts(s Stack, ids imports.Map, st *tfState) error {
	if st == nil || !st.has("github_repository_vulnerability_alerts") {
		return nil
	}
	if _, live := ids["repository"]; !live {
		return nil
	}
	if _, ok := ids["vulnerability_alerts"]; ok {
		return nil
	}
	return fmt.Errorf("%s: %s/%s is archived on GitHub, but the state still holds its Dependabot alerts resource, which the provider cannot read on an archived repository; unarchive it on GitHub, set archived: true in repos/%s.yaml, then plan and apply: the apply archives it and forgets the alerts resource; nothing was planned",
		StackName(s), e.cfg.Owner, s.Repo, s.Repo)
}

// pullState returns the state at the initialised backend, nil when none.
func (e *engine) pullState(chdir, dataDir string, log io.Writer) (*tfState, error) {
	out, err := e.tfOut(chdir, dataDir, log, "state", "pull")
	if err != nil {
		return nil, err
	}
	return parseState(out)
}

// parseState reads `tofu state pull` output. Empty output is no state, and
// so is the empty document an s3 backend returns when no object exists at
// the key (no lineage, serial 0, no resources).
func parseState(out []byte) (*tfState, error) {
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var st tfState
	if err := json.Unmarshal(out, &st); err == nil && st.Lineage == "" && st.Serial == 0 && len(st.Resources) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(out, &st); err != nil || st.Lineage == "" {
		return nil, errors.New("runner: `tofu state pull` did not return a state")
	}
	st.raw = out
	return &st, nil
}

// summaryLine is the "Plan: …" or "No changes." line of `tofu show`.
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
// saved plan exists; it never plans. A retryable error before any write is
// retried with the same plan file; after a write began, the plan is deleted
// and *ApplyInterruptedError returned. A held lock is *LockedError.
//
// In git mode it refuses, before any OpenTofu call, a stack whose state file
// differs from the one its plan read (`state moved since plan`), and it
// commits and pushes the stack's state file in a defer, on success and on
// failure; a failed push joins `state not pushed` into the error.
func Apply(cfg config.Config, s Stack, opt Options) (err error) {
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
	e, err := prepare(cfg, opt, nil, ghapi.NewBudget(opt.RetryBudget))
	if err != nil {
		return err
	}
	defer e.commitState(&err, []Stack{s})
	return e.apply(s)
}

// apply streams init and apply to Stdout/Stderr (also captured per call for
// retryStack); under --log summary it streams nothing from the child (the
// provider's rate-limit waits are still logged, providerWarnWriter).
// Interrupted and lock errors are returned as they are; any other error is
// prefixed with the stack name (and, in summary mode, cut to one line).
func (e *engine) apply(s Stack) error {
	name := StackName(s)
	dd, pf := e.dataDir(s), e.planFile(s)
	if _, err := os.Stat(pf); err != nil {
		return fmt.Errorf("%s: no saved plan at %s; run plan first", name, PlanFile(s))
	}
	// The saved plan runs in the root it was made in (planRoot).
	chdir, err := e.planRoot(s)
	if err != nil {
		return stackErr(s, err)
	}
	// A stack's API diff must be the one planned with this plan file, and
	// its writer must exist, before OpenTofu writes anything.
	diff, hasDiff, err := e.stackAPIDiff(s)
	if err != nil {
		return err
	}
	if hasDiff {
		if err := diff.Matches(pf); err != nil {
			return stackErr(s, err)
		}
		if diff.HasChanges() {
			if _, err := e.apiClient(); err != nil {
				return stackErr(s, err)
			}
		}
	}
	if e.store != nil {
		blobs, err := readStateBlobs(e.dir)
		if err != nil {
			return stackErr(s, err)
		}
		if err := e.checkStateBlob(s, blobs); err != nil {
			return err
		}
	}
	var out, errw io.Writer = stdWriter{}, stdWriter{err: true}
	if e.opt.summary() {
		out, errw = io.Discard, io.Discard
	}
	if err := e.retryStack(s, "init", func() (string, error) {
		return e.tfCall(name, chdir, dd, out, errw, e.initArgs(e.key(s))...)
	}); err != nil {
		return e.applyErr(s, err)
	}
	if err := e.retryStackApply(s, "apply", func() (string, error) {
		return e.tfCall(name, chdir, dd, out, errw, "apply", "-input=false", e.lockTimeoutArg(), pf)
	}, true); err != nil {
		return e.applyErr(s, err)
	}
	// The plan is spent once OpenTofu applied it: its files go whatever the
	// API step does.
	apiErr := e.applyAPI(s, diff, pf)
	removePlanFiles(e.dir, s)
	if apiErr != nil {
		return e.applyErr(s, apiErr)
	}
	return nil
}

func (e *engine) applyErr(s Stack, err error) error {
	var ai *ApplyInterruptedError
	var le *LockedError
	if errors.As(err, &ai) || errors.As(err, &le) {
		return err
	}
	if e.opt.summary() {
		return summaryErr(s, err)
	}
	return stackErr(s, err)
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

// tofuBin is the IaC child binary the engine runs: OpenTofu, pinned in
// .opentofu-version.
const tofuBin = "tofu"

// CheckTofuVersion fails unless `tofu version -json` satisfies the roots'
// required_version. Only ">= X.Y[.Z]" constraints are supported, the form the
// roots use. OpenTofu reports its version in the `terraform_version` field
// (docs/opentofu-spike.md, "Version").
func CheckTofuVersion() error {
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
	cmd := exec.Command(tofuBin, "version", "-json")
	cmd.Env = credentialFreeEnv()
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("runner: tofu version: %w", err)
	}
	var v struct {
		Version string `json:"terraform_version"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return fmt.Errorf("runner: tofu version -json: %w", err)
	}
	have, err := parseVersion(v.Version)
	if err != nil {
		return fmt.Errorf("runner: tofu version %q: %w", v.Version, err)
	}
	for i := range 3 {
		if have[i] != want[i] {
			if have[i] < want[i] {
				return fmt.Errorf("tofu %s does not satisfy the engine's required_version %q", v.Version, constraint)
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

// resolveImports resolves the stack's import map from live GitHub on the
// invocation's client (so every job shares its gate and budget), runs the
// case guard (checkCase, and for the org stack checkPropertyCase and the
// org ruleset names through caseVariant), and
// writes the map to ImportsFile(s). A
// repository GitHub does not have resolves to {}. Any error fails the stack
// before Terraform runs; nothing is written then.
//
// Custom properties are opt-in: only while org/custom-properties.yaml
// exists (an org config repo) does it read the org's definitions or a
// repository's values and add the custom_properties section; without the
// file no such request is made. props is the repository's live values when
// they were read (nil otherwise), for repoPropertyClears; types is the
// org's live definitions' value_type by name when they were read (nil
// otherwise), for typeChangeReplaces.
func (e *engine) resolveImports(s Stack) (ids imports.Map, props map[string][]string, types map[string]string, err error) {
	if e.gh == nil {
		return nil, nil, nil, errors.New("runner: no GitHub client to resolve imports with")
	}
	ctx := e.stackCtx(s)
	optedIn, rulesetsOptedIn := false, false
	var rulesetNames []string
	var unmanagedRulesets map[string]string
	if e.cfg.Kind == "org" {
		if _, optedIn, err = repofile.CustomProperties(e.dir); err != nil {
			return nil, nil, nil, err
		}
	}
	if s.Kind == "org" {
		// Org rulesets are opt-in too: only while org/rulesets.yaml exists
		// is GitHub asked for them (terraform/root/org imports.tf lists an
		// unlisted one only then). The file is the org stack's alone.
		if rulesetNames, rulesetsOptedIn, err = repofile.OrgRulesetNames(e.dir); err != nil {
			return nil, nil, nil, err
		}
	}
	found := false
	if s.Kind == "org" {
		ids, err = imports.Org(ctx, e.gh, e.cfg.Owner)
		var defs map[string]imports.CustomPropertyDef
		if err == nil && optedIn {
			if defs, err = imports.OrgCustomPropertyImports(ctx, e.gh, e.cfg.Owner, ids); err == nil {
				types = map[string]string{}
				for n, d := range defs {
					types[n] = d.ValueType
				}
			}
		}
		if err == nil && rulesetsOptedIn {
			unmanagedRulesets, err = imports.OrgRulesetImports(ctx, e.gh, e.cfg.Owner, defs, ids)
		}
		// The OIDC subject template is opt-in too (org.yaml
		// oidc.subject_claims): only then is GitHub asked for it.
		if err == nil {
			var oidc repofile.OIDC
			if oidc, err = repofile.OrgOIDC(e.dir); err == nil && oidc.SubjectClaimsSet {
				_, _, err = imports.OrgOIDCSubjectImport(ctx, e.gh, e.cfg.Owner, ids)
			}
		}
	} else {
		ids, found, err = imports.Repo(ctx, e.gh, e.cfg.Owner, e.cfg.Kind, s.Repo)
		if err == nil && found && optedIn {
			props, err = imports.RepoCustomPropertyImports(ctx, e.gh, e.cfg.Owner, s.Repo, ids)
		}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if s.Kind == "repo" {
		if err := checkCase(e.dir, s.Repo, ids); err != nil {
			return nil, nil, nil, err
		}
	} else {
		if optedIn {
			if err := checkPropertyCase(e.dir, ids); err != nil {
				return nil, nil, nil, err
			}
		}
		// GitHub requires org ruleset names to be unique ignoring case
		// (verified against the GitHub REST API on 2026-12-05: creating
		// "GHYAML-PROBE" next to "ghyaml-probe" returned 422 "Name must be
		// unique"), and the org root matches them exactly: a YAML name that
		// differs from a live one only in case would plan a create that
		// fails at apply.
		// A live ruleset left out of the map (push, enterprise-level, or one
		// github-yaml cannot manage) counts too: a YAML name equal to its
		// name ignoring case would plan a create GitHub refuses.
		if rulesetsOptedIn {
			if err := unmanagedRulesetCollision(rulesetNames, unmanagedRulesets); err != nil {
				return nil, nil, nil, err
			}
			live, _ := ids["rulesets"].(map[string]any)
			if err := caseVariant("rulesets", rulesetNames, live); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	if err := imports.Write(e.importsFile(s), ids); err != nil {
		return nil, nil, nil, err
	}
	return ids, props, types, nil
}

// caseSections are the repo sections whose keys the root compares exactly
// with the live names (variables are uppercase by schema). GitHub compares
// custom property names case-insensitively (verified against the GitHub
// REST API on 2026-12-05: GET /orgs/{org}/properties/schema/{NAME} in
// another case returns the property, and a PATCH of repository values
// under another case writes the existing property), but provider v6.13.0
// reads a repository's value back by the exact name
// (resource_github_repository_custom_property.go Read) and property_name is
// ForceNew: a re-cased key would plan the value again on every run.
var caseSections = []string{"rulesets", "deploy_keys", "environments", "custom_properties"}

// checkCase fails when a key of an exact-match section in the effective repo
// YAML equals a live key only when case is ignored: the root would plan a
// second object next to the live one.
func checkCase(dir, repo string, ids imports.Map) error {
	yamlKeys, err := repofile.KeyedKeys(dir, repo)
	if err != nil {
		return err
	}
	for _, section := range caseSections {
		live, _ := ids[section].(map[string]any)
		liveKeys := make([]string, 0, len(live))
		for k := range live {
			liveKeys = append(liveKeys, k)
		}
		if err := caseVariant(section, yamlKeys[section], live); err != nil {
			return err
		}
	}
	return nil
}

// caseVariant fails when a YAML key of section equals a key of live only
// when case is ignored.
func caseVariant(section string, yamlKeys []string, live map[string]any) error {
	liveKeys := slices.Sorted(maps.Keys(live))
	for _, y := range yamlKeys {
		if _, exact := live[y]; exact {
			continue
		}
		for _, l := range liveKeys {
			if strings.EqualFold(l, y) {
				return fmt.Errorf("imports: %s '%s' differs only in case from live '%s'; use the live spelling", section, y, l)
			}
		}
	}
	return nil
}

// unmanagedRulesetCollision fails when an org/rulesets.yaml name equals,
// ignoring case, the name of a live org ruleset that is not in the import
// map (unmanaged: live name -> why, from imports.OrgRulesetImports). Such a
// ruleset is exempt from the authoritative check (it is reported in
// unsupported.txt), but GitHub requires org ruleset names to be unique
// ignoring case, so the YAML one could never be created.
func unmanagedRulesetCollision(yamlNames []string, unmanaged map[string]string) error {
	live := slices.Sorted(maps.Keys(unmanaged))
	for _, y := range yamlNames {
		for _, l := range live {
			if strings.EqualFold(l, y) {
				return fmt.Errorf("rulesets '%s': a live org ruleset '%s' exists that github-yaml does not manage (%s); rename this one or remove that one on GitHub", y, l, unmanaged[l])
			}
		}
	}
	return nil
}

// checkPropertyCase fails the org stack when an org/custom-properties.yaml
// name equals a live definition's name only when case is ignored. GitHub
// matches property names case-insensitively (verified against the GitHub
// REST API on 2026-12-05), so it is the same property; but the repository
// values must be spelled as GitHub has the name (caseSections), and whether
// a PUT under another spelling renames the property is not verified.
func checkPropertyCase(dir string, ids imports.Map) error {
	defs, _, err := repofile.CustomProperties(dir)
	if err != nil {
		return err
	}
	live, _ := ids["custom_properties"].(map[string]any)
	return caseVariant("custom_properties", slices.Sorted(maps.Keys(defs)), live)
}

// typeChangeReplaces are the -replace arguments of an org plan: one per
// org/custom-properties.yaml definition whose value_type differs from the
// live one (types, from resolveImports). GitHub refuses to change a
// definition's value_type (verified against the GitHub REST API on
// 2026-12-05: PUT /orgs/{org}/properties/schema/{name} with another
// value_type returns 422 "Unable to save '<name>'. Value type cannot be
// changed.", with and without repository values), and provider v6.13.0
// plans value_type in place, so the plan would fail at apply. A replace
// deletes the definition, which clears its value on every repository, and
// creates it under the new type; the repo stacks then set the values again
// (their property_type is ForceNew). A replace is unsafe(replace) to
// ClassifyStack. A lifecycle replace_triggered_by in the module would also
// replace every definition being imported (adoption), since creating the
// trigger counts as a change; the live type does not have that problem.
func (e *engine) typeChangeReplaces(s Stack, types map[string]string) ([]string, error) {
	if s.Kind != "org" || len(types) == 0 {
		return nil, nil
	}
	defs, _, err := repofile.CustomProperties(e.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		if live, ok := types[name]; ok && live != defs[name].ValueType {
			out = append(out, fmt.Sprintf("-replace=module.organization.github_organization_custom_properties.this[%q]", name))
		}
	}
	return out, nil
}

// RecreatedError is an object whose ID in state differs from its live ID:
// it was deleted and re-created on GitHub. Terraform would skip its import
// (the address is in state), drop the old ID on refresh and plan a
// duplicate, so the plan stops; `task refresh` removes the stale instance.
type RecreatedError struct {
	Stack                         Stack
	Section, Key, StateID, LiveID string
}

func (e *RecreatedError) Error() string {
	f := stackFlag(e.Stack)
	return fmt.Sprintf("%s[%s] was recreated on GitHub (state %s, live %s); run: task refresh -- %s, then (owner go) task apply -- %s",
		e.Section, e.Key, e.StateID, e.LiveID, f, f)
}

// recreatedSections are the sections whose state IDs can be compared
// with the import map, by stack module: a ruleset's ruleset_id with the
// number after the last ':' of <repo>:<id> (an org ruleset's import ID is
// the number alone), a deploy key's id (<repo>:<id>, the provider's
// buildTwoPartID) with the map ID. Only the number after the last ':' is
// compared (objectNum): a repo renamed on GitHub and moved with task rename
// keeps <old>:<id> in state, and the provider still reads that key through
// GitHub's redirect, so a different repo prefix is not a recreation. Classic
// branch protections store a node ID and are not covered.
var recreatedSections = []struct {
	module, section, typ string
	stateID              func(attrs map[string]any) (string, bool)
	liveID               func(id string) string
}{
	{"module.repository", "rulesets", "github_repository_ruleset", rulesetID, objectNum},
	{"module.organization", "rulesets", "github_organization_ruleset", rulesetID, objectNum},
	{"module.repository", "deploy_keys", "github_repository_deploy_key", func(a map[string]any) (string, bool) {
		s, ok := a["id"].(string)
		return s, ok
	}, func(id string) string { return id }},
}

// rulesetID is a ruleset's ruleset_id in state.
func rulesetID(a map[string]any) (string, bool) {
	f, ok := a["ruleset_id"].(float64)
	return strconv.FormatInt(int64(f), 10), ok
}

// objectNum is the text after the last ':' of an ID: the numeric object
// ID of <repo>:<id>, or the whole ID when it has no ':'.
func objectNum(id string) string { return id[strings.LastIndex(id, ":")+1:] }

// checkRecreated pulls the stack's state (retried like init) and fails with
// *RecreatedError on the first key, by section then key, present both in
// state and in ids with different IDs. A state instance without a live
// object is not an error: the plan re-creates it. It returns the pulled
// state (nil when there is none).
func (e *engine) checkRecreated(s Stack, ids imports.Map, log io.Writer) (*tfState, error) {
	name, chdir, dd := StackName(s), e.rootDir(s), e.dataDir(s)
	var st *tfState
	if err := e.retryStack(s, "state", func() (string, error) {
		var out bytes.Buffer
		o, err := e.tfCall(name, chdir, dd, &out, log, "state", "pull")
		if err != nil {
			return o, err
		}
		st, err = parseState(out.Bytes())
		return o, err
	}); err != nil || st == nil {
		return nil, err
	}
	for _, sec := range recreatedSections {
		live, _ := ids[sec.section].(map[string]any)
		var found []*RecreatedError
		for _, r := range st.Resources {
			if r.Mode != "managed" || r.Module != sec.module || r.Type != sec.typ || r.Name != "this" {
				continue
			}
			for _, in := range r.Instances {
				key, ok := in.IndexKey.(string)
				if !ok {
					continue
				}
				l, ok := live[key].(string)
				if !ok {
					continue
				}
				sid, ok := sec.stateID(in.Attributes)
				if lid := sec.liveID(l); ok && objectNum(sid) != objectNum(lid) {
					found = append(found, &RecreatedError{Stack: s, Section: sec.section, Key: key, StateID: sid, LiveID: lid})
				}
			}
		}
		if len(found) > 0 {
			slices.SortFunc(found, func(a, b *RecreatedError) int { return strings.Compare(a.Key, b.Key) })
			return nil, found[0]
		}
	}
	return st, nil
}

// Refresh plans a refresh-only run of one stack into its plan file: the same
// validation, budget, client, gates and preflight as Plan, the same import
// resolution, then init and `tofu plan -refresh-only`. Applying that
// plan (the normal owner-go apply) drops a stale instance from state without
// `state rm`, so the next plan imports the live ID. It skips the
// recreated-object guard and never writes summary.txt. Summary is
// `Refresh-only: <n> changed outside OpenTofu` (resource_drift).
func Refresh(cfg config.Config, s Stack, opt Options) (Result, error) {
	if err := checkStack(cfg, s); err != nil {
		return Result{}, err
	}
	res, err := refresh(cfg, s, opt)
	if err != nil {
		removePlanFiles(cfg.Dir, s)
	}
	return res, err
}

func refresh(cfg config.Config, s Stack, opt Options) (Result, error) {
	if err := validateTree(cfg); err != nil {
		return Result{}, err
	}
	gh, budget, err := invocationClient(opt)
	if err != nil {
		return Result{}, err
	}
	warns, err := Preflight(gh, cfg, []Stack{s})
	if err != nil {
		return Result{}, err
	}
	e, err := prepare(cfg, opt, gh, budget)
	if err != nil {
		return Result{}, err
	}
	var log bytes.Buffer
	res, err := e.refreshStack(s, &log)
	res.Warnings = append(warns, res.Warnings...)
	if err == nil && e.store != nil {
		err = writeStateBlobs(e.dir, map[string]string{StackName(s): res.stateBlob})
	}
	return res, wrapStackErr(s, err, &log, opt.summary())
}

func (e *engine) refreshStack(s Stack, log *bytes.Buffer) (res Result, err error) {
	name, chdir, dd, pf := StackName(s), e.rootDir(s), e.dataDir(s), e.planFile(s)
	if err := os.MkdirAll(filepath.Dir(pf), 0o755); err != nil {
		return res, err
	}
	// A refresh-only plan uses the shared root and writes no API change.
	removePlanFiles(e.dir, s)
	defer func() {
		if err != nil {
			removePlanFiles(e.dir, s)
		}
	}()
	if _, _, _, err := e.resolveImports(s); err != nil {
		return res, err
	}
	if res.stateBlob, err = e.stateBlob(s); err != nil {
		return res, err
	}
	if err := e.retryStack(s, "init", func() (string, error) {
		return e.tfCall(name, chdir, dd, log, log, e.initArgs(e.key(s))...)
	}); err != nil {
		return res, err
	}
	args := append([]string{"plan", "-refresh-only", "-input=false", "-out=" + pf, e.lockTimeoutArg()}, e.planVars(s)...)
	args, err = e.withDependabotLabels(s, args)
	if err != nil {
		return res, err
	}
	if err := e.retryStack(s, "plan", func() (string, error) {
		return e.tfCall(name, chdir, dd, log, log, args...)
	}); err != nil {
		return res, err
	}
	text, err := e.tfOut(chdir, dd, log, "show", "-no-color", pf)
	if err != nil {
		return res, err
	}
	res.Text = string(text)
	js, err := e.tfOut(chdir, dd, log, "show", "-json", pf)
	if err != nil {
		return res, err
	}
	var drift struct {
		ResourceDrift []json.RawMessage `json:"resource_drift"`
	}
	if err := json.Unmarshal(js, &drift); err != nil {
		return res, fmt.Errorf("tofu show -json: %w", err)
	}
	res.Summary = fmt.Sprintf("Refresh-only: %d changed outside OpenTofu", len(drift.ResourceDrift))
	// apply needs a repo stack's API diff, and an opted-in org stack's: an
	// empty one, bound to this plan. Only the org stack reads org.yaml oidc.
	saveDiff := s.Kind == "repo"
	if s.Kind == "org" {
		oidc, err := repofile.OrgOIDC(e.dir)
		if err != nil {
			return res, err
		}
		saveDiff = oidc.CustomPropertiesSet
	}
	if saveDiff {
		sum, err := apistep.FileSHA256(pf)
		if err != nil {
			return res, err
		}
		if err := apistep.Save(e.apiFile(s), apistep.Diff{Repo: s.Repo, PlanSHA256: sum}); err != nil {
			return res, err
		}
	}
	return res, nil
}
