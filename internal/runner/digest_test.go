package runner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/apistep"
)

// fixtureChange is the only resource change of a digest_*.json fixture,
// read through parsePlan so after_sensitive's placement under change is
// what the test exercises.
func fixtureChange(t *testing.T, name string) resourceChange {
	t.Helper()
	p, err := parsePlan(planFixture(t, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ResourceChanges) != 1 {
		t.Fatalf("%s: %d resource changes, want 1", name, len(p.ResourceChanges))
	}
	return p.ResourceChanges[0]
}

func fixtureLines(t *testing.T, name string, api apistep.Diff) []string {
	t.Helper()
	lines, err := changeLines("repos/a", planFixture(t, name), api)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func joinLines(lines []string) []byte {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	return []byte(b.String())
}

const sameCountsSummary = "repos/a: Plan: 0 to add, 1 to change, 0 to destroy.\n"

func TestChangeLines_SameCountsDifferentAddresses(t *testing.T) {
	a := fixtureLines(t, "digest_addr_a.json", noAPI("a"))
	b := fixtureLines(t, "digest_addr_b.json", noAPI("a"))
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("lines a=%q b=%q, want one each", a, b)
	}
	if !strings.HasPrefix(a[0], "repos/a module.repository.github_repository.this update after=") ||
		!strings.HasPrefix(b[0], "repos/a module.repository.github_branch_default.this update after=") {
		t.Fatalf("lines a=%q b=%q", a, b)
	}
	da := PlanDigest([]byte(sameCountsSummary), joinLines(a), nil)
	db := PlanDigest([]byte(sameCountsSummary), joinLines(b), nil)
	if da == db {
		t.Fatalf("equal counts, different addresses: same digest %s", da)
	}
}

func TestChangeLines_SameAddressDifferentValues(t *testing.T) {
	a := fixtureLines(t, "digest_addr_a.json", noAPI("a"))
	b := fixtureLines(t, "digest_value_b.json", noAPI("a"))
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] {
		t.Fatalf("lines a=%q b=%q, want one each, different", a, b)
	}
	if PlanDigest([]byte(sameCountsSummary), joinLines(a), nil) == PlanDigest([]byte(sameCountsSummary), joinLines(b), nil) {
		t.Fatal("same address, different values: same digest")
	}
}

func TestChangeLines_Actions(t *testing.T) {
	lines := fixtureLines(t, "digest_actions.json", noAPI("a"))
	var got []string
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) != 4 || f[0] != "repos/a" || !regexp.MustCompile(`^after=[0-9a-f]{64}$`).MatchString(f[3]) {
			t.Fatalf("malformed line %q", l)
		}
		got = append(got, f[1]+" "+f[2])
	}
	want := []string{
		`data.github_user.me read`,
		`module.repository.github_issue_labels.this[0] delete`,
		`module.repository.github_repository.this import`,
		`module.repository.github_repository_deploy_key.this["cd"] replace`,
		`module.repository.github_repository_deploy_key.this["ci"] replace`,
		`module.repository.github_repository_environment.this["prod"] create`,
		`module.repository.github_team.gone forget`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !sort.StringsAreSorted(lines) {
		t.Fatalf("not sorted: %q", lines)
	}
}

func TestChangeLines_BadJSON(t *testing.T) {
	if _, err := changeLines("repos/a", []byte("{"), noAPI("a")); err == nil {
		t.Fatal("unparseable plan JSON accepted")
	}
}

func TestAfterHash_SensitiveRedacted(t *testing.T) {
	a, b := fixtureChange(t, "digest_sensitive_a.json"), fixtureChange(t, "digest_sensitive_b.json")
	if a.Change.AfterSensitive == nil {
		t.Fatal("after_sensitive not read from change")
	}
	ha, hb := afterHash(a), afterHash(b)
	// The whole sha256: a truncated value would bind the approval digest to
	// the planned values no more strongly than the truncation.
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(ha) {
		t.Fatalf("hash %q, want 64 hex", ha)
	}
	if ha != hb {
		t.Fatalf("values that differ only where sensitive (top level and nested a[0].b) hash %s and %s", ha, hb)
	}
	// The redaction replaces only the marked paths: a change beside them
	// (a[0].c) still changes the hash.
	b.Change.After["a"].([]any)[0].(map[string]any)["c"] = "changed"
	if afterHash(b) == ha {
		t.Fatal("a change to an unmarked nested value left the hash equal")
	}
	// And the input is not modified in place.
	if a.Change.After["value"] != "hidden-a" {
		t.Fatalf("after.value = %v: redacted in place", a.Change.After["value"])
	}
}

func TestAfterHash_VolatileIgnored(t *testing.T) {
	if !slices.Contains(volatileAttrs["github_repository"], "etag") {
		t.Fatal("etag is not volatile on github_repository")
	}
	a, b := fixtureChange(t, "digest_volatile_a.json"), fixtureChange(t, "digest_volatile_b.json")
	if afterHash(a) != afterHash(b) {
		t.Fatal("etag and node_id differ: hashes differ")
	}
	// A non-volatile attribute still counts.
	b.Change.After["has_wiki"] = false
	if afterHash(a) == afterHash(b) {
		t.Fatal("has_wiki differs: hashes equal")
	}
}

func TestAfterHash_UnknownDropped(t *testing.T) {
	a, b := fixtureChange(t, "digest_unknown_a.json"), fixtureChange(t, "digest_unknown_b.json")
	if afterHash(a) != afterHash(b) {
		t.Fatal("values that differ only at after_unknown paths (id, rules[0].x) hash differently")
	}
	b.Change.After["rules"].([]any)[0].(map[string]any)["y"] = "other"
	if afterHash(a) == afterHash(b) {
		t.Fatal("a known nested value differs: hashes equal")
	}
}

func TestPlanDigest_Deterministic(t *testing.T) {
	sum := []byte("repos/a: Plan: 0 to add, 1 to change, 0 to destroy.\n# retries: 0, waited: 0s\n")
	changes := joinLines(fixtureLines(t, "digest_addr_a.json", noAPI("a")))
	blobs := map[string]string{"repos/a": "1111111111111111111111111111111111111111", "repos/b": ""}
	d := PlanDigest(sum, changes, blobs)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(d) {
		t.Fatalf("digest %q, want 64 hex", d)
	}
	// Same inputs, rebuilt from scratch (fresh map, fresh parse).
	again := PlanDigest(append([]byte(nil), sum...), joinLines(fixtureLines(t, "digest_addr_a.json", noAPI("a"))),
		map[string]string{"repos/b": "", "repos/a": "1111111111111111111111111111111111111111"})
	if again != d {
		t.Fatalf("same inputs: %s then %s", d, again)
	}
	moved := map[string]string{"repos/a": "2222222222222222222222222222222222222222", "repos/b": ""}
	if PlanDigest(sum, changes, moved) == d {
		t.Fatal("a changed state blob left the digest equal")
	}
	comments := []byte("repos/a: Plan: 0 to add, 1 to change, 0 to destroy.\n# warning: the GitHub token expires on 2026-12-20 (within 30 days)\n# retries: 3, waited: 41m5s\n")
	if PlanDigest(comments, changes, blobs) != d {
		t.Fatal("# retries: / # warning: lines changed the digest")
	}
	if PlanDigest([]byte("repos/a: No changes.\n"), changes, blobs) == d {
		t.Fatal("a changed summary body line left the digest equal")
	}
}

func TestPlanDigest_EmptyConfig(t *testing.T) {
	a, b := PlanDigest(nil, nil, nil), PlanDigest([]byte{}, []byte{}, map[string]string{})
	if len(a) != 64 || a != b {
		t.Fatalf("empty digests %q and %q, want one 64-hex value", a, b)
	}
}

func TestChangeLines_APIWant(t *testing.T) {
	diff := func(want any) apistep.Diff {
		return apistep.Diff{Repo: "a", Changes: []apistep.Change{{Key: "security_policy", Want: want, Method: "PUT", Path: "/x"}}}
	}
	a, err := changeLines("repos/a", []byte(`{"resource_changes":[]}`), diff("one"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := changeLines("repos/a", []byte(`{"resource_changes":[]}`), diff("two"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^repos/a api:security_policy PUT want=[0-9a-f]{64}$`)
	if len(a) != 1 || len(b) != 1 || !re.MatchString(a[0]) || !re.MatchString(b[0]) {
		t.Fatalf("lines a=%q b=%q", a, b)
	}
	if a[0] == b[0] {
		t.Fatalf("different Want, same line %q", a[0])
	}
}

// Each API-step clear is its own line, keyed by the property name.
func TestChangeLines_PropertyClears(t *testing.T) {
	d := apistep.Diff{Repo: "a", Changes: []apistep.Change{},
		ClearProperties: []apistep.PropertyClear{{Name: "langs", Live: []string{"go"}}, {Name: "team", Live: []string{"infra"}}}}
	lines, err := changeLines("repos/a", []byte(`{"resource_changes":[]}`), d)
	if err != nil {
		t.Fatal(err)
	}
	null := hashHex([]byte("null"))
	want := []string{"repos/a api:custom_properties.langs PATCH want=" + null, "repos/a api:custom_properties.team PATCH want=" + null}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines %q, want %q", lines, want)
	}
}

var digestTrailer = regexp.MustCompile(`^# digest: sha256:([0-9a-f]{64})$`)

func TestPlanAll_WritesChangesAndDigest(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{
		"a.json": string(planFixture(t, "digest_addr_a.json")), "a.txt": txtUpdateRepo,
		"b.json": string(planFixture(t, "digest_actions.json")), "b.txt": "Plan: 1 to import, 1 to add, 0 to change, 3 to destroy.\n",
	})
	cfg := userTree(t, "a", "b")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/a.tfstate": stateEmptied, "repos/b.tfstate": stateWithRepo})
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	changes := mustRead(t, filepath.Join(cfg.Dir, ChangesFile))
	lines := strings.Split(strings.TrimSuffix(string(changes), "\n"), "\n")
	if !sort.StringsAreSorted(lines) || len(lines) != 8 {
		t.Fatalf("changes.txt (want 8 sorted lines):\n%s", changes)
	}
	if !strings.HasPrefix(lines[0], "repos/a module.repository.github_repository.this update after=") ||
		!strings.HasPrefix(lines[1], "repos/b ") {
		t.Fatalf("changes.txt:\n%s", changes)
	}
	sum := mustRead(t, filepath.Join(cfg.Dir, SummaryFile))
	sl := strings.Split(strings.TrimSuffix(string(sum), "\n"), "\n")
	m := digestTrailer.FindStringSubmatch(sl[len(sl)-1])
	if m == nil || !strings.HasPrefix(sl[len(sl)-2], "# retries: ") {
		t.Fatalf("summary.txt does not end in # retries: then a digest trailer:\n%s", sum)
	}
	blobs, err := readStateBlobs(cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(blobs["repos/a"]) < 40 || len(blobs["repos/b"]) < 40 {
		t.Fatalf("state-blobs.json = %v", blobs)
	}
	if want := PlanDigest(sum, changes, blobs); m[1] != want {
		t.Fatalf("trailer %s, PlanDigest of the files %s", m[1], want)
	}

	// A second run over unchanged inputs prints the same digest.
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	sum2 := mustRead(t, filepath.Join(cfg.Dir, SummaryFile))
	if string(sum2) != string(sum) {
		t.Fatalf("second run:\n%s\nfirst:\n%s", sum2, sum)
	}

	if err := removeStalePlans(cfg.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, ChangesFile)); !os.IsNotExist(err) {
		t.Fatalf("%s survived removeStalePlans: %v", ChangesFile, err)
	}
}

// Without a state store (s3 mode) the digest binds no blobs: nil, as {}.
func TestPlanAll_DigestWithoutStore(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"a.json": jsonUpdateRepo, "a.txt": txtUpdateRepo})
	cfg := userTree(t, "a")
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	sum := mustRead(t, filepath.Join(cfg.Dir, SummaryFile))
	changes := mustRead(t, filepath.Join(cfg.Dir, ChangesFile))
	sl := strings.Split(strings.TrimSuffix(string(sum), "\n"), "\n")
	m := digestTrailer.FindStringSubmatch(sl[len(sl)-1])
	if m == nil || m[1] != PlanDigest(sum, changes, nil) {
		t.Fatalf("summary.txt:\n%s", sum)
	}
}

func TestUpdateSummary_DropsDigest(t *testing.T) {
	e := setup(t)
	e.gh.header["GitHub-Authentication-Token-Expiration"] = "2026-12-20 12:00:00 UTC"
	shows(t, e, map[string]string{"a.json": jsonUpdateRepo, "a.txt": txtUpdateRepo})
	cfg := userTree(t, "a", "b")
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	before := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	if !strings.Contains(before, "\n# digest: sha256:") {
		t.Fatalf("plan-all wrote no trailer:\n%s", before)
	}
	// The single-stack re-plan sees a different plan for repos/a.
	shows(t, e, map[string]string{"a.json": jsonCreateRepo, "a.txt": txtCreateRepo})
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	got := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	want := "repos/a: Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY\n" +
		"repos/b: No changes.\n" +
		"# warning: the GitHub token expires on 2026-12-20 (within 30 days)\n" +
		"# retries: 0, waited: 0s\n"
	if got != want {
		t.Fatalf("summary.txt\n%q\nwant\n%q", got, want)
	}
}

// volatileAttrs is exactly the provider schema's computed-only attributes
// (plus etag wherever it is computed) for every resource type the modules
// declare: the recorded query of the plan's Task 1 probe results. It reads
// the schema with the real tofu and the repo root's lock file, in a
// temporary directory, so nothing is written to the source tree; it skips
// without tofu.
func TestVolatileAttrsMatchProviderSchema(t *testing.T) {
	tf, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, f := range []string{"versions.tf", ".terraform.lock.hcl"} {
		b, err := os.ReadFile(filepath.Join(root, "terraform", "root", "repo", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tf, append([]string{"-chdir=" + dir}, args...)...)
		cmd.Env = append(os.Environ(), "TF_DATA_DIR="+filepath.Join(dir, "data"), "TF_IN_AUTOMATION=1")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("tofu %v: %v\n%s", args, err, stderr.String())
		}
		return out
	}
	run("init", "-backend=false", "-input=false", "-lockfile=readonly")
	var schema struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas map[string]struct {
				Block struct {
					Attributes map[string]struct {
						Computed, Optional, Required bool
					} `json:"attributes"`
				} `json:"block"`
			} `json:"resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := json.Unmarshal(run("providers", "schema", "-json"), &schema); err != nil {
		t.Fatal(err)
	}

	re := regexp.MustCompile(`resource "(github_[a-z_]+)"`)
	types := map[string]bool{}
	err = filepath.WalkDir(filepath.Join(root, "terraform", "modules"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".tf") {
			return err
		}
		b, err := os.ReadFile(p)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			types[m[1]] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(types) == 0 {
		t.Fatal("no github_ resource types found in terraform/modules")
	}

	want := map[string][]string{}
	for _, ps := range schema.ProviderSchemas {
		for typ, rs := range ps.ResourceSchemas {
			if !types[typ] {
				continue
			}
			for name, a := range rs.Block.Attributes {
				if a.Computed && (!a.Optional && !a.Required || name == "etag") {
					want[typ] = append(want[typ], name)
				}
			}
			slices.Sort(want[typ])
		}
	}
	got := map[string][]string{}
	for k, v := range volatileAttrs {
		got[k] = slices.Sorted(slices.Values(v))
	}
	gj, _ := json.MarshalIndent(got, "", "  ")
	wj, _ := json.MarshalIndent(want, "", "  ")
	if string(gj) != string(wj) {
		t.Fatalf("volatileAttrs\n%s\nprovider schema\n%s", gj, wj)
	}
}

// withoutDigest checks that summary.txt text ends in a well-formed digest
// trailer and returns it without that line.
func withoutDigest(t *testing.T, sum string) string {
	t.Helper()
	body, last, ok := strings.Cut(strings.TrimSuffix(sum, "\n"), "\n# digest: ")
	if !ok || !digestTrailer.MatchString("# digest: "+last) || strings.Contains(last, "\n") {
		t.Fatalf("summary.txt does not end in a digest trailer:\n%s", sum)
	}
	return body + "\n"
}

// plan-all prints the digest on stdout, after the retries line, as
// "digest: sha256:<64 hex>": the same value as the summary.txt trailer, so
// a reviewer compares it with approve_digest without opening the file.
// plan (one stack) prints neither line.
func TestPlanAll_PrintsDigestLine(t *testing.T) {
	setup(t)
	cfg := userTree(t, "a")
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	_, trailer, ok := strings.Cut(strings.TrimSuffix(sum, "\n"), "\n# digest: ")
	if !ok || !strings.HasPrefix(trailer, "sha256:") || len(trailer) != len("sha256:")+64 {
		t.Fatalf("summary.txt trailer %q", trailer)
	}
	lines := strings.Split(strings.TrimSuffix(stdoutText(), "\n"), "\n")
	if n := len(lines); n < 2 || lines[n-2] != "retries: 0, waited: 0s" || lines[n-1] != "digest: "+trailer {
		t.Fatalf("stdout ends\n%q\nwant retries: 0, waited: 0s then digest: %s", lines, trailer)
	}

	Stdout = &strings.Builder{}
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if out := stdoutText(); strings.Contains(out, "digest: ") || strings.Contains(out, "retries: ") {
		t.Fatalf("plan stdout has a plan-all line:\n%s", out)
	}
}

// Each org API-step inclusion change is its own line, keyed by the
// property name: POST for an add, DELETE for a remove.
func TestChangeLines_OIDCInclusions(t *testing.T) {
	d := apistep.Diff{Changes: []apistep.Change{}, OIDCCustomProperties: &apistep.OIDCInclusion{Add: []string{"tier"}, Delete: []string{"legacy"}}}
	lines, err := changeLines("org", []byte(`{"resource_changes":[]}`), d)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"org api:oidc.custom_properties.legacy DELETE want=" + hashHex([]byte("null")),
		"org api:oidc.custom_properties.tier POST want=" + hashHex([]byte("true")),
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines %q, want %q", lines, want)
	}
}
