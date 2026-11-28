package changes

import (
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
		{"import", []string{"A\timports/x.json"}, "user", r("x")},
		{"org import", []string{"M\timports/org.json"}, "org", org(nil)},
		{"type change", []string{"T\trepos/b.yaml"}, "user", r("b")},
		{"copy", []string{"C075\trepos/a.yaml\trepos/z.yaml"}, "user", r("z")},
		{"forgotten alone", []string{"A\tforgotten/x.yaml"}, "org", []Stack{}},
		{"delete with tombstone, org", []string{"D\trepos/x.yaml", "A\tforgotten/x.yaml"}, "org", org(nil)},
		{"delete with tombstone, user", []string{"D\trepos/x.yaml", "A\tforgotten/x.yaml"}, "user", []Stack{}},
		{"forget full, org", []string{"D\trepos/x.yaml", "D\timports/x.json", "A\tforgotten/x.yaml"}, "org", org(nil)},
		{"forget full, user", []string{"D\trepos/x.yaml", "D\timports/x.json", "A\tforgotten/x.yaml"}, "user", []Stack{}},
		{"dropped import keeps repo stack", []string{"D\timports/a.json"}, "user", r("a")},
		{"sorted, deduped, org last", []string{"M\trepos/c.yaml", "M\trepos/a.yaml", "M\timports/a.json", "M\torg/teams.yaml"}, "org", org(r("a", "c"))},
		{"org dir ignored for user", []string{"M\torg/members.yaml"}, "user", []Stack{}},
		{"space separated", []string{"M repos/a.yaml"}, "user", r("a")},
		{"empty lines", []string{"", "M\trepos/a.yaml"}, "user", r("a")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Affected(tc.diff, repos, tc.kind)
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
			_, err := Affected(tc.diff, repos, tc.kind)
			if err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("got err %v, want containing %q", err, tc.msg)
			}
		})
	}
}
