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

// Config is a loaded github-yaml.yaml.
type Config struct {
	Owner   string  `yaml:"owner"`
	Kind    string  `yaml:"kind"` // user | org
	EnvFile string  `yaml:"env_file"`
	State   State   `yaml:"state"`
	Repos   Repos   `yaml:"repos"`
	Backend Backend `yaml:"backend"`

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

// Load reads dir/github-yaml.yaml and applies the env_file default. The
// backend.* keys are required in state mode s3 and refused in git mode, and
// repos.visibility public requires state mode git.
func Load(dir string) (Config, error) {
	var c Config
	var raw struct {
		Backend *yaml.Node `yaml:"backend"`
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
	if c.StateMode() == StateGit && raw.Backend != nil {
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
	return c, nil
}
