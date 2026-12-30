// Package scaffold creates a new config repository (github-yaml init).
//
// go.mod and go.sum are never written by hand: Init runs `go mod init` and
// `go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>`, so
// the pin comes with a checksum.
package scaffold

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// ToolPackage is the engine's command, as `go tool` names it.
const ToolPackage = "github.com/TohaUA/github-yaml/cmd/github-yaml"

//go:embed templates/*.tmpl
var templates embed.FS

// workflowPrefix names the config-repo workflow templates. They are parsed
// with the delimiters {% %}, so GitHub's ${{ }} expressions stay literal.
const workflowPrefix = "workflow-"

// Actions pins the GitHub Actions the scaffolded workflows use, each by the
// full commit SHA its release tag points to, with the tag as a comment.
// Read on 2026-11-29 with `gh api repos/<action>/git/ref/tags/<tag>` (every
// one a lightweight tag, object type commit); the same pins as the engine's
// own CI, plus upload-artifact v7.0.2 (released 2026-10-07) and, read
// 2026-11-30, download-artifact v8.0.2 (released 2026-10-07) for the adopt
// workflow's open-pr job. Read 2026-12-31: create-github-app-token v3.5.0
// (published 2026-12-18) for the App tokens. Since v3.5.0 it signs in with
// OIDC when its private key is empty, but only in a job with id-token:
// write, which no engine workflow grants.
var Actions = map[string]string{
	"checkout":                "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
	"create-github-app-token": "actions/create-github-app-token@acaece7d8da19e4b5d04e168913c70a76932682e # v3.5.0", // secret-scan: allow
	"download-artifact":       "actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333 # v8.0.2",
	"setup-go":                "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0",
	"setup-opentofu":          "opentofu/setup-opentofu@a1320f892987e89d278cc92dc5adc984fb93aca4 # v2.0.2",
	"updatecli":               "updatecli/updatecli-action@46914499113c0dc093e64a1b77dd6b6b6141dedc # v3.14.0",
	"upload-artifact":         "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2",
}

// Uses is the pinned `uses:` value of action a (a key of Actions).
func (o InitOptions) Uses(a string) (string, error) {
	u, ok := Actions[a]
	if !ok {
		return "", fmt.Errorf("no pinned action %q", a)
	}
	return u, nil
}

// EnginePath is the engine's Go module path, as the workflows fetch it.
func (o InitOptions) EnginePath() string { return strings.TrimSuffix(ToolPackage, "/cmd/github-yaml") }

// Workflows reports whether init writes the config-repo CI workflows: for
// kind user with state git (design "Decisions during implementation" 4),
// and for kind org with state git outside scope public when Runner names a
// runner (ci.runner is what turns an org's callers on; config.Load refuses
// org ci in scope public).
func (o InitOptions) Workflows() bool {
	git := o.State == config.StateGit || o.State == ""
	switch o.Kind {
	case "user":
		return git
	case "org":
		return git && o.Runner != "" && o.Visibility != config.ScopePublic
	}
	return false
}

// Notes are the lines init prints after a successful run.
func Notes(o InitOptions) []string {
	if o.Kind != "org" || o.Workflows() {
		return nil
	}
	switch {
	case o.State == config.StateS3:
		return []string{"note: CI workflows for an organization need --state git; this config repo runs locally only (README \"CI\")"}
	case o.Visibility == config.ScopePublic:
		return []string{"note: CI workflows for an organization are only for --visibility private or all, so this config repo has none (README \"CI\")"}
	}
	return []string{"note: no --runner, so no CI workflows were written; to add them, set ci.runner in github-yaml.yaml and run go tool github-yaml upgrade (README \"CI\")"}
}

// CommandRunner runs name with args in dir. Errors should carry the
// command's output.
type CommandRunner func(dir, name string, args ...string) error

// InitOptions configures Init. Owner, Kind and EngineVersion are required;
// Bucket, Endpoint, Region and KeyPrefix are required for State s3 and
// refused otherwise.
type InitOptions struct {
	Owner string // GitHub user or organization login
	Kind  string // user | org
	// State is the state mode written to github-yaml.yaml: git (the
	// default) or s3.
	State string
	// Visibility is the repos.visibility scope: public, private or all (the
	// default).
	Visibility string
	Bucket     string // S3 state backend (State s3 only)
	Endpoint   string
	Region     string
	KeyPrefix  string
	// Module is the config repo's Go module path; default
	// github.com/<owner>/github-config.
	Module string
	// EngineVersion is the release pinned in go.mod and written into the
	// $schema headers. A build without a version ("(devel)") cannot pin.
	EngineVersion string
	// Exec runs the go commands; nil runs them for real.
	Exec CommandRunner
	// Runner is ci.runner, rendered (RunnerYAML) into the callers as every
	// called job's runs-on: for kind user with state git (default
	// config.DefaultRunner) and for kind org with state git outside scope
	// public, where it is required to get callers at all. Scope public
	// allows only the GitHub-hosted Ubuntu labels validate.CIProblems
	// accepts.
	Runner string
	// Unsafe is ci.unsafe: empty or hold (the default) renders no unsafe
	// input, so the callers stay those of a config without it; auto
	// renders with.unsafe: auto into the plan-apply caller and
	// ci.unsafe: auto into github-yaml.yaml. Refused in scope public.
	Unsafe string
	// DependabotApps is ci.dependabot_apps: true renders
	// with.dependabot_apps: true and the Dependabot App secrets into the
	// plan-apply caller. Upgrade carries it; init never sets it.
	DependabotApps bool
	// EngineUpdates selects the source of engine update PRs.
	EngineUpdates string
	// EngineSHA is the commit the EngineVersion tag points to, which the
	// callers pin (WorkflowRef). Init sets it through ResolveSHA when it
	// renders callers.
	EngineSHA string
	// ResolveSHA resolves EngineSHA from EngineVersion; nil means
	// ResolveEngineSHA (the Go proxy and git ls-remote).
	ResolveSHA func(version string) (string, error)
}

var ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// file is a file Init writes: its template ("" for an empty file), its path
// in the config repo, the kind it is limited to ("" for both), and, for
// notPublic, that it is not written in scope public (no shipped file uses it
// since v0.5.0; upgrade's removal path still honours it). A workflow
// template is written only when InitOptions.Workflows.
type file struct {
	tmpl, path, kind string
	notPublic        bool
}

var files = []file{
	{tmpl: "github-yaml.yaml.tmpl", path: "github-yaml.yaml"},
	{tmpl: "op.env.tmpl", path: "op.env"},
	{tmpl: "defaults.yaml.tmpl", path: "defaults.yaml"},
	{tmpl: "gitignore.tmpl", path: ".gitignore"},
	{tmpl: "Taskfile.yml.tmpl", path: "Taskfile.yml"},
	{tmpl: "README.md.tmpl", path: "README.md"},
	{tmpl: "dependabot.yml.tmpl", path: ".github/dependabot.yml"},
	{tmpl: "workflow-github-as-code.yml.tmpl", path: ".github/workflows/github-as-code.yml"},
	// Since v0.5.0 rotate and adopt callers exist for both kinds, and adopt
	// in scope public too; Workflows still decides where callers exist.
	{tmpl: "workflow-rotate-state-key.yml.tmpl", path: ".github/workflows/rotate-state-key.yml"},
	{tmpl: "workflow-adopt.yml.tmpl", path: ".github/workflows/adopt.yml"},
	{tmpl: "workflow-updatecli-engine.yml.tmpl", path: ".github/workflows/updatecli-engine.yml"},
	{path: "repos/.gitkeep"},
	{path: "org/.gitkeep", kind: "org"},
}

func runReal(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

func (o *InitOptions) check() error {
	switch o.EngineVersion {
	case "", "(devel)", "(unknown)", "main":
		return fmt.Errorf("init: this engine build has no release version (%q) to pin in go.mod; pass --engine-version vX.Y.Z", o.EngineVersion)
	}
	if !strings.HasPrefix(o.EngineVersion, "v") {
		return fmt.Errorf("init: engine version %q must look like vX.Y.Z (--engine-version)", o.EngineVersion)
	}
	if !ownerRe.MatchString(o.Owner) {
		return fmt.Errorf("init: owner %q is not a GitHub login", o.Owner)
	}
	if o.Kind != "user" && o.Kind != "org" {
		return fmt.Errorf("init: kind must be user or org, got %q", o.Kind)
	}
	if o.State == "" {
		o.State = config.StateGit
	}
	if o.State != config.StateGit && o.State != config.StateS3 {
		return fmt.Errorf("init: state must be git or s3, got %q", o.State)
	}
	if o.Visibility == "" {
		o.Visibility = config.ScopeAll
	}
	switch o.Visibility {
	case config.ScopePublic, config.ScopePrivate, config.ScopeAll:
	default:
		return fmt.Errorf("init: visibility must be public, private or all, got %q", o.Visibility)
	}
	if o.Visibility == config.ScopePublic && o.State != config.StateGit {
		// config.Load refuses the combination: a public config repo keeps
		// its state in a separate private repository.
		return errors.New("init: --visibility public needs --state git")
	}
	if err := o.checkBackend(); err != nil {
		return err
	}
	if err := o.checkRunner(); err != nil {
		return err
	}
	switch o.Unsafe {
	case "", config.UnsafeHold, config.UnsafeAuto:
	default:
		return fmt.Errorf("init: unsafe must be hold or auto, got %q", o.Unsafe)
	}
	switch o.EngineUpdates {
	case "", config.EngineUpdatesDependabot, config.EngineUpdatesUpdatecli:
	default:
		return fmt.Errorf("init: engine_updates must be dependabot or updatecli, got %q", o.EngineUpdates)
	}
	if o.EngineUpdates == config.EngineUpdatesUpdatecli && !o.Workflows() {
		return errors.New("init: engine_updates updatecli requires CI workflows")
	}
	if o.Unsafe == config.UnsafeAuto && o.Visibility == config.ScopePublic {
		// config.Load refuses ci.unsafe auto there: a public config repo
		// keeps the apply-review reviewer for its unsafe plans.
		return errors.New("init: unsafe auto is refused in --visibility public")
	}
	if o.Module == "" {
		o.Module = "github.com/" + o.Owner + "/github-config"
	}
	if o.Exec == nil {
		o.Exec = runReal
	}
	return nil
}

// backendFlags are the S3 settings and their init flags.
func (o *InitOptions) backendFlags() []struct{ name, v string } {
	return []struct{ name, v string }{
		{"bucket", o.Bucket}, {"endpoint", o.Endpoint}, {"region", o.Region}, {"key-prefix", o.KeyPrefix},
	}
}

// checkBackend requires every S3 setting for state s3 and refuses them for
// git, whose github-yaml.yaml has no backend block.
func (o *InitOptions) checkBackend() error {
	var missing, set []string
	for _, f := range o.backendFlags() {
		if f.v == "" {
			missing = append(missing, "--"+f.name)
		} else {
			set = append(set, "--"+f.name)
		}
	}
	if o.State != config.StateS3 {
		if len(set) > 0 {
			return fmt.Errorf("init: %s are only for --state s3", strings.Join(set, ", "))
		}
		return nil
	}
	if len(missing) > 0 {
		return fmt.Errorf("init: missing %s", strings.Join(missing, ", "))
	}
	if !strings.HasPrefix(o.Endpoint, "https://") && !strings.HasPrefix(o.Endpoint, "http://") {
		return fmt.Errorf("init: endpoint %q must be an http(s) URL", o.Endpoint)
	}
	if strings.HasPrefix(o.KeyPrefix, "/") || strings.HasSuffix(o.KeyPrefix, "/") {
		return fmt.Errorf("init: key prefix %q must not start or end with /", o.KeyPrefix)
	}
	return nil
}

// checkRunner applies the ci.runner rules to Runner before anything is
// rendered: a runner only where callers are rendered, one plain label (it
// is written into YAML as one scalar, RunnerYAML), and in scope public a
// GitHub-hosted one
// (validate.CIProblems, the rule validate applies to github-yaml.yaml).
func (o *InitOptions) checkRunner() error {
	if !o.Workflows() {
		if o.Runner != "" {
			return errors.New("init: --runner is only for --kind user with --state git or --kind org with --state git outside --visibility public (the config repos with CI workflows)")
		}
		return nil
	}
	if o.Runner == "" {
		o.Runner = config.DefaultRunner
	}
	if err := config.ValidRunner(o.Runner); err != nil {
		return fmt.Errorf("init: --%w", err)
	}
	c := config.Config{Kind: o.Kind, State: config.State{Mode: o.State}, Repos: config.Repos{Visibility: o.Visibility}, CI: config.CI{Runner: o.Runner}}
	if probs := validate.CIProblems(c); len(probs) > 0 {
		return fmt.Errorf("init: --runner: %s", probs[0].Message)
	}
	return nil
}

var (
	// plainRunnerRe is a label that starts with a letter: no YAML reader
	// takes one for a number or a timestamp.
	plainRunnerRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]*$`)
	// yamlWords are the plain scalars YAML 1.1 or 1.2 reads as a boolean or
	// null, in lower case.
	yamlWords = []string{"true", "false", "null", "y", "n", "yes", "no", "on", "off"}
)

// quoteRunner reports whether the runner label r must be quoted to be read
// as that string by every YAML reader of the files it is written to
// (yaml.v3, OpenTofu's yamldecode, GitHub Actions): 123, 1e3, true, null,
// on. Whatever is not plainly a word is quoted; a quoted scalar is a string
// to all of them.
func quoteRunner(r string) bool {
	return !plainRunnerRe.MatchString(r) || slices.Contains(yamlWords, strings.ToLower(r))
}

// RunnerYAML is Runner as the YAML scalar the templates write, in
// github-yaml.yaml (ci.runner) and in the callers (with.runner): the plain
// label, or double-quoted when it would otherwise not read back as the same
// string. ValidRunner's alphabet has nothing to escape.
func (o InitOptions) RunnerYAML() string {
	if quoteRunner(o.Runner) {
		return `"` + o.Runner + `"`
	}
	return o.Runner
}

// Header renders a $schema header for the templates.
func (o InitOptions) Header(schema string) string { return validate.Header(schema, o.EngineVersion) }

// Init creates a config repository in dir (created if missing). It refuses
// to touch a directory that already holds any file it would write, or a
// go.mod.
func Init(dir string, opts InitOptions) error {
	if err := opts.check(); err != nil {
		return err
	}
	for _, p := range append([]string{"go.mod", "go.sum"}, paths(opts)...) {
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
			return fmt.Errorf("init: %s already exists in %s; init only creates new config repositories", p, dir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if o := &opts; o.Workflows() {
		resolve := o.ResolveSHA
		if resolve == nil {
			resolve = ResolveEngineSHA
		}
		sha, err := resolve(o.EngineVersion)
		if err != nil {
			return fmt.Errorf("init: %w", err)
		}
		o.EngineSHA = sha
	}
	rendered, err := render(opts)
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := opts.Exec(dir, "go", "mod", "init", opts.Module); err != nil {
		return fmt.Errorf("init: %w", err)
	}
	if err := opts.Exec(dir, "go", "get", "-tool", ToolPackage+"@"+opts.EngineVersion); err != nil {
		return fmt.Errorf("init: %w", err)
	}
	for _, f := range files {
		b, ok := rendered[f.path]
		if !ok {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// render renders every file Init writes for opts (EngineSHA set when it
// renders callers), keyed by path; an empty file maps to nil. Managed files
// carry the managed header.
func render(opts InitOptions) (map[string][]byte, error) {
	// Every template but the workflow-* ones (a template missing from either
	// set fails ExecuteTemplate below, so none is skipped silently).
	tmpl, err := template.New("").Option("missingkey=error").ParseFS(templates, "templates/[^w]*.tmpl")
	if err != nil {
		return nil, err
	}
	wf, err := template.New("").Option("missingkey=error").Delims("{%", "%}").ParseFS(templates, "templates/"+workflowPrefix+"*.tmpl")
	if err != nil {
		return nil, err
	}
	rendered := map[string][]byte{}
	for _, f := range files {
		if !writes(opts, f) {
			continue
		}
		if f.tmpl == "" {
			rendered[f.path] = nil
			continue
		}
		t := tmpl
		if strings.HasPrefix(f.tmpl, workflowPrefix) {
			t = wf
		}
		var b bytes.Buffer
		if err := t.ExecuteTemplate(&b, f.tmpl, opts); err != nil {
			return nil, fmt.Errorf("render %s: %w", f.path, err)
		}
		out := b.Bytes()
		if opts.managed(f.path) {
			out = stampHeader(out, opts.EngineVersion)
		}
		rendered[f.path] = out
	}
	return rendered, nil
}

// writes reports whether Init writes file f.
func writes(o InitOptions, f file) bool {
	if f.path == ".github/workflows/updatecli-engine.yml" && o.EngineUpdates != config.EngineUpdatesUpdatecli {
		return false
	}
	if f.kind != "" && f.kind != o.Kind {
		return false
	}
	if f.notPublic && o.Visibility == config.ScopePublic {
		return false
	}
	return !strings.HasPrefix(f.tmpl, workflowPrefix) || o.Workflows()
}

// managed reports whether the file at path carries the managed header: one
// of managedFiles in a config repo with callers. Elsewhere (org, s3) upgrade
// does not re-render dependabot.yml, so it is not stamped.
func (o InitOptions) managed(path string) bool {
	return o.Workflows() && slices.Contains(managedFiles, path)
}

func paths(o InitOptions) []string {
	var out []string
	for _, f := range files {
		if writes(o, f) {
			out = append(out, f.path)
		}
	}
	return out
}
