// Package config loads github-yaml.yaml, the settings file at the root of a
// config repository. Schema-level checking is validate's job; Load only
// refuses what the CLI cannot run without.
package config

import (
	"bytes"
	"errors"
	"fmt"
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

// Config is a loaded github-yaml.yaml.
type Config struct {
	Owner   string  `yaml:"owner"`
	Kind    string  `yaml:"kind"` // user | org
	EnvFile string  `yaml:"env_file"`
	Backend Backend `yaml:"backend"`

	// Dir is the config repository root the file was loaded from.
	Dir string `yaml:"-"`
}

// Load reads dir/github-yaml.yaml and applies the env_file default.
func Load(dir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("config: %s: %w", FileName, err)
	}
	c.Dir = dir
	if c.EnvFile == "" {
		c.EnvFile = "op.env"
	}
	var missing []string
	for name, v := range map[string]string{
		"owner": c.Owner, "kind": c.Kind,
		"backend.bucket": c.Backend.Bucket, "backend.endpoint": c.Backend.Endpoint,
		"backend.region": c.Backend.Region, "backend.key_prefix": c.Backend.KeyPrefix,
	} {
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
