package export

import (
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func exportOrg(t *testing.T, tc string, admins []string) (files map[string]map[string]any, unsupported []string) {
	t.Helper()
	_, c := newFake(t, loadRoutes(t, "org_base", tc))
	out, uns, err := Org(c, "acme-org", admins)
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
	golden(t, tc, "unsupported.txt", unsupportedText(uns))
	mustValidate(t, "acme-org", "org", out)
	return files, uns
}

func TestExportOrg_Members(t *testing.T) {
	files, uns := exportOrg(t, "org_members", []string{"Admin1"})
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
	if _, ok := files["org/runner-groups.yaml"]["Default"]; ok {
		t.Error("runner-groups.yaml lists Default")
	}
}

func TestExportOrg_ReportsUnmodeled(t *testing.T) {
	_, uns := exportOrg(t, "org_unmodeled", []string{"Admin1"})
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

// members_can_create_pages has the provider Default true. Read stores false
// for a field GitHub does not return, and a missing key is null, so the
// plan would send true over a value the token cannot see. Export fails.
func TestExportOrg_DefaultedSettingMissingFails(t *testing.T) {
	_, c := newFake(t, loadRoutes(t, "org_base", "org_setting_missing"))
	_, _, err := Org(c, "acme-org", []string{"Admin1"})
	if err == nil || !strings.Contains(err.Error(), "members_can_create_pages") {
		t.Fatalf("Org err = %v, want an error naming members_can_create_pages", err)
	}
}

// Without the key the module's default all would apply over a live selected.
// The repository list is not modeled: GitHub's list stays (the module
// ignores enabled_repositories_config) and export reports it.
func TestExportOrg_ActionsSelectedRepositories(t *testing.T) {
	files, uns := exportOrg(t, "org_actions_selected", []string{"Admin1"})
	actions, _ := files["org/org.yaml"]["actions"].(map[string]any)
	if actions["enabled_repositories"] != "selected" {
		t.Errorf("actions.enabled_repositories = %v, want selected", actions["enabled_repositories"])
	}
	want := "org actions: enabled_repositories selected: the repository list is not modeled (kept as GitHub has it)"
	if !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
}
