package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/TohaUA/github-yaml/internal/config"
)

// InOpEnv marks a process that already runs inside `op run`.
const InOpEnv = "GITHUB_YAML_IN_OP"

// Hooks for tests: the executable and arguments EnsureInOp re-executes.
var (
	reexecExe  = os.Executable
	reexecArgs = func() []string { return os.Args[1:] }
)

// EnsureInOp makes the CLI run inside exactly one `op run`. Unless
// GITHUB_YAML_IN_OP is exactly "1", it runs
//
//	op run --env-file=<cfg.Dir>/<cfg.EnvFile> -- <self> <same args>
//
// with GITHUB_YAML_IN_OP=1, waits for it and returns reexeced=true; err is
// the child's failure (see ExitCode). Inside one it returns false, nil and
// the caller does the work; every Terraform child inherits that environment,
// so one invocation costs one 1Password request however many stacks it runs.
//
// The child is started with exec.Command and inherits stdin, stdout and
// stderr, rather than replacing this process with syscall.Exec: the same
// path works on every OS and in tests.
//
// With GITHUB_YAML_SOUND=1, `afplay /System/Library/Sounds/Glass.aiff` runs
// first so an unattended 1Password prompt is noticed; it is skipped when
// afplay is not on PATH, and its errors are ignored.
func EnsureInOp(cfg config.Config) (reexeced bool, err error) {
	if os.Getenv(InOpEnv) == "1" { // exactly 1; any other value re-executes
		return false, nil
	}
	envFile := cfg.EnvFile
	if !filepath.IsAbs(envFile) {
		dir, err := filepath.Abs(cfg.Dir)
		if err != nil {
			return false, fmt.Errorf("runner: %w", err)
		}
		envFile = filepath.Join(dir, envFile)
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
	cmd.Env = append(os.Environ(), InOpEnv+"=1")
	if err := cmd.Run(); err != nil {
		return true, fmt.Errorf("runner: op run: %w", err)
	}
	return true, nil
}

// ExitCode is the exit status to return for an EnsureInOp error: the
// child's own code when it exited non-zero, 2 for any other failure, 0 for
// nil.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return 2
}
