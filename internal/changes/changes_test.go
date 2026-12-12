package changes

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

var repos = []string{"a", "b", "c"}

func r(names ...string) []Stack {
	out := []Stack{}
	for _, n := range names {
		out = append(out, Stack{Kind: "repo", Repo: n})
	}
	return out
}

func org(s []Stack) []Stack { return append(s, Stack{Kind: "org"}) }

// noMarkers is a reader for diffs that add no rename marker.
func noMarkers(p string) ([]byte, error) { return nil, fmt.Errorf("unexpected read of %s", p) }

// markers reads rename markers from a map of path -> body.
func markers(files map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		b, ok := files[p]
		if !ok {
			return nil, fmt.Errorf("%s: not in the diff's tree", p)
		}
		return []byte(b), nil
	}
}

const markerAB = "to: b\nrenamed_on: \"2026-11-28\"\n"

// `github-yaml rename --from a --to b` stages repos/a.yaml -> repos/b.yaml
// and the marker renamed/a.yaml {to: b}.
func TestAffectedRename(t *testing.T) {
	ab := markers(map[string]string{"renamed/a.yaml": markerAB})
	tests := []struct {
		name string
		diff []string
		kind string
		want []Stack
	}{
		{"R100 with marker, user", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml"}, "user", r("b")},
		{"R100 with marker, org", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml"}, "org", org(r("b"))},
		{"R087 edited too", []string{"A\trenamed/a.yaml", "R087\trepos/a.yaml\trepos/b.yaml"}, "user", r("b")},
		{"D + A", []string{"D\trepos/a.yaml", "A\trepos/b.yaml", "A\trenamed/a.yaml"}, "user", r("b")},
		{"marker updated by a second rename", []string{"R100\trepos/a.yaml\trepos/b.yaml", "M\trenamed/a.yaml"}, "user", r("b")},
		{"plus another change", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml", "M\trepos/c.yaml"}, "user", r("b", "c")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Affected(tc.diff, repos, tc.kind, ab)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAffectedRenameErrors(t *testing.T) {
	tests := []struct {
		name  string
		diff  []string
		files map[string]string
		msg   string
	}{
		{"R without marker", []string{"R100\trepos/a.yaml\trepos/b.yaml"}, nil, "github-yaml rename"},
		{"D + A without marker", []string{"D\trepos/a.yaml", "A\trepos/b.yaml"}, nil, "archived: true"},
		{"marker names another repo", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml"}, map[string]string{"renamed/a.yaml": "to: c\nrenamed_on: \"2026-11-28\"\n"}, "github-yaml rename"},
		{"marker for another source", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/x.yaml"}, map[string]string{"renamed/x.yaml": markerAB}, "github-yaml rename"},
		{"D + marker, no A", []string{"D\trepos/a.yaml", "A\trenamed/a.yaml"}, map[string]string{"renamed/a.yaml": markerAB}, "archived: true"},
		{"marker unreadable", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml"}, map[string]string{}, "renamed/a.yaml"},
		{"marker without to", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml"}, map[string]string{"renamed/a.yaml": "renamed_on: x\n"}, "renamed/a.yaml"},
		{"marker to a bad name", []string{"R100\trepos/a.yaml\trepos/b.yaml", "A\trenamed/a.yaml"}, map[string]string{"renamed/a.yaml": "to: ../b\n"}, "renamed/a.yaml"},
		{"R out of repos with marker", []string{"R100\trepos/a.yaml\tdocs/b.yaml", "A\trenamed/a.yaml"}, map[string]string{"renamed/a.yaml": markerAB}, "github-yaml rename"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			read := noMarkers
			if tc.files != nil {
				read = markers(tc.files)
			}
			_, err := Affected(tc.diff, repos, "org", read)
			if err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("got err %v, want containing %q", err, tc.msg)
			}
		})
	}
}

func TestAffected(t *testing.T) {
	tests := []struct {
		name string
		diff []string
		kind string
		want []Stack
	}{
		{"repo file, user", []string{"M\trepos/a.yaml"}, "user", r("a")},
		{"repo file, org", []string{"M\trepos/a.yaml"}, "org", org(r("a"))},
		{"defaults, org", []string{"M\tdefaults.yaml"}, "org", org(r("a", "b", "c"))},
		{"defaults, user", []string{"M\tdefaults.yaml"}, "user", r("a", "b", "c")},
		{"members", []string{"M\torg/members.yaml"}, "org", org(nil)},
		{"go.mod org", []string{"M\tgo.mod"}, "org", org(r("a", "b", "c"))},
		{"go.mod user", []string{"M\tgo.mod"}, "user", r("a", "b", "c")},
		{"go.sum", []string{"M\tgo.sum"}, "user", r("a", "b", "c")},
		{"config", []string{"M\tgithub-yaml.yaml"}, "org", org(r("a", "b", "c"))},
		{"readme", []string{"M\tREADME.md"}, "org", []Stack{}},
		{"taskfile", []string{"M\tTaskfile.yml"}, "org", []Stack{}},
		{"workflows", []string{"M\t.github/workflows/ci.yml"}, "org", []Stack{}},
		{"docs", []string{"A\tdocs/x.md"}, "org", []Stack{}},
		{"new repo", []string{"A\trepos/new.yaml"}, "user", r("new")},
		{"type change", []string{"T\trepos/b.yaml"}, "user", r("b")},
		{"copy", []string{"C075\trepos/a.yaml\trepos/z.yaml"}, "user", r("z")},
		{"forgotten alone", []string{"A\tforgotten/x.yaml"}, "org", []Stack{}},
		{"delete with tombstone, org", []string{"D\trepos/x.yaml", "A\tforgotten/x.yaml"}, "org", org(nil)},
		{"delete with tombstone, user", []string{"D\trepos/x.yaml", "A\tforgotten/x.yaml"}, "user", []Stack{}},
		{"sorted, deduped, org last", []string{"M\trepos/c.yaml", "M\trepos/a.yaml", "M\trepos/a.yaml", "M\torg/teams.yaml"}, "org", org(r("a", "c"))},
		{"org dir ignored for user", []string{"M\torg/members.yaml"}, "user", []Stack{}},
		// Repo stacks read org/org.yaml settings.members_can_fork_private_repositories.
		{"org.yaml, org", []string{"M\torg/org.yaml"}, "org", org(r("a", "b", "c"))},
		{"org.yaml added, org", []string{"A\torg/org.yaml"}, "org", org(r("a", "b", "c"))},
		{"org.yaml deleted, org", []string{"D\torg/org.yaml"}, "org", org(r("a", "b", "c"))},
		{"org.yaml ignored for user", []string{"M\torg/org.yaml"}, "user", []Stack{}},
		{"other org file, org only", []string{"M\torg/teams.yaml"}, "org", org(nil)},
		// Repo stacks read each property's value_type from org/custom-properties.yaml.
		{"custom-properties.yaml, org", []string{"M\torg/custom-properties.yaml"}, "org", org(r("a", "b", "c"))},
		{"custom-properties.yaml added, org", []string{"A\torg/custom-properties.yaml"}, "org", org(r("a", "b", "c"))},
		{"custom-properties.yaml ignored for user", []string{"M\torg/custom-properties.yaml"}, "user", []Stack{}},
		{"org.yaml below org/ is not org.yaml", []string{"M\torg/x/org.yaml"}, "org", org(nil)},
		{"space separated", []string{"M repos/a.yaml"}, "user", r("a")},
		{"empty lines", []string{"", "M\trepos/a.yaml"}, "user", r("a")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Affected(tc.diff, repos, tc.kind, noMarkers)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAffectedErrors(t *testing.T) {
	tests := []struct {
		name string
		diff []string
		kind string
		msg  string
	}{
		{"delete", []string{"D\trepos/x.yaml"}, "org", "archived: true"},
		{"delete with tombstone for another repo", []string{"D\trepos/x.yaml", "A\tforgotten/y.yaml"}, "org", "archived: true"},
		{"rename", []string{"R100\trepos/a.yaml\trepos/b.yaml"}, "org", "github-yaml rename"},
		{"rename out of repos", []string{"R090\trepos/a.yaml\tdocs/a.yaml"}, "org", "github-yaml rename"},
		{"bad kind", []string{"M\tgo.mod"}, "team", "kind"},
		{"unknown status", []string{"X\tgo.mod"}, "org", "status"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Affected(tc.diff, repos, tc.kind, noMarkers)
			if err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("got err %v, want containing %q", err, tc.msg)
			}
		})
	}
}

// Import maps are resolved at plan time into the git-ignored .plans/imports/;
// a leftover imports/ path in a diff (from a config written by an older
// engine) affects no stack.
func TestAffected_ImportsPathIgnored(t *testing.T) {
	for _, tc := range []struct {
		diff []string
		kind string
	}{
		{[]string{"M\timports/x.json"}, "user"},
		{[]string{"M\timports/x.json"}, "org"},
		{[]string{"M\timports/org.json"}, "org"},
		{[]string{"D\timports/a.json"}, "user"},
		{[]string{"R100\timports/a.json\timports/b.json"}, "org"},
	} {
		got, err := Affected(tc.diff, repos, tc.kind, noMarkers)
		if err != nil {
			t.Fatalf("%v: %v", tc.diff, err)
		}
		if len(got) != 0 {
			t.Errorf("%v (%s): got %+v, want no stacks", tc.diff, tc.kind, got)
		}
	}
}

// dependabot-policy.yaml feeds every repo stack's plan, so a pull request
// that edits only it plans them all (and the org stack of an org config).
func TestAffected_DependabotPolicyAffectsEveryRepoStack(t *testing.T) {
	diff := []string{"M\tdependabot-policy.yaml"}
	got, err := Affected(diff, repos, "user", noMarkers)
	if err != nil {
		t.Fatal(err)
	}
	if want := r("a", "b", "c"); !reflect.DeepEqual(got, want) {
		t.Errorf("user: got %+v, want %+v", got, want)
	}
	got, err = Affected(diff, repos, "org", noMarkers)
	if err != nil {
		t.Fatal(err)
	}
	if want := org(r("a", "b", "c")); !reflect.DeepEqual(got, want) {
		t.Errorf("org: got %+v, want %+v", got, want)
	}
}

// dependabot/<r>.yaml feeds only repo stack r, never the org stack (which
// reads runner_group and archived from repo files only). A file whose name
// is no repository, before or after the diff, affects nothing, so a deleted,
// renamed or forgotten override never names a stack without a repo file.
func TestAffected_DependabotOverride(t *testing.T) {
	ab := markers(map[string]string{"renamed/a.yaml": markerAB})
	tests := []struct {
		name      string
		diff      []string
		repos     []string
		user, org []Stack
	}{
		{"modified", []string{"M\tdependabot/a.yaml"}, repos, r("a"), r("a")},
		{"added", []string{"A\tdependabot/a.yaml"}, repos, r("a"), r("a")},
		{"deleted", []string{"D\tdependabot/a.yaml"}, repos, r("a"), r("a")},
		{"unknown repository", []string{"M\tdependabot/x.yaml"}, repos, []Stack{}, []Stack{}},
		{"with a new repo file", []string{"A\trepos/new.yaml", "A\tdependabot/new.yaml"}, repos, r("new"), org(r("new"))},
		{"renamed alone, both repositories present", []string{"R100\tdependabot/a.yaml\tdependabot/b.yaml"}, repos, r("a", "b"), r("a", "b")},
		{"subdirectory", []string{"M\tdependabot/sub/a.yaml"}, repos, []Stack{}, []Stack{}},
		{"renamed with its repository", []string{"R100\trepos/a.yaml\trepos/b.yaml", "R100\tdependabot/a.yaml\tdependabot/b.yaml", "A\trenamed/a.yaml"},
			[]string{"b", "c"}, r("b"), org(r("b"))},
		{"forgotten with its repository", []string{"D\trepos/a.yaml", "D\tdependabot/a.yaml", "A\tforgotten/a.yaml"},
			[]string{"b", "c"}, []Stack{}, org(nil)},
	}
	for _, tc := range tests {
		for kind, want := range map[string][]Stack{"user": tc.user, "org": tc.org} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				got, err := Affected(tc.diff, tc.repos, kind, ab)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("got %+v, want %+v", got, want)
				}
			})
		}
	}
}
