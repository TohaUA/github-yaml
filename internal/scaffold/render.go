package scaffold

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// headerPrefix starts line 1 of every file init and upgrade manage
// (docs/upgrading.md#what-upgrade-writes).
const headerPrefix = "# Managed by github-yaml "

// managedFiles are the config-repo files upgrade re-renders: the caller
// workflows and dependabot.yml. A config repo has them only where it has
// callers (InitOptions.Workflows: kind user with state git, kind org with
// state git, ci.runner and a scope other than public), and then all of
// them: since v0.5.0 rotate-state-key.yml and adopt.yml exist for both
// kinds, and adopt.yml in scope public too.
var managedFiles = []string{
	".github/workflows/github-as-code.yml",
	".github/workflows/rotate-state-key.yml",
	".github/workflows/adopt.yml",
	".github/workflows/updatecli-engine.yml",
	".github/dependabot.yml",
}

// headerRe is a well-formed line 1 of a managed file.
var headerRe = regexp.MustCompile(`^# Managed by github-yaml (\S+) \(render sha256:([0-9a-f]{64})\)\. Do not edit:$`)

// renderHash is the sha256 of body, in lowercase hex.
func renderHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// stampHeader sets line 1 of b to the managed header for version: it
// replaces a line 1 that starts with headerPrefix and adds one otherwise.
// The hash covers every byte after that line's newline, since a hash cannot
// cover the line that holds it.
func stampHeader(b []byte, version string) []byte {
	body := b
	if bytes.HasPrefix(b, []byte(headerPrefix)) {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			body = b[i+1:]
		} else {
			body = nil
		}
	}
	out := []byte(headerPrefix + version + " (render sha256:" + renderHash(body) + "). Do not edit:\n")
	return append(out, body...)
}

// checkHeader reports whether b is a managed file (line 1 starts with
// headerPrefix) and, if so, whether it is intact: line 1 is well formed and
// its hash equals the sha256 of every byte below it.
func checkHeader(b []byte) (managed, intact bool) {
	if !bytes.HasPrefix(b, []byte(headerPrefix)) {
		return false, false
	}
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		return true, false
	}
	m := headerRe.FindSubmatch(b[:i])
	if m == nil {
		return true, false
	}
	return true, string(m[2]) == renderHash(b[i+1:])
}
