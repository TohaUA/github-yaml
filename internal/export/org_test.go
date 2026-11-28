package export

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func exportOrg(t *testing.T, tc string, admins []string) (files map[string]map[string]any, imports map[string]any, unsupported []string) {
	t.Helper()
	_, c := newFake(t, loadRoutes(t, "org_base", tc))
	out, imp, uns, err := Org(c, "acme-org", admins)
	if err != nil {
		t.Fatalf("Org: %v", err)
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	sort.Strings(names)
	files = map[string]map[string]any{}
	for _, n := range names {
		golden(t, tc, n, out[n])
		schema := strings.TrimSuffix(strings.TrimPrefix(n, "org/"), ".yaml")
		want := "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.1.0/schema/" + schema + ".schema.json\n"
		if !strings.HasPrefix(string(out[n]), want) {
			t.Errorf("%s: missing header %q", n, want)
		}
		var m map[string]any
		if err := yaml.Unmarshal(out[n], &m); err != nil {
			t.Fatal(err)
		}
		files[n] = m
	}
	golden(t, tc, "imports/org.json", imp)
	golden(t, tc, "unsupported.txt", unsupportedText(uns))
	mustValidate(t, "acme-org", "org", out)
	if err := json.Unmarshal(imp, &imports); err != nil {
		t.Fatal(err)
	}
	return files, imports, uns
}

func TestExportOrg_Members(t *testing.T) {
	files, imp, uns := exportOrg(t, "org_members", []string{"Admin1"})
	for _, n := range []string{"org/org.yaml", "org/members.yaml", "org/teams.yaml", "org/runner-groups.yaml"} {
		if _, ok := files[n]; !ok {
			t.Errorf("%s not written", n)
		}
	}
	m := files["org/members.yaml"]
	if len(m) != 3 || m["Admin1"] != "admin" || m["user2"] != "member" || m["jdoe"] != "member" {
		t.Errorf("members.yaml = %v", m)
	}
	pa, _ := files["org/org.yaml"]["protected_admins"].([]any)
	if len(pa) != 1 || pa[0] != "Admin1" {
		t.Errorf("protected_admins = %v", pa)
	}
	settings, _ := files["org/org.yaml"]["settings"].(map[string]any)
	if len(settings) != 25 {
		t.Errorf("settings has %d keys, want all 25: %v", len(settings), settings)
	}
	if _, ok := settings["billing_email"]; ok {
		t.Error("settings writes billing_email")
	}
	if settings["company"] != "" {
		t.Errorf("null company = %v, want empty string (what the provider reads back)", settings["company"])
	}
	if imp["settings"] != "1000001" || imp["actions_permissions"] != "acme-org" {
		t.Errorf("imports = %v", imp)
	}
	if ms, _ := imp["memberships"].(map[string]any); ms["Admin1"] != "acme-org:Admin1" || ms["user2"] != "acme-org:user2" {
		t.Errorf("memberships import = %v", imp["memberships"])
	}
	core, _ := files["org/teams.yaml"]["core"].(map[string]any)
	cm, _ := core["members"].(map[string]any)
	if len(cm) != 2 || cm["Admin1"] != "maintainer" || cm["jdoe"] != "member" {
		t.Errorf("core members = %v, want only its direct members Admin1 and jdoe (second page)", cm)
	}
	if _, ok := cm["user2"]; ok {
		t.Error("child-team member user2 listed in the parent team core")
	}
	for _, u := range uns {
		if strings.Contains(u, "child teams") {
			t.Errorf("stale nested-team entry: %q", u)
		}
	}
	if tm, _ := imp["team_members"].(map[string]any); len(tm) != 2 || tm["core"] != "core" {
		t.Errorf("team_members import = %v (teams without members have none)", imp["team_members"])
	}
	if tms, _ := imp["teams"].(map[string]any); tms["core"] != "2001" || tms["empty-team"] != "2003" {
		t.Errorf("teams import = %v", imp["teams"])
	}
	if rg, _ := imp["runner_groups"].(map[string]any); len(rg) != 1 || rg["ci"] != "7" {
		t.Errorf("runner_groups import = %v (Default must not appear)", imp["runner_groups"])
	}
	if _, ok := files["org/runner-groups.yaml"]["Default"]; ok {
		t.Error("runner-groups.yaml lists Default")
	}
}

func TestExportOrg_ReportsUnmodeled(t *testing.T) {
	_, _, uns := exportOrg(t, "org_unmodeled", []string{"Admin1"})
	for _, w := range []string{
		"org rulesets: 1", "org webhooks: 1", "org actions variables: 1", "org custom properties: 1",
		"runner group Default: not managed",
		"org setting members_can_create_internal_repositories: not returned for this token",
	} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
}
