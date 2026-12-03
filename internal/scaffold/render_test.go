package scaffold

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// A managed file's first line names the engine version and the sha256 of
// every byte below it (docs/upgrading.md#what-upgrade-writes), so upgrade
// can tell a file it rendered from a hand-edited one.
func TestRenderHeader(t *testing.T) {
	body := "# change github-yaml.yaml `ci:` and run `go tool github-yaml upgrade`.\nname: x\non:\n  push:\n"
	stamped := stampHeader([]byte(body), "v0.3.0")
	first, rest, ok := strings.Cut(string(stamped), "\n")
	if !ok || rest != body {
		t.Fatalf("stampHeader changed the body:\n%s", stamped)
	}
	sum := sha256.Sum256([]byte(body))
	if want := "# Managed by github-yaml v0.3.0 (render sha256:" + hex.EncodeToString(sum[:]) + "). Do not edit:"; first != want {
		t.Errorf("line 1 = %q, want %q", first, want)
	}
	if m, ok := checkHeader(stamped); !m || !ok {
		t.Errorf("checkHeader(stamped) = (%v, %v), want (true, true)", m, ok)
	}
	// Stamping a stamped file replaces line 1 rather than adding one, so a
	// re-render gives the same bytes.
	if again := stampHeader(stamped, "v0.3.0"); string(again) != string(stamped) {
		t.Errorf("restamping changed the file:\n%s", again)
	}
	if other := stampHeader(stamped, "v0.3.1"); !strings.HasPrefix(string(other), "# Managed by github-yaml v0.3.1 (render sha256:") || strings.Count(string(other), headerPrefix) != 1 {
		t.Errorf("restamping with another version:\n%s", other)
	}
	// Any byte below line 1 changed, added or removed breaks the hash.
	for i := len(first) + 1; i < len(stamped); i++ {
		b := []byte(string(stamped))
		b[i] ^= 0x01
		if m, ok := checkHeader(b); !m || ok {
			t.Fatalf("byte %d flipped: checkHeader = (%v, %v), want (true, false)", i, m, ok)
		}
	}
	for name, b := range map[string]string{
		"appended":     string(stamped) + "\n",
		"line removed": strings.TrimSuffix(string(stamped), "  push:\n"),
	} {
		if m, ok := checkHeader([]byte(b)); !m || ok {
			t.Errorf("%s: checkHeader = (%v, %v), want (true, false)", name, m, ok)
		}
	}
	// A broken or forged first line is managed but not intact.
	for name, b := range map[string]string{
		"short hash": "# Managed by github-yaml v0.3.0 (render sha256:abc). Do not edit:\n" + body,
		"no hash":    "# Managed by github-yaml v0.3.0. Do not edit:\n" + body,
		"upper hash": strings.Replace(string(stamped), hex.EncodeToString(sum[:]), strings.ToUpper(hex.EncodeToString(sum[:])), 1),
		"no newline": "# Managed by github-yaml v0.3.0 (render sha256:" + hex.EncodeToString(sum[:]) + "). Do not edit:",
	} {
		if m, ok := checkHeader([]byte(b)); !m || ok {
			t.Errorf("%s: checkHeader = (%v, %v), want (true, false)", name, m, ok)
		}
	}
	// A file without the prefix is not managed.
	for _, b := range []string{body, "", "version: 2\n", " # Managed by github-yaml v0.3.0 (render sha256:x). Do not edit:\n"} {
		if m, ok := checkHeader([]byte(b)); m || ok {
			t.Errorf("checkHeader(%q) = (%v, %v), want (false, false)", b, m, ok)
		}
	}
}
