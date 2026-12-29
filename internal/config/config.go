// Package config loads github-yaml.yaml, the settings file at the root of a
// config repository. Schema-level checking is validate's job; Load only
// refuses what the CLI cannot run without.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// FileName is the config file inside a config repository.
const FileName = "github-yaml.yaml"

var repoNameRe = regexp.MustCompile(`^[-A-Za-z0-9_.]{1,100}$`)

// ValidRepoName fails unless n is a name GitHub accepts for a repository:
// 1-100 ASCII letters, digits, '-', '_' or '.', and not "." or "..". Every
// repository name from a flag or from GitHub goes through it before it is
// used in a file or state path, so a name can never leave repos/ or
// .plans/imports/repos/ (it holds no '/' and is never a dot directory).
func ValidRepoName(n string) error {
	if !repoNameRe.MatchString(n) || n == "." || n == ".." {
		return fmt.Errorf("invalid repository name %q (1-100 of A-Z a-z 0-9 - _ ., not . or ..)", n)
	}
	return nil
}

// Backend is the S3 state backend. Path style and the skip_* flags are set by
// the Terraform runner, not here.
type Backend struct {
	Bucket    string `yaml:"bucket"`
	Endpoint  string `yaml:"endpoint"`
	Region    string `yaml:"region"`
	KeyPrefix string `yaml:"key_prefix"`
	// Lock turns on S3 state locking (use_lockfile). Off by default: it is
	// set only once the lock probe has passed on the state store.
	Lock bool `yaml:"lock"`
}

// State modes (state.mode) and visibility scopes (repos.visibility).
const (
	StateGit = "git" // encrypted state files on a branch of a git repository
	StateS3  = "s3"  // the S3 backend in `backend`; the default

	ScopeAll     = "all" // the default
	ScopePublic  = "public"
	ScopePrivate = "private"
)

// State selects where OpenTofu state lives.
type State struct {
	Mode string `yaml:"mode"` // git | s3; empty means s3
}

// Repos limits which repositories the config repo manages.
type Repos struct {
	Visibility string `yaml:"visibility"` // public | private | all; empty means all
	// Self names more repositories of the owner that are config or state
	// repositories (another config repo and its state repository managed
	// from here). --classify marks any change to one unsafe, as it does for
	// this config repo and its state repository. Refused in scope public,
	// where the state repository name must stay secret.
	Self []string `yaml:"self"`
}

// DefaultRunner is the runs-on label the rendered CI callers use when
// ci.runner is absent.
const DefaultRunner = "ubuntu-latest"

var (
	runnerRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	watchRe  = regexp.MustCompile(`^[-A-Za-z0-9_.]{1,100}/[-A-Za-z0-9_.]+\.ya?ml$`)
)

// ValidRunner refuses a ci.runner CI cannot use: anything but one plain
// label or scale-set name, and the generic self-hosted in any case, since
// runs-on labels match case-insensitively. init checks its --runner with it
// too, since the value is rendered into the callers as one YAML scalar
// (quoted when a plain one would read as another type, such as 123 or on).
func ValidRunner(r string) error {
	if !runnerRe.MatchString(r) || strings.EqualFold(r, "self-hosted") {
		return fmt.Errorf("runner %q must be one runner label or scale-set name (1-100 of A-Z a-z 0-9 . _ -), not self-hosted", r)
	}
	return nil
}

// CI configures the rendered CI callers (init and upgrade). Only state.mode
// git has CI workflows (kind user or org), so ci is refused anywhere else.
// For kind org, ci.runner is required: it is what turns the callers on,
// since an org config repo without it has none; and the scope must be
// private or all, since org CI keeps the state on the config repo's own
// state branch (no separate state repository).
type CI struct {
	// Runner is rendered into each caller's with.runner, which
	// every called job uses as runs-on: a GitHub-hosted label or a runner
	// scale-set name, never the generic label self-hosted.
	Runner string `yaml:"runner"`
	// Watch lists <repo>/<workflow file> of the owner's repositories whose
	// workflow state watch-workflows reports.
	Watch []string `yaml:"watch"`
	// Unsafe is what CI does with an unsafe plan on main: hold (the
	// default; held until a dispatch with its digest) or auto (applied on
	// merge like a safe plan). Rendered into the plan-apply caller's
	// with.unsafe only when auto; refused in scope public.
	Unsafe string `yaml:"unsafe"`
	// DependabotApps makes CI do the Dependabot step (reading a repository's
	// Dependabot file and labels, proposing the file by pull request) with
	// two GitHub Apps of its own, read and write, instead of the tokens the
	// rest of the run uses. Rendered into the plan-apply caller as
	// with.dependabot_apps and the four GHYAML_DEPENDABOT_* secrets.
	DependabotApps bool `yaml:"dependabot_apps"`
	// EngineUpdates is ci.engine_updates: who opens the pull requests that
	// move this config repo to a new engine release. dependabot (the
	// default) leaves the engine to Dependabot's gomod update. updatecli
	// renders the caller of the engine's updater workflow and makes
	// Dependabot ignore exactly the engine module (docs/ci.md#engine-updates).
	EngineUpdates string `yaml:"engine_updates"`
}

// ci.unsafe values.
const (
	UnsafeHold = "hold" // the default
	UnsafeAuto = "auto"
)

// ci.engine_updates values.
const (
	EngineUpdatesDependabot = "dependabot"
	EngineUpdatesUpdatecli  = "updatecli"
)

// Config is a loaded github-yaml.yaml.
type Config struct {
	Owner   string  `yaml:"owner"`
	Kind    string  `yaml:"kind"` // user | org
	EnvFile string  `yaml:"env_file"`
	State   State   `yaml:"state"`
	Repos   Repos   `yaml:"repos"`
	Backend Backend `yaml:"backend"`
	CI      CI      `yaml:"ci"`

	// Dir is the config repository root the file was loaded from.
	Dir string `yaml:"-"`
}

// StateMode is state.mode, or s3 when it is absent, so a config repo
// written for v0.1.x (S3 only, no `state` key) keeps working unchanged.
func (c Config) StateMode() string {
	if c.State.Mode == "" {
		return StateS3
	}
	return c.State.Mode
}

// Scope is repos.visibility, or all when it is absent.
func (c Config) Scope() string {
	if c.Repos.Visibility == "" {
		return ScopeAll
	}
	return c.Repos.Visibility
}

// Runner is ci.runner, or DefaultRunner when it is absent.
func (c Config) Runner() string {
	if c.CI.Runner == "" {
		return DefaultRunner
	}
	return c.CI.Runner
}

// Unsafe is ci.unsafe, or hold when it is absent.
func (c Config) Unsafe() string {
	if c.CI.Unsafe == "" {
		return UnsafeHold
	}
	return c.CI.Unsafe
}

// checkCI refuses a ci block CI cannot use: a runner that is not one plain
// label (or is the generic self-hosted, in any case, as runs-on labels
// match case-insensitively), a watch entry that is not
// <repo>/<file>.yml or .yaml of a valid repository name, ci outside state.mode
// git, an org ci without ci.runner or in scope public, a ci.unsafe other
// than hold or auto, and ci.unsafe auto in scope public (a public config
// repo keeps the apply-review reviewer for its unsafe plans).
// present says whether ci.unsafe is in the file, so an explicit empty
// value is refused rather than read as the default.
func (c Config) checkCI(unsafePresent, engineUpdatesPresent bool) error {
	if engineUpdatesPresent && c.CI.EngineUpdates != EngineUpdatesDependabot && c.CI.EngineUpdates != EngineUpdatesUpdatecli {
		return fmt.Errorf("config: %s: ci.engine_updates must be %q or %q, got %q", FileName, EngineUpdatesDependabot, EngineUpdatesUpdatecli, c.CI.EngineUpdates)
	}
	if c.StateMode() != StateGit {
		return fmt.Errorf("config: %s: ci is only for kind user or org with state.mode git (kind %s, state.mode %s); a config repo in state.mode s3 runs locally only", FileName, c.Kind, c.StateMode())
	}
	if c.Kind == "org" && c.CI.Runner == "" {
		return fmt.Errorf("config: %s: ci.runner is required for kind org: it turns on the CI callers", FileName)
	}
	if c.Kind == "org" && c.Scope() == ScopePublic {
		return fmt.Errorf("config: %s: ci for kind org is only for repos.visibility private or all: its CI keeps the state on this repository's own state branch", FileName)
	}
	if r := c.CI.Runner; r != "" {
		if err := ValidRunner(r); err != nil {
			return fmt.Errorf("config: %s: ci.%w", FileName, err)
		}
	}
	seen := map[string]bool{}
	for _, w := range c.CI.Watch {
		repo, _, _ := strings.Cut(w, "/")
		if !watchRe.MatchString(w) || ValidRepoName(repo) != nil {
			return fmt.Errorf("config: %s: ci.watch entry %q must be <repo>/<workflow>.yml or .yaml in the owner's account", FileName, w)
		}
		if seen[w] {
			return fmt.Errorf("config: %s: ci.watch lists %q twice", FileName, w)
		}
		seen[w] = true
	}
	if unsafePresent && c.CI.Unsafe != UnsafeHold && c.CI.Unsafe != UnsafeAuto {
		return fmt.Errorf("config: %s: ci.unsafe must be %q or %q, got %q", FileName, UnsafeHold, UnsafeAuto, c.CI.Unsafe)
	}
	if c.Unsafe() == UnsafeAuto && c.Scope() == ScopePublic {
		return fmt.Errorf("config: %s: ci.unsafe auto is refused in repos.visibility public: a public config repo keeps the required reviewer of environment apply-review for its unsafe plans", FileName)
	}
	return nil
}

// hasKey reports whether the mapping node m holds key.
func hasKey(m *yaml.Node, key string) bool {
	if m.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return true
		}
	}
	return false
}

// Load reads dir/github-yaml.yaml and applies the env_file default. The
// backend.* keys are required in state mode s3 and refused in git mode.
func Load(dir string) (Config, error) {
	var c Config
	var raw struct {
		// Not pointers: a pointer stays nil for a bare `ci:` (null), which
		// would then pass where `ci: {}` is refused. A Node is filled for
		// any present key, so Kind is zero only when the key is absent.
		Backend yaml.Node `yaml:"backend"`
		CI      yaml.Node `yaml:"ci"`
	}
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("config: %s: %w", FileName, err)
	}
	if err := yaml.Unmarshal(b, &raw); err != nil {
		return Config{}, fmt.Errorf("config: %s: %w", FileName, err)
	}
	c.Dir = dir
	if c.EnvFile == "" {
		c.EnvFile = "op.env"
	}
	switch c.StateMode() {
	case StateS3, StateGit:
	default:
		return Config{}, fmt.Errorf("config: %s: state.mode must be %q or %q, got %q", FileName, StateGit, StateS3, c.State.Mode)
	}
	switch c.Scope() {
	case ScopeAll, ScopePublic, ScopePrivate:
	default:
		return Config{}, fmt.Errorf("config: %s: repos.visibility must be %q, %q or %q, got %q", FileName, ScopePublic, ScopePrivate, ScopeAll, c.Repos.Visibility)
	}
	if c.Scope() == ScopePublic && c.StateMode() != StateGit {
		// A public config repo keeps its state, and unsupported.txt, in a
		// separate private repository (an error since v0.3.0).
		return Config{}, fmt.Errorf("config: %s: repos.visibility public needs state.mode git (state.mode is %s): a public config repo keeps its state in a separate private repository", FileName, c.StateMode())
	}
	if len(c.Repos.Self) > 0 && c.Scope() == ScopePublic {
		return Config{}, errors.New("config: " + FileName + ": repos.self is refused in repos.visibility public (the state repository name must stay secret)")
	}
	for _, n := range c.Repos.Self {
		if err := ValidRepoName(n); err != nil {
			return Config{}, fmt.Errorf("config: %s: repos.self: %w", FileName, err)
		}
	}
	if c.StateMode() == StateGit && raw.Backend.Kind != 0 {
		return Config{}, errors.New("config: backend is only for state.mode s3 (" + FileName + " sets state.mode git)")
	}
	required := map[string]string{"owner": c.Owner, "kind": c.Kind}
	if c.StateMode() == StateS3 {
		maps.Copy(required, map[string]string{
			"backend.bucket": c.Backend.Bucket, "backend.endpoint": c.Backend.Endpoint,
			"backend.region": c.Backend.Region, "backend.key_prefix": c.Backend.KeyPrefix,
		})
	}
	var missing []string
	for name, v := range required {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return Config{}, fmt.Errorf("config: %s: missing %v", FileName, missing)
	}
	if c.Kind != "user" && c.Kind != "org" {
		return Config{}, errors.New("config: " + FileName + `: kind must be "user" or "org"`)
	}
	if raw.CI.Kind != 0 {
		if err := c.checkCI(hasKey(&raw.CI, "unsafe"), hasKey(&raw.CI, "engine_updates")); err != nil {
			return Config{}, err
		}
	}
	return c, nil
}
