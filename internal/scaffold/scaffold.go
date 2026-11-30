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
// workflow's open-pr job.
var Actions = map[string]string{
	"checkout":          "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
	"download-artifact": "actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333 # v8.0.2",
	"setup-go":          "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0",
	"setup-opentofu":    "opentofu/setup-opentofu@a1320f892987e89d278cc92dc5adc984fb93aca4 # v2.0.2",
	"upload-artifact":   "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2",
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

// Workflows reports whether init writes the config-repo CI workflows: only
// for kind user with state git (design "Decisions during implementation"
// 4). Org CI and org state-repo auth are not built yet.
func (o InitOptions) Workflows() bool {
	return o.Kind == "user" && (o.State == config.StateGit || o.State == "")
}

// Notes are the lines init prints after a successful run.
func Notes(o InitOptions) []string {
	if o.Kind == "org" && (o.State == config.StateGit || o.State == "") {
		return []string{"note: CI workflows and state-repository auth for organizations are not built yet; this config repo runs locally only (README \"CI\")"}
	}
	return nil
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
}

var ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// files maps each template to its path in the config repo; kind limits a
// file to user or org config repos, and a workflow template is written only
// when InitOptions.Workflows.
var files = []struct{ tmpl, path, kind string }{
	{"github-yaml.yaml.tmpl", "github-yaml.yaml", ""},
	{"op.env.tmpl", "op.env", ""},
	{"defaults.yaml.tmpl", "defaults.yaml", ""},
	{"gitignore.tmpl", ".gitignore", ""},
	{"Taskfile.yml.tmpl", "Taskfile.yml", ""},
	{"README.md.tmpl", "README.md", ""},
	{"dependabot.yml.tmpl", ".github/dependabot.yml", ""},
	{"workflow-github-as-code.yml.tmpl", ".github/workflows/github-as-code.yml", "user"},
	{"workflow-rotate-state-key.yml.tmpl", ".github/workflows/rotate-state-key.yml", "user"},
	{"", "repos/.gitkeep", ""},
	{"", "org/.gitkeep", "org"},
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
	// Every template but the workflow-* ones (a template missing from either
	// set fails ExecuteTemplate below, so none is skipped silently).
	tmpl, err := template.New("").Option("missingkey=error").ParseFS(templates, "templates/[^w]*.tmpl")
	if err != nil {
		return err
	}
	wf, err := template.New("").Option("missingkey=error").Delims("{%", "%}").ParseFS(templates, "templates/"+workflowPrefix+"*.tmpl")
	if err != nil {
		return err
	}
	rendered := map[string][]byte{}
	for _, f := range files {
		if !writes(opts, f.tmpl, f.kind) {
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
			return fmt.Errorf("init: %s: %w", f.path, err)
		}
		rendered[f.path] = b.Bytes()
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

// writes reports whether Init writes the file of template tmpl and kind.
func writes(o InitOptions, tmpl, kind string) bool {
	if kind != "" && kind != o.Kind {
		return false
	}
	return !strings.HasPrefix(tmpl, workflowPrefix) || o.Workflows()
}

func paths(o InitOptions) []string {
	var out []string
	for _, f := range files {
		if writes(o, f.tmpl, f.kind) {
			out = append(out, f.path)
		}
	}
	return out
}
