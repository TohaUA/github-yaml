package main

import (
	"os"
	"testing"
)

// TestMain clears CI so the tests behave the same on a laptop and on a CI
// runner, which sets CI=true: with CI=true and no op.env, --secrets defaults
// to env and every command would need GitHub credentials in the environment.
// Tests that exercise the CI default set CI themselves with t.Setenv.
func TestMain(m *testing.M) {
	os.Unsetenv("CI")
	os.Exit(m.Run())
}
