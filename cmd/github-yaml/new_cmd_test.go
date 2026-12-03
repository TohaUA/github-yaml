package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/ghapi/ghapitest"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// newFake serves routes for the new command, which builds its own client
// from GH_TOKEN and GITHUB_API_URL.
func newFake(t *testing.T, routes map[string]string) *ghapitest.Fake {
	t.Helper()
	r := map[string]json.RawMessage{}
	for k, v := range routes {
		r[k] = json.RawMessage(v)
	}
	f, _ := ghapitest.New(t, r)
	t.Setenv("GITHUB_API_URL", f.URL())
	t.Setenv("GH_TOKEN", "tok")
	return f
}

const repoA = `{"name":"a","full_name":"jdoe/a","owner":{"login":"jdoe"}}`

func TestNew_WritesPrivateRepoFile(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`, "/repos/jdoe/a": `{"$status":404}`})
	dir := userTree(t)
	code, out, errs := do("new", "--dir", dir, "--repo", "a")
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	want := validate.Header("repo", "v0.1.0") + "\nvisibility: private\n"
	if got, err := os.ReadFile(filepath.Join(dir, "repos", "a.yaml")); err != nil || string(got) != want {
		t.Fatalf("repos/a.yaml %q %v, want %q", got, err, want)
	}
	if !strings.Contains(out, "new: GitHub has no jdoe/a visible to this token; wrote repos/a.yaml; the plan must say CREATES REPOSITORY; "+
		"with fine-grained PATs limited to selected repositories, the apply that creates jdoe/a fails after the create "+
		"(GitHub does not add a repository a token creates to that token's selection): add jdoe/a to both PATs' selection, then run github-yaml untaint --repo a\n") {
		t.Errorf("stdout %q", out)
	}
	if code, out, _ := do("validate", "--dir", dir); code != 0 {
		t.Errorf("written file does not validate: %s", out)
	}
}

// In scope public the file says visibility: public (private would fail
// validate's scope rule); scopes private and all keep private.
func TestNew_VisibilityFollowsScope(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`, "/repos/jdoe/a": `{"$status":404}`})
	dir, _ := publicGitTree(t, map[string]string{})
	if code, out, errs := do("new", "--dir", dir, "--repo", "a"); code != 0 {
		t.Fatalf("public: code %d out %q err %q", code, out, errs)
	}
	want := validate.Header("repo", "v0.1.0") + "\nvisibility: public\n"
	if got, err := os.ReadFile(filepath.Join(dir, "repos", "a.yaml")); err != nil || string(got) != want {
		t.Fatalf("public: repos/a.yaml %q %v, want %q", got, err, want)
	}
	if code, out, _ := do("validate", "--dir", dir); code != 0 {
		t.Errorf("public: written file does not validate: %s", out)
	}
	for _, scope := range []string{"private", "all"} {
		dir := userTree(t)
		cfgPath := filepath.Join(dir, "github-yaml.yaml")
		b, _ := os.ReadFile(cfgPath)
		if err := os.WriteFile(cfgPath, append(b, []byte("repos: {visibility: "+scope+"}\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, out, errs := do("new", "--dir", dir, "--repo", "a"); code != 0 {
			t.Fatalf("%s: code %d out %q err %q", scope, code, out, errs)
		}
		want := validate.Header("repo", "v0.1.0") + "\nvisibility: private\n"
		if got, err := os.ReadFile(filepath.Join(dir, "repos", "a.yaml")); err != nil || string(got) != want {
			t.Errorf("%s: repos/a.yaml %q %v, want %q", scope, got, err, want)
		}
		if code, out, _ := do("validate", "--dir", dir); code != 0 {
			t.Errorf("%s: written file does not validate: %s", scope, out)
		}
	}
}

func TestNew_OrgOwner(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	f := newFake(t, map[string]string{"/orgs/acme-org": `{"login":"acme-org"}`, "/repos/acme-org/a": `{"$status":404}`})
	dir := writeTree(t, map[string]string{})
	code, out, errs := do("new", "--dir", dir, "--repo", "a")
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	if strings.Contains(out, "PAT") {
		t.Errorf("an organization uses GitHub Apps, not PATs; stdout %q", out)
	}
	if got := f.Requested("/users/"); len(got) != 0 {
		t.Errorf("org owner looked up as a user: %q", got)
	}
}

func assertNoFile(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "repos", "a.yaml")); !os.IsNotExist(err) {
		t.Errorf("repos/a.yaml written: %v", err)
	}
}

func TestNew_ExistingRepoRefused(t *testing.T) {
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`, "/repos/jdoe/a": repoA})
	dir := userTree(t)
	code, _, errs := do("new", "--dir", dir, "--repo", "a")
	if code != 1 || !strings.Contains(errs, "new: jdoe/a exists on GitHub; use task adopt-repo -- a") {
		t.Fatalf("code %d err %q", code, errs)
	}
	assertNoFile(t, dir)
}

func TestNew_RedirectRefused(t *testing.T) {
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`,
		"/repos/jdoe/a": `{"$redirect":"/repos/jdoe/b"}`,
		"/repos/jdoe/b": `{"name":"b","full_name":"jdoe/b","owner":{"login":"jdoe"}}`})
	dir := userTree(t)
	code, _, errs := do("new", "--dir", dir, "--repo", "a")
	if code != 1 || !strings.Contains(errs, "resolves to jdoe/b") {
		t.Fatalf("code %d err %q", code, errs)
	}
	assertNoFile(t, dir)
}

func TestNew_LookupErrorFails(t *testing.T) {
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`, "/repos/jdoe/a": `{"$status":403,"$message":"Resource not accessible by integration"}`})
	dir := userTree(t)
	code, _, errs := do("new", "--dir", dir, "--repo", "a")
	if code != 2 || errs == "" {
		t.Fatalf("code %d err %q", code, errs)
	}
	assertNoFile(t, dir)
}

func TestNew_OwnerNotVisible(t *testing.T) {
	newFake(t, map[string]string{"/users/jdoe": `{"$status":404}`})
	dir := userTree(t)
	code, _, errs := do("new", "--dir", dir, "--repo", "a")
	if code != 2 || !strings.Contains(errs, "new: this token cannot see jdoe") {
		t.Fatalf("code %d err %q", code, errs)
	}
	assertNoFile(t, dir)
}

func TestNew_FileExists(t *testing.T) {
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`, "/repos/jdoe/x": `{"$status":404}`})
	dir := userTree(t) // has repos/x.yaml
	before, _ := os.ReadFile(filepath.Join(dir, "repos", "x.yaml"))
	code, _, errs := do("new", "--dir", dir, "--repo", "x")
	if code != 1 || !strings.Contains(errs, "new: repos/x.yaml exists") {
		t.Fatalf("code %d err %q", code, errs)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "repos", "x.yaml")); string(after) != string(before) {
		t.Error("repos/x.yaml changed")
	}
}

// A repos/ file whose name equals the target ignoring case already names
// that repository (GitHub names are case-insensitive): refused, also on a
// case-sensitive filesystem, and the message names the existing file.
func TestNew_CaseVariantFileRefused(t *testing.T) {
	newFake(t, map[string]string{"/users/jdoe": `{"login":"jdoe"}`, "/repos/jdoe/web": `{"$status":404}`})
	dir := userTree(t)
	if err := os.WriteFile(filepath.Join(dir, "repos", "Web.yaml"), []byte("sentinel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := do("new", "--dir", dir, "--repo", "web")
	if code != 1 || !strings.Contains(errs, "new: repos/Web.yaml exists; its name equals web ignoring case") {
		t.Fatalf("code %d err %q", code, errs)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "repos"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "Web.yaml,x.yaml" {
		t.Errorf("repos/ = %q", names)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "repos", "Web.yaml")); string(got) != "sentinel\n" {
		t.Errorf("repos/Web.yaml = %q", got)
	}
}

func TestNew_Args(t *testing.T) {
	dir := userTree(t)
	for _, args := range [][]string{{"new", "--dir", dir}, {"new", "--dir", dir, "--repo", "../a"}} {
		if code, _, errs := do(args...); code != 2 || errs == "" {
			t.Errorf("%q: code %d err %q", args, code, errs)
		}
	}
}
