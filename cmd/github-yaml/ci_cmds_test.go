package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// adoptServer answers /user, the owner listing and GET /repos/example-user/<n>
// for each entry of repos (name -> JSON object); any other path is a 404.
// It returns the requested paths.
func adoptServer(t *testing.T, listing []string, repos map[string]string) func() []string {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		switch {
		case r.URL.Path == "/user":
			fmt.Fprint(w, `{"login":"example-user"}`)
			return
		case r.URL.Path == "/user/repos":
			var items []string
			for _, n := range listing {
				vis := "private"
				if n == "pub" {
					vis = "public"
				}
				items = append(items, fmt.Sprintf(`{"name":%q,"owner":{"login":"example-user"},"visibility":%q}`, n, vis))
			}
			fmt.Fprint(w, "["+strings.Join(items, ",")+"]")
			return
		}
		if n, ok := strings.CutPrefix(r.URL.Path, "/repos/example-user/"); ok {
			if body, ok := repos[n]; ok {
				fmt.Fprint(w, body)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	return func() []string { return slices.Clone(seen) }
}

func liveRepo(name, owner, vis string) string {
	return fmt.Sprintf(`{"name":%q,"owner":{"login":%q},"visibility":%q}`, name, owner, vis)
}

// adoptLive is what GitHub answers for each name in the table below.
var adoptLive = map[string]string{
	"web":      liveRepo("web", "example-user", "private"),
	"api":      liveRepo("api", "example-user", "private"),
	"existing": liveRepo("existing", "example-user", "private"),
	"Web":      liveRepo("web", "example-user", "private"),
	"foreign":  liveRepo("foreign", "other-user", "private"),
	"pub":      liveRepo("pub", "example-user", "public"),
	"old":      liveRepo("renamed", "example-user", "private"),
}

func TestAdoptNames(t *testing.T) {
	var many, manyListed []string
	for i := range 21 {
		many = append(many, fmt.Sprintf("r%02d", i))
		manyListed = append(manyListed, fmt.Sprintf("m%02d", i))
	}
	for _, tc := range []struct {
		name    string
		files   []string // repos/<f>.yaml that exist
		listing []string // the owner's repositories (for missing)
		arg     string
		code    int
		out     []string
		errs    []string // each must appear on stderr
	}{
		{name: "trim and dedupe (Review Focus 3)", arg: "  web   api \n web\n", code: 0, out: []string{"api", "web"}},
		{name: "shell metacharacters", arg: "a;b", code: 1, errs: []string{`adopt-check: invalid repository name "a;b"`}},
		{name: "path traversal", arg: "../x", code: 1, errs: []string{`adopt-check: invalid repository name "../x"`}},
		{name: "21 names", arg: strings.Join(many, " "), code: 1, errs: []string{"adopt-check: at most 20 names in one run, got 21"}},
		{name: "existing file", files: []string{"existing"}, arg: "existing", code: 1, errs: []string{"adopt-check: existing: repos/existing.yaml already exists"}},
		{name: "case variant of an existing file", files: []string{"web"}, arg: "Web", code: 1, errs: []string{"adopt-check: Web: repos/web.yaml already names it (names compare ignoring case)"}},
		{name: "case variants in the input", arg: "web Web", code: 1, errs: []string{"adopt-check: Web and web name the same repository (names compare ignoring case)"}},
		{name: "foreign owner", arg: "foreign", code: 1, errs: []string{"adopt-check: foreign: GitHub reports owner other-user, not example-user (transferred or redirected)"}},
		{name: "renamed (redirect)", arg: "old", code: 1, errs: []string{"adopt-check: old: GitHub names it renamed (renamed or redirected); pass that name"}},
		{name: "not found", arg: "gone", code: 1, errs: []string{"adopt-check: gone: not found on GitHub"}},
		{name: "public in a private-scope config", arg: "pub", code: 1, errs: []string{"adopt-check: pub: its visibility is public; this config repo manages private repositories (repos.visibility)"}},
		{name: "every refusal is reported", files: []string{"existing"}, arg: "gone a;b existing web", code: 1, errs: []string{
			`invalid repository name "a;b"`, "existing: repos/existing.yaml already exists", "gone: not found on GitHub"}},
		{name: "missing", files: []string{"existing"}, listing: []string{"existing", "web", "api", "pub"}, arg: " missing ", code: 0, out: []string{"api", "web"}},
		{name: "missing with none left", files: []string{"existing"}, listing: []string{"existing"}, arg: "missing", code: 0},
		{name: "missing, case variant listed", files: []string{"web"}, listing: []string{"Web", "api"}, arg: "missing", code: 1, errs: []string{"adopt-check: Web: repos/web.yaml already names it (names compare ignoring case)"}},
		{name: "missing over 20", listing: manyListed, arg: "missing", code: 1, errs: []string{"adopt-check: 21 repositories are missing, at most 20 are adopted in one run; pass names explicitly"}},
		{name: "missing mixed with names", arg: "missing web", code: 1, errs: []string{"adopt-check: missing must be the only word"}},
		{name: "empty", arg: " \n ", code: 2, errs: []string{"adopt-check: --repos is empty"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adoptServer(t, tc.listing, adoptLive)
			files := map[string]string{}
			for _, f := range tc.files {
				files["repos/"+f+".yaml"] = fmt.Sprintf(hdr, "repo") + "visibility: private\n"
			}
			dir := privateUserTree(t, files, "")
			code, out, errs := do("adopt-check", "--dir", dir, "--repos", tc.arg)
			var want string
			if len(tc.out) > 0 {
				want = strings.Join(tc.out, "\n") + "\n"
			}
			if code != tc.code || out != want {
				t.Fatalf("code %d stdout %q stderr %q; want code %d stdout %q", code, out, errs, tc.code, want)
			}
			for _, e := range tc.errs {
				if !strings.Contains(errs, e) {
					t.Errorf("stderr %q lacks %q", errs, e)
				}
			}
			if tc.code == 1 {
				for _, l := range strings.Split(strings.TrimSuffix(errs, "\n"), "\n") {
					if !strings.HasPrefix(l, "adopt-check: ") {
						t.Errorf("stderr line %q lacks the adopt-check: prefix", l)
					}
				}
			}
			if e, _ := os.ReadDir(filepath.Join(dir, "repos")); len(e) != len(tc.files) {
				t.Errorf("repos/ changed: %v", e)
			}
		})
	}
}

// A name that fails a local check is never sent to GitHub.
func TestAdoptNames_InvalidNameNotRequested(t *testing.T) {
	seen := adoptServer(t, nil, adoptLive)
	dir := privateUserTree(t, map[string]string{}, "")
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ghapi.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adoptNames(context.Background(), c, cfg, dir, "../x web"); err == nil {
		t.Fatal("no error")
	}
	for _, p := range seen() {
		if strings.Contains(p, "..") || strings.Contains(p, "%2E") {
			t.Errorf("requested %q", p)
		}
	}
}

func TestAdoptCheck_PublicScopeRefused(t *testing.T) {
	seen := adoptServer(t, nil, adoptLive)
	dir := writeTree(t, map[string]string{})
	cfg := fmt.Sprintf(hdr, "config") + "owner: example-user\nkind: user\nstate: {mode: git}\nrepos:\n  visibility: public\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := do("adopt-check", "--dir", dir, "--repos", "pub")
	want := "CI adoption is not available for public scope yet; use task adopt-repo"
	if code != 2 || out != "" || !strings.Contains(errs, want) {
		t.Fatalf("code %d stdout %q stderr %q; want exit 2 with %q", code, out, errs, want)
	}
	if s := seen(); len(s) != 0 {
		t.Errorf("GitHub requests %q", s)
	}
}

// Usage errors exit 2: no --repos, a stray argument.
func TestAdoptCheck_Usage(t *testing.T) {
	adoptServer(t, nil, adoptLive)
	dir := privateUserTree(t, map[string]string{}, "")
	for _, args := range [][]string{{"adopt-check", "--dir", dir}, {"adopt-check", "--dir", dir, "--repos", "web", "extra"}} {
		if code, out, errs := do(args...); code != 2 || out != "" {
			t.Errorf("%q: code %d stdout %q stderr %q; want exit 2", args, code, out, errs)
		}
	}
}
