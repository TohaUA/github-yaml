package dependabot

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const sharedPolicy = `labels:
  deps: {color: "123456"}
  infra: {color: "aaaaaa"}
ecosystems:
  gomod:
    - directory: /
      labels: [deps]
      schedule: {interval: weekly}
  npm:
    - directory: /
      schedule: {interval: daily}
registries:
  shared: {type: git}
multi-ecosystem-groups:
  weekly: {labels: [infra], schedule: {interval: weekly}}
`

const demoOverride = `labels: {deps: {color: "aaaaaa"}}
ecosystems:
  gomod:
    - directories: [/one, /two]
      registries: ["*"]
      multi-ecosystem-group: weekly
      labels: [deps]
    - directory: /three
      schedule: {interval: daily}
      ignore: [{dependency-name: "*"}]
`

// writePolicy writes dependabot-policy.yaml and the extra files, keyed by
// slash path, into a fresh config directory.
func writePolicy(t *testing.T, policy string, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"dependabot-policy.yaml": policy}
	for k, v := range extra {
		files[k] = v
	}
	for rel, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// indent prefixes every non-empty line of s with prefix.
func indent(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}

func gomodSelection() map[string]any {
	return map[string]any{"dependabot": map[string]any{"ecosystems": []any{"gomod"}}}
}

func TestResolve_LegacyRepositoriesOverride(t *testing.T) {
	dir := writePolicy(t, sharedPolicy+"repositories:\n  demo:\n"+indent(demoOverride, "    "), nil)
	effective := map[string]any{"dependabot": map[string]any{"ecosystems": []any{"gomod"}}}
	got, err := Resolve(dir, "demo", effective)
	if err != nil {
		t.Fatal(err)
	}
	var doc Document
	if err := yaml.Unmarshal([]byte(got.Content), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Updates) != 2 || doc.Updates[1]["directory"] != "/three" || doc.Updates[1]["ignore"] == nil || doc.Updates[0]["package-ecosystem"] != "gomod" || len(doc.Registries) != 1 || len(doc.Groups) != 1 || len(got.Labels) != 2 || got.Labels["deps"].Color != "aaaaaa" {
		t.Fatalf("rendered %s, labels %v", got.Content, got.Labels)
	}
	effective["archived"] = true
	if got, err = Resolve(dir, "demo", effective); err != nil || got.Content != "" {
		t.Fatal(got, err)
	}
	effective["archived"] = false
	effective["dependabot"] = map[string]any{"ecosystems": []any{"missing"}}
	if _, err = Resolve(dir, "demo", effective); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatal(err)
	}
}

func TestResolve_FileOverrideRendersLikeLegacy(t *testing.T) {
	legacy := writePolicy(t, sharedPolicy+"repositories:\n  demo:\n"+indent(demoOverride, "    "), nil)
	folder := writePolicy(t, sharedPolicy, map[string]string{"dependabot/demo.yaml": demoOverride})
	a, errA := Resolve(legacy, "demo", gomodSelection())
	b, errB := Resolve(folder, "demo", gomodSelection())
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	if a.Content != b.Content {
		t.Fatalf("legacy rendered\n%s\nfolder rendered\n%s", a.Content, b.Content)
	}
	if !reflect.DeepEqual(a.Labels, b.Labels) || b.Labels["deps"].Color != "aaaaaa" {
		t.Fatalf("labels legacy %v, folder %v", a.Labels, b.Labels)
	}
}

func TestResolve_BothPlacesRefused(t *testing.T) {
	dir := writePolicy(t, sharedPolicy+"repositories:\n  demo:\n"+indent(demoOverride, "    "),
		map[string]string{"dependabot/demo.yaml": demoOverride})
	_, err := Resolve(dir, "demo", gomodSelection())
	if !errors.Is(err, ErrBothPlaces) {
		t.Fatalf("err = %v, want ErrBothPlaces", err)
	}
	for _, want := range []string{"dependabot/demo.yaml", "repositories.demo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestResolve_EmptyOverrideFileIsNoOverride(t *testing.T) {
	plain, err := Resolve(writePolicy(t, sharedPolicy, nil), "demo", gomodSelection())
	if err != nil {
		t.Fatal(err)
	}
	var doc Document
	if err := yaml.Unmarshal([]byte(plain.Content), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Updates) != 1 || doc.Updates[0]["directory"] != "/" || doc.Updates[0]["package-ecosystem"] != "gomod" {
		t.Fatalf("no-override render %s", plain.Content)
	}
	for _, body := range []string{"", "# only a comment\n"} {
		dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot/demo.yaml": body})
		got, err := Resolve(dir, "demo", gomodSelection())
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if got.Content != plain.Content {
			t.Fatalf("%q rendered\n%s\nwant\n%s", body, got.Content, plain.Content)
		}
	}
}

func TestResolve_OverrideUnknownKeyIsError(t *testing.T) {
	dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot/demo.yaml": "repositories: {}\n"})
	_, err := Resolve(dir, "demo", gomodSelection())
	if err == nil || !strings.HasPrefix(err.Error(), "dependabot/demo.yaml: ") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolve_OverrideNameIsCaseSensitive(t *testing.T) {
	plain, err := Resolve(writePolicy(t, sharedPolicy, nil), "demo", gomodSelection())
	if err != nil {
		t.Fatal(err)
	}
	dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot/Demo.yaml": demoOverride})
	got, err := Resolve(dir, "demo", gomodSelection())
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != plain.Content {
		t.Fatalf("dependabot/Demo.yaml applied to demo:\n%s", got.Content)
	}
}

func TestResolve_NoSelectionReadsNoOverride(t *testing.T) {
	dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot/demo.yaml": "ecosystems: ["})
	got, err := Resolve(dir, "demo", map[string]any{"dependabot": map[string]any{"ecosystems": []any{}}})
	if err != nil || !reflect.DeepEqual(got, Desired{}) {
		t.Fatalf("empty selection: %v, %v", got, err)
	}
	archived := gomodSelection()
	archived["archived"] = true
	got, err = Resolve(dir, "demo", archived)
	if err != nil || !reflect.DeepEqual(got, Desired{}) {
		t.Fatalf("archived: %v, %v", got, err)
	}
}

func TestResolve_UndefinedLabelNamesBothFiles(t *testing.T) {
	dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot/demo.yaml": "ecosystems:\n  gomod:\n    - directory: /\n      labels: [nope]\n"})
	_, err := Resolve(dir, "demo", gomodSelection())
	if err == nil || !strings.Contains(err.Error(), "dependabot-policy.yaml or dependabot/demo.yaml") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacyRepositoriesAndOverrideNames(t *testing.T) {
	dir := writePolicy(t, sharedPolicy+"repositories:\n  demo:\n"+indent(demoOverride, "    "), map[string]string{
		"dependabot/web.yaml":   "",
		"dependabot/api.yaml":   "",
		"dependabot/sub/x.yaml": "",
		"dependabot/x.yml":      "",
	})
	legacy, err := LegacyRepositories(dir)
	if err != nil || !reflect.DeepEqual(legacy, []string{"demo"}) {
		t.Fatalf("LegacyRepositories = %v, %v", legacy, err)
	}
	names, err := OverrideNames(dir)
	if err != nil || !reflect.DeepEqual(names, []string{"api", "web"}) {
		t.Fatalf("OverrideNames = %v, %v", names, err)
	}
	empty := t.TempDir()
	if got, err := LegacyRepositories(empty); got != nil || err != nil {
		t.Fatalf("missing policy: %v, %v", got, err)
	}
	if got, err := OverrideNames(empty); got != nil || err != nil {
		t.Fatalf("missing dir: %v, %v", got, err)
	}
}

// A regular file named dependabot is refused with ErrNotDir, prefixed with
// the path, by every reader of the folder.
func TestOverride_DependabotFileIsNotADirectory(t *testing.T) {
	dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot": "x\n"})
	if _, err := OverrideNames(dir); !errors.Is(err, ErrNotDir) || !strings.HasPrefix(err.Error(), "dependabot: ") {
		t.Fatalf("OverrideNames err = %v, want dependabot: ... ErrNotDir", err)
	}
	if _, _, err := OverrideFile(dir, "demo"); !errors.Is(err, ErrNotDir) || !strings.HasPrefix(err.Error(), "dependabot: ") {
		t.Fatalf("OverrideFile err = %v, want dependabot: ... ErrNotDir", err)
	}
	if _, err := Resolve(dir, "demo", gomodSelection()); !errors.Is(err, ErrNotDir) {
		t.Fatalf("Resolve err = %v, want ErrNotDir", err)
	}
}

// dependabot/.yaml names no repository: OverrideNames leaves it out, so no
// caller sees an empty repository name.
func TestOverrideNames_SkipsEmptyName(t *testing.T) {
	dir := writePolicy(t, sharedPolicy, map[string]string{"dependabot/.yaml": "", "dependabot/web.yaml": ""})
	names, err := OverrideNames(dir)
	if err != nil || !reflect.DeepEqual(names, []string{"web"}) {
		t.Fatalf("OverrideNames = %q, %v", names, err)
	}
}

// A repository that selects an ecosystem needs dependabot-policy.yaml; the
// error names the file, not a path on this machine.
func TestResolve_MissingPolicy(t *testing.T) {
	dir := t.TempDir()
	_, err := Resolve(dir, "demo", gomodSelection())
	want := "dependabot-policy.yaml is required when a repository selects dependabot.ecosystems"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// An unreadable policy is named relative to the config, as Resolve names it,
// without a path on this machine.
func TestLegacyRepositories_UnreadablePolicyHasNoLocalPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dependabot-policy.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := LegacyRepositories(dir)
	if err == nil || !strings.HasPrefix(err.Error(), "dependabot-policy.yaml: ") || strings.Contains(err.Error(), dir) {
		t.Fatalf("err = %v, want dependabot-policy.yaml: <cause> without %s", err, dir)
	}
}
