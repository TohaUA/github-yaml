package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// labelsFake serves acme-org/demo's labels and records every request; a
// PATCH .../labels/<name> renames that label.
type labelsFake struct {
	mu     sync.Mutex
	labels []string
	reqs   []string
	bodies []string
}

func newLabelsFake(t *testing.T, labels ...string) *labelsFake {
	t.Helper()
	f := &labelsFake{labels: labels}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		f.reqs = append(f.reqs, r.Method+" "+r.URL.EscapedPath())
		f.bodies = append(f.bodies, string(b))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme-org/demo/labels":
			var out []map[string]string
			for _, l := range f.labels {
				out = append(out, map[string]string{"name": l, "color": "d73a4a"})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/acme-org/demo/labels/"):
			old := strings.TrimPrefix(r.URL.Path, "/repos/acme-org/demo/labels/")
			var req struct {
				NewName string `json:"new_name"`
			}
			_ = json.Unmarshal(b, &req)
			for i, l := range f.labels {
				if l == old {
					f.labels[i] = req.NewName
				}
			}
			fmt.Fprintf(w, `{"name":%q}`, req.NewName)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	return f
}

func (f *labelsFake) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		if !strings.HasPrefix(r, "GET ") {
			out = append(out, r)
		}
	}
	return out
}

const labelsYAML = `# The demo repository.
description: d
labels:
  # Bugs, from the issue form.
  Good First Issue: {color: 7057ff} # newcomers
  bug:
    color: d73a4a # red
    description: Something isn't working
  docs: {color: "0075ca"}
`

// label-rename refuses, before any write and with the YAML untouched, when
// the old name is not a live label, when the new one is, and when the repo
// file does not declare the old name or already declares the new one.
func TestLabelRename_RefusesWhenFromNotLive(t *testing.T) {
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + labelsYAML})
	path := filepath.Join(dir, "repos", "demo.yaml")
	before := readFile(t, path)
	for _, tc := range []struct {
		live     []string
		from, to string
		want     string
	}{
		{[]string{"docs"}, "bug", "defect", "label bug is not live on acme-org/demo"},
		{[]string{"bug", "Defect"}, "bug", "defect", "label Defect is live on acme-org/demo"},
		{[]string{"bug", "wontfix"}, "wontfix", "invalid", "repos/demo.yaml declares no label wontfix"},
		{[]string{"bug", "docs"}, "bug", "docs", "label docs is live on acme-org/demo"},
	} {
		f := newLabelsFake(t, tc.live...)
		code, _, errs := do("label-rename", "--dir", dir, "--repo", "demo", "--from", tc.from, "--to", tc.to)
		if code != exitError || !strings.Contains(errs, tc.want) {
			t.Errorf("%s -> %s (live %q): code %d stderr %q, want %q", tc.from, tc.to, tc.live, code, errs, tc.want)
		}
		if w := f.writes(); len(w) != 0 {
			t.Errorf("%s -> %s: writes %q", tc.from, tc.to, w)
		}
		if got := readFile(t, path); got != before {
			t.Errorf("%s -> %s: repos/demo.yaml changed:\n%s", tc.from, tc.to, got)
		}
	}
	// The new name may not be declared already, live or not.
	f := newLabelsFake(t, "bug")
	if code, _, errs := do("label-rename", "--dir", dir, "--repo", "demo", "--from", "bug", "--to", "docs"); code != exitError || !strings.Contains(errs, "already declares") {
		t.Errorf("declared target: code %d stderr %q", code, errs)
	}
	if w := f.writes(); len(w) != 0 {
		t.Errorf("declared target: writes %q", w)
	}
	// Usage errors.
	if code, _, _ := do("label-rename", "--dir", dir, "--repo", "demo", "--from", "bug"); code != exitError {
		t.Errorf("missing --to: code %d", code)
	}
}

// label-rename renames the live label through the REST API (issues keep it)
// and then the key in repos/<repo>.yaml, changing nothing else in the file:
// comments, flow style and quoting stay.
func TestLabelRename_KeepsYAMLComments(t *testing.T) {
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + labelsYAML})
	path := filepath.Join(dir, "repos", "demo.yaml")
	f := newLabelsFake(t, "bug", "Good First Issue", "docs")

	code, out, errs := do("label-rename", "--dir", dir, "--repo", "demo", "--from", "bug", "--to", "type: bug")
	if code != 0 {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errs)
	}
	if w := f.writes(); len(w) != 1 || w[0] != "PATCH /repos/acme-org/demo/labels/bug" {
		t.Fatalf("writes %q", w)
	}
	if b := f.bodies[len(f.bodies)-1]; b != `{"new_name":"type: bug"}` {
		t.Fatalf("PATCH body %q", b)
	}
	want := fmt.Sprintf(hdr, "repo") + strings.Replace(labelsYAML, "\n  bug:\n", "\n  'type: bug':\n", 1)
	if got := readFile(t, path); got != want {
		t.Fatalf("repos/demo.yaml\n%s\nwant\n%s", got, want)
	}

	// A flow-style key with spaces, renamed by case only (GitHub names are
	// case-insensitive, so the new spelling is the same live label).
	code, _, errs = do("label-rename", "--dir", dir, "--repo", "demo", "--from", "Good First Issue", "--to", "good first issue")
	if code != 0 {
		t.Fatalf("case rename: code %d stderr %q", code, errs)
	}
	if w := f.writes(); len(w) != 2 || w[1] != "PATCH /repos/acme-org/demo/labels/Good%20First%20Issue" {
		t.Fatalf("writes %q", w)
	}
	want = strings.Replace(want, "  Good First Issue: {color: 7057ff} # newcomers", "  good first issue: {color: 7057ff} # newcomers", 1)
	if got := readFile(t, path); got != want {
		t.Fatalf("after the case rename\n%s\nwant\n%s", got, want)
	}
	if code, out, errs := do("validate", "--dir", dir); code != 0 {
		t.Fatalf("validate after rename: %d %q %q", code, out, errs)
	}
}
