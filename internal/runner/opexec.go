package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
)

// InOpEnv marks a process that already runs inside `op run`.
const InOpEnv = "GITHUB_YAML_IN_OP"

// opMarkerEnv names a file EnsureInOp creates before `op run` and the
// re-executed github-yaml removes as it starts (clearOpMarker, from init).
// A file still there when op exits non-zero means op failed before
// github-yaml ran, so op's failure is the one to report.
const opMarkerEnv = "GITHUB_YAML_OP_MARKER"

// opMarkerPattern is the os.CreateTemp pattern of the marker, which
// EnsureInOp creates in os.TempDir(); os.CreateTemp replaces the "*" with
// decimal digits.
const opMarkerPattern = "github-yaml-op-*"

func init() { clearOpMarker() }

// opMarkerName matches the base name os.CreateTemp gives opMarkerPattern.
var opMarkerName = regexp.MustCompile(`^` + strings.TrimSuffix(opMarkerPattern, "*") + `[0-9]+$`)

// clearOpMarker removes the file opMarkerEnv names, if set and only if it
// can be EnsureInOp's marker (isOpMarker), and unsets the variable either
// way, so the OpenTofu children never see it.
func clearOpMarker() {
	if m := os.Getenv(opMarkerEnv); m != "" && isOpMarker(m) {
		_ = os.Remove(m)
	}
	_ = os.Unsetenv(opMarkerEnv)
}

// isOpMarker reports whether path is a regular file (not a directory or a
// symlink) directly in os.TempDir() whose name matches opMarkerName: the
// only kind of file EnsureInOp creates. Any other path a stray or hostile
// GITHUB_YAML_OP_MARKER names is left alone.
func isOpMarker(path string) bool {
	if !filepath.IsAbs(path) || filepath.Dir(path) != filepath.Clean(os.TempDir()) || !opMarkerName.MatchString(filepath.Base(path)) {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// opHint ends every *OpRunError.
const opHint = "pass --secrets env to take credentials from the environment"

// OpRunError is an `op run` that failed before github-yaml ran inside it:
// op could not start (Started false; not on PATH, say), or op exited
// non-zero without starting it (not signed in, a bad op:// reference).
// Nothing else reports it, so the CLI prints it; ExitCode gives 2 (a
// runtime error) whatever op's own code, since 1 means findings.
type OpRunError struct {
	Started bool
	Err     error
}

func (e *OpRunError) Error() string {
	if !e.Started {
		return fmt.Sprintf("runner: op run could not start: %v; install the 1Password CLI (op), or %s", e.Err, opHint)
	}
	return fmt.Sprintf("runner: op run failed before github-yaml started (%v); fix the 1Password CLI (op) error above, or %s", e.Err, opHint)
}

func (e *OpRunError) Unwrap() error { return e.Err }

// Hooks for tests: the executable and arguments EnsureInOp re-executes.
var (
	reexecExe  = os.Executable
	reexecArgs = func() []string { return os.Args[1:] }
)

// Values of the --secrets flag.
const (
	SecretsOp  = "op"  // re-execute under `op run --env-file`
	SecretsEnv = "env" // credentials are already in the environment
)

// SecretsFromEnv reports whether credentials come from the environment
// rather than from `op run` (the --secrets flag, design section 6 "Engine
// secrets mode"). flag "env" means yes and "op" no; an empty flag means yes
// only when CI is exactly "true" and the config's env file does not exist,
// so a CI job needs no flag and a local run keeps using op. Any other flag
// value is an error.
func SecretsFromEnv(cfg config.Config, flag string) (bool, error) {
	switch flag {
	case SecretsEnv:
		return true, nil
	case SecretsOp:
		return false, nil
	case "":
	default:
		return false, fmt.Errorf("runner: --secrets must be %s or %s, got %q", SecretsOp, SecretsEnv, flag)
	}
	if os.Getenv("CI") != "true" {
		return false, nil
	}
	envFile, err := envFilePath(cfg)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(envFile); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("runner: env file: %w", err)
	}
	return true, nil
}

// envFilePath is cfg.EnvFile, resolved against cfg.Dir when relative.
func envFilePath(cfg config.Config) (string, error) {
	if filepath.IsAbs(cfg.EnvFile) {
		return cfg.EnvFile, nil
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	return filepath.Join(dir, cfg.EnvFile), nil
}

// requiredEnv is the environment a run in env mode needs: the GitHub
// credential the OpenTofu children use (GITHUB_TOKEN for a user owner, the
// three GitHub App variables for an org, see childEnv), and in state mode
// git the token git clones and pushes the state branch with (GITHUB_TOKEN,
// statestore; for an org in CI an installation token of its App) and the
// state key.
func requiredEnv(cfg config.Config) []string {
	var names []string
	if cfg.Kind == "org" {
		names = []string{"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE"}
		if cfg.StateMode() == config.StateGit {
			names = append(names, "GITHUB_TOKEN")
		}
	} else {
		names = []string{"GITHUB_TOKEN"}
	}
	if cfg.StateMode() == config.StateGit {
		names = append(names, EnvStateKey)
	}
	return names
}

// requiredEnvFor is requiredEnv for the command cmd (the CLI's command
// name, "" for none). An org in state mode git needs only GITHUB_TOKEN and
// the state key for rekey and `state push`: neither starts the GitHub
// provider, so neither needs the App's variables. Rekey runs OpenTofu in a
// temporary root holding only backend.tf (stateRoot), and `state push` runs
// no OpenTofu at all; both only clone and push the state branch with
// GITHUB_TOKEN and read the state repository's visibility with it. An org
// can then rotate its state key, or recover a push, in CI without its App.
// `plans pack` and `plans unpack` need nothing here in any kind or state
// mode: they touch neither GitHub nor the state, and read the state key
// themselves, refusing (exit 1, naming the variable) when it is missing.
func requiredEnvFor(cfg config.Config, cmd string) []string {
	if cmd == "plans pack" || cmd == "plans unpack" {
		return nil
	}
	if cfg.Kind == "org" && cfg.StateMode() == config.StateGit && (cmd == "rekey" || cmd == "state push") {
		return []string{"GITHUB_TOKEN", EnvStateKey}
	}
	return requiredEnv(cfg)
}

// EnsureInOp is EnsureInOpFor with no command: the full requiredEnv.
func EnsureInOp(cfg config.Config, fromEnv bool) (reexeced bool, err error) {
	return EnsureInOpFor(cfg, fromEnv, "")
}

// EnsureInOpFor makes the CLI run inside exactly one `op run`, or, with
// fromEnv (SecretsFromEnv), checks that the environment already holds the
// credentials that command needs (requiredEnvFor; "" is every credential)
// and returns false, nil without executing anything. A missing or empty
// variable is named in the error; no value ever is.
//
// Without fromEnv, unless GITHUB_YAML_IN_OP is exactly "1", it runs
//
//	op run --env-file=<cfg.Dir>/<cfg.EnvFile> -- <self> <same args>
//
// with GITHUB_YAML_IN_OP=1, waits for it and returns reexeced=true; err is
// the child's failure (see ExitCode), or an *OpRunError when op could not
// start or exited before the child started. Inside one it returns false, nil and
// the caller does the work; every OpenTofu child inherits that environment,
// so one invocation costs one 1Password request however many stacks it runs.
//
// The child is started with exec.Command and inherits stdin, stdout and
// stderr, rather than replacing this process with syscall.Exec: the same
// path works on every OS and in tests.
//
// With GITHUB_YAML_SOUND=1, `afplay /System/Library/Sounds/Glass.aiff` runs
// first so an unattended 1Password prompt is noticed; it is skipped when
// afplay is not on PATH, and its errors are ignored.
func EnsureInOpFor(cfg config.Config, fromEnv bool, command string) (reexeced bool, err error) {
	if fromEnv {
		var missing []string
		for _, k := range requiredEnvFor(cfg, command) {
			if os.Getenv(k) == "" {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return false, fmt.Errorf("runner: secrets from the environment (--secrets env): %s not set", strings.Join(missing, ", "))
		}
		return false, nil
	}
	if os.Getenv(InOpEnv) == "1" { // exactly 1; any other value re-executes
		return false, nil
	}
	envFile, err := envFilePath(cfg)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(envFile); err != nil {
		return false, fmt.Errorf("runner: env file: %w", err)
	}
	self, err := reexecExe()
	if err != nil {
		return false, fmt.Errorf("runner: locate own executable: %w", err)
	}
	if os.Getenv("GITHUB_YAML_SOUND") == "1" {
		if p, err := exec.LookPath("afplay"); err == nil {
			_ = exec.Command(p, "/System/Library/Sounds/Glass.aiff").Run()
		}
	}
	args := append([]string{"run", "--env-file=" + envFile, "--", self}, reexecArgs()...)
	cmd := exec.Command("op", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	marker, err := os.CreateTemp("", opMarkerPattern)
	if err != nil {
		return false, fmt.Errorf("runner: op run marker: %w", err)
	}
	_ = marker.Close()
	defer os.Remove(marker.Name())
	cmd.Env = append(os.Environ(), InOpEnv+"=1", opMarkerEnv+"="+marker.Name())
	if err := cmd.Start(); err != nil {
		return true, &OpRunError{Err: err}
	}
	if err := cmd.Wait(); err != nil {
		if _, serr := os.Stat(marker.Name()); serr == nil {
			return true, &OpRunError{Started: true, Err: err}
		}
		return true, fmt.Errorf("runner: op run: %w", err)
	}
	return true, nil
}

// ExitCode is the exit status to return for an EnsureInOp error: 2 for an
// *OpRunError (op's own code, often 1, would read as findings), the child's
// own code when it exited non-zero, 2 for any other failure, 0 for nil.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var oe *OpRunError
	if errors.As(err, &oe) {
		return 2
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return 2
}
