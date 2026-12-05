package export

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func exportOrg(t *testing.T, tc string, admins []string) (files map[string]map[string]any, unsupported []string) {
	t.Helper()
	_, c := newFake(t, loadRoutes(t, "org_base", tc))
	// A fixture whose goldens hold org/custom-properties.yaml is an opted-in
	// config repo; any other has not opted in.
	props := PropertiesOff
	if _, err := os.Stat(filepath.Join("testdata", tc, "org", "custom-properties.yaml")); err == nil {
		props = PropertiesOn
	}
	// Likewise org/rulesets.yaml for org rulesets.
	rulesets := PropertiesOff
	if _, err := os.Stat(filepath.Join("testdata", tc, "org", "rulesets.yaml")); err == nil {
		rulesets = PropertiesOn
	}
	out, uns, err := Org(c, "acme-org", admins, props, rulesets)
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
		if schema == "rulesets" {
			schema = "org-rulesets" // repo files have rulesets under schema repo
		}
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
	_, _, err := Org(c, "acme-org", []string{"Admin1"}, PropertiesOff, PropertiesOff)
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

// Organization-level definitions are written to org/custom-properties.yaml
// as the module sends them; an enterprise-level one is only counted. Keys
// at the module's unset value ("" description, required false, no default,
// no allowed_values) are left out; values_editable_by is written as GitHub
// reports it.
func TestExportOrg_CustomProperties(t *testing.T) {
	files, uns := exportOrg(t, "org_custom_properties", []string{"Admin1"})
	cp, ok := files["org/custom-properties.yaml"]
	if !ok {
		t.Fatalf("org/custom-properties.yaml not written: %v", files)
	}
	if _, ok := cp["cost_center"]; ok {
		t.Error("enterprise definition cost_center exported")
	}
	team, _ := cp["team"].(map[string]any)
	if len(team) != 2 || team["value_type"] != "string" || team["values_editable_by"] != "org_actors" {
		t.Errorf("team = %v, want only value_type string and values_editable_by org_actors (as GitHub reports it)", team)
	}
	tier, _ := cp["tier"].(map[string]any)
	if tier["default_value"] != "internal" || tier["required"] != true || tier["description"] != "Deployment tier" {
		t.Errorf("tier = %v", tier)
	}
	// values_editable_by is written whenever GitHub reports it
	// (TestExportOrg_CustomPropertyValuesEditableBy).
	if tier["values_editable_by"] != "org_actors" {
		t.Errorf("tier values_editable_by = %v, want org_actors as GitHub reports it", tier["values_editable_by"])
	}
	for _, w := range []string{
		"org custom properties (enterprise): 1 (not managed)",
		"custom property team: regex is not managed",
		"custom property public_ok: require_explicit_values is not managed",
	} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
}

// No organization-level definition: adoption writes no
// org/custom-properties.yaml, so the org stack does not become
// authoritative for definitions by export alone. Opted in, the file is
// always written ({}), so export --check compares it.
func TestExportOrg_NoCustomPropertiesFile(t *testing.T) {
	files, _ := exportOrg(t, "org_members", []string{"Admin1"})
	if _, ok := files["org/custom-properties.yaml"]; ok {
		t.Error("org/custom-properties.yaml written for an org without definitions")
	}
	for props, want := range map[Properties]bool{PropertiesOff: false, PropertiesAdopt: false, PropertiesOn: true} {
		_, c := newFake(t, loadRoutes(t, "org_base", "org_members"))
		out, _, err := Org(c, "acme-org", []string{"Admin1"}, props, PropertiesOff)
		if err != nil {
			t.Fatal(err)
		}
		if b, ok := out["org/custom-properties.yaml"]; ok != want || ok && !strings.HasSuffix(string(b), "{}\n") {
			t.Errorf("props %d: org/custom-properties.yaml written=%v %q, want written=%v ({})", props, ok, b, want)
		}
	}
}

// Not opted in, the definitions are only counted, as before custom
// properties were managed: the old unsupported line, no file, no
// enterprise or regex lines, and a definition the YAML could not express
// (here a true_false and a multi_select with a default) does not fail the
// export. Opted in, the line is gone.
func TestExportOrg_CustomPropertiesNotOptedIn(t *testing.T) {
	routes := loadRoutes(t, "org_base", "org_custom_properties")
	schema := string(routes["/orgs/acme-org/properties/schema"])
	for old, def := range map[string]string{
		`"default_value": null,
      "description": "",`: `"default_value": ["go", "dart"],
      "description": "",`,
		`"default_value": null,
      "description": "Public repository allowed",`: `"default_value": "false",
      "description": "Public repository allowed",`,
	} {
		if !strings.Contains(schema, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		schema = strings.Replace(schema, old, def, 1)
	}
	routes["/orgs/acme-org/properties/schema"] = []byte(schema)
	_, c := newFake(t, routes)
	out, uns, err := Org(c, "acme-org", []string{"Admin1"}, PropertiesOff, PropertiesOff)
	if err != nil {
		t.Fatalf("Org: %v", err)
	}
	if _, ok := out["org/custom-properties.yaml"]; ok {
		t.Error("org/custom-properties.yaml written without the opt-in")
	}
	if !slices.Equal(uns, []string{"org custom properties: 5 (not managed)"}) {
		t.Errorf("unsupported = %q, want only the count line", uns)
	}
	_, c = newFake(t, loadRoutes(t, "org_base", "org_custom_properties"))
	if _, uns, err = Org(c, "acme-org", []string{"Admin1"}, PropertiesOn, PropertiesOff); err != nil {
		t.Fatal(err)
	}
	if contains(uns, "org custom properties: 5") {
		t.Errorf("opted in, unsupported still counts the definitions: %q", uns)
	}
}

// values_editable_by is written whenever GitHub reports it (org_actors
// included), so a change on GitHub shows in the plan; when GitHub omits it,
// it is left out and the module sends none (the provider keeps GitHub's).
func TestExportOrg_CustomPropertyValuesEditableBy(t *testing.T) {
	routes := loadRoutes(t, "org_base", "org_members")
	routes["/orgs/acme-org/properties/schema"] = []byte(`[{"property_name":"a","source_type":"organization","value_type":"string","values_editable_by":"org_actors"},` +
		`{"property_name":"b","source_type":"organization","value_type":"string"},` +
		`{"property_name":"c","source_type":"organization","value_type":"string","values_editable_by":null}]`)
	_, c := newFake(t, routes)
	out, _, err := Org(c, "acme-org", []string{"Admin1"}, PropertiesOn, PropertiesOff)
	if err != nil {
		t.Fatalf("Org: %v", err)
	}
	var cp map[string]map[string]any
	if err := yaml.Unmarshal(out["org/custom-properties.yaml"], &cp); err != nil {
		t.Fatal(err)
	}
	if cp["a"]["values_editable_by"] != "org_actors" {
		t.Errorf("a = %v, want values_editable_by org_actors", cp["a"])
	}
	for _, n := range []string{"b", "c"} {
		if _, ok := cp[n]["values_editable_by"]; ok {
			t.Errorf("%s = %v, want no values_editable_by", n, cp[n])
		}
	}
}

// A true_false or multi_select definition with a default fails export
// (opted in or adopting), naming the property, why and what to use instead:
// provider v6.13.0 reads such a default back as "", so the file would plan
// an update on every run. An empty default ("" or []) is no default.
func TestExportOrg_CustomPropertyNoDefaultTypes(t *testing.T) {
	for name, tc := range map[string]struct {
		def  string
		want []string // nil: no failure
	}{
		"true_false default":       {`{"property_name":"ok","value_type":"true_false","required":true,"default_value":"false"}`, []string{"custom property ok", "true_false", "v6.13.0", `single_select with allowed_values ["true", "false"]`}},
		"multi_select one value":   {`{"property_name":"langs","value_type":"multi_select","allowed_values":["go","dart"],"default_value":["go"]}`, []string{"custom property langs", "multi_select", "v6.13.0", "single_select"}},
		"multi_select two values":  {`{"property_name":"langs","value_type":"multi_select","allowed_values":["go","dart"],"default_value":["go","dart"]}`, []string{"custom property langs", "multi_select", "v6.13.0"}},
		"multi_select string":      {`{"property_name":"langs","value_type":"multi_select","allowed_values":["go","dart"],"default_value":"go"}`, []string{"custom property langs", "multi_select"}},
		"list default on a string": {`{"property_name":"team","value_type":"string","default_value":["a"]}`, []string{"custom property team", "list"}},
		"true_false no default":    {`{"property_name":"ok","value_type":"true_false","default_value":null}`, nil},
		"true_false empty default": {`{"property_name":"ok","value_type":"true_false","default_value":""}`, nil},
		"multi_select empty list":  {`{"property_name":"langs","value_type":"multi_select","allowed_values":["go"],"default_value":[]}`, nil},
		"single_select true/false": {`{"property_name":"ok","value_type":"single_select","allowed_values":["true","false"],"required":true,"default_value":"false"}`, nil},
	} {
		for _, props := range []Properties{PropertiesAdopt, PropertiesOn} {
			routes := loadRoutes(t, "org_base", "org_members")
			routes["/orgs/acme-org/properties/schema"] = []byte(`[` + tc.def + `]`)
			_, c := newFake(t, routes)
			out, _, err := Org(c, "acme-org", []string{"Admin1"}, props, PropertiesOff)
			if tc.want == nil {
				if err != nil {
					t.Errorf("%s (props %d): %v", name, props, err)
				} else if strings.Contains(string(out["org/custom-properties.yaml"]), "default_value") && !strings.Contains(name, "single_select") {
					t.Errorf("%s (props %d): wrote a default:\n%s", name, props, out["org/custom-properties.yaml"])
				}
				continue
			}
			if err == nil {
				t.Errorf("%s (props %d): no error", name, props)
				continue
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%s (props %d): err %q lacks %q", name, props, err, w)
				}
			}
		}
	}
}

// Opted in, branch and tag rulesets are written to org/rulesets.yaml as the
// org module sends them, so adoption plans imports only: every key at the
// module's default value is written too (as the repository export does),
// bypass actors as GitHub lists them (no actor_id for OrganizationAdmin),
// a property selection with the property's name and values, and a name
// selection with exclude and protected. The push ruleset and the
// enterprise-level one are counted, the one selecting repositories by ID is
// reported and left out, and each unmodeled rule and parameter is
// reported. The old count line is gone.
func TestExportOrg_Rulesets(t *testing.T) {
	files, uns := exportOrg(t, "org_rulesets", []string{"Admin1"})
	rs, ok := files["org/rulesets.yaml"]
	if !ok {
		t.Fatalf("org/rulesets.yaml not written: %v", files)
	}
	if got := slices.Sorted(maps.Keys(rs)); !slices.Equal(got, []string{"prod-main", "release-tags"}) {
		t.Fatalf("rulesets %v", got)
	}
	prod, _ := rs["prod-main"].(map[string]any)
	repos, _ := prod["repositories"].(map[string]any)
	props, _ := repos["properties"].(map[string]any)
	// Ordered lists in GitHub's order (tier before area, payments before
	// core), which the module sends back as written: adoption plans no
	// reorder.
	if got := fmt.Sprint(props["include"]); got != "[map[name:tier values:[prod]] map[name:area values:[payments core]]]" || repos["names"] != nil {
		t.Errorf("prod-main repositories.properties.include = %s (repositories %v)", got, repos)
	}
	if got := fmt.Sprint(props["exclude"]); got != "[map[name:stage values:[sunset]]]" {
		t.Errorf("prod-main repositories.properties.exclude = %s", got)
	}
	bypass, _ := prod["bypass"].([]any)
	if len(bypass) != 2 {
		t.Fatalf("prod-main bypass = %v", prod["bypass"])
	}
	if admin, _ := bypass[0].(map[string]any); admin["actor_type"] != "OrganizationAdmin" || admin["mode"] != "always" || admin["actor_id"] != nil {
		t.Errorf("bypass[0] = %v, want OrganizationAdmin without actor_id", admin)
	}
	tags, _ := rs["release-tags"].(map[string]any)
	names, _ := tags["repositories"].(map[string]any)["names"].(map[string]any)
	if tags["target"] != "tag" || tags["enforcement"] != "evaluate" || names["protected"] != true || fmt.Sprint(names["exclude"]) != "[sandbox-*]" {
		t.Errorf("release-tags = %v", tags)
	}
	for _, w := range []string{
		"org rulesets (push): 1 (not managed)",
		"org rulesets (enterprise): 1 (not managed)",
		"org ruleset by-id: repository_id condition is not modeled; not exported (not managed)",
		"org ruleset prod-main: commit_message_pattern (not managed)",
		"org ruleset prod-main: pull_request required_reviewers: 1 (not managed)",
		"org ruleset merge-train: merge_queue (not managed: provider v6.13.0 cannot keep it; the whole ruleset is left unmanaged)",
		"org ruleset by-user: bypass actor type User is not modeled; not exported (not managed)",
		"org ruleset no-repos: a ruleset without a repository_name or repository_property condition is not modeled; not exported (not managed)",
		"org ruleset ent-prop: property condition on cost_center, which has no organization-level definition; not exported (not managed)",
		"org ruleset bad-value: property condition on tier: staging is not one of prod, internal; not exported (not managed)",
	} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
	if contains(uns, "org rulesets: 10") {
		t.Errorf("opted in, unsupported still has the count line: %q", uns)
	}
}

// Org rulesets are opt-in: not opted in, the rulesets are only counted, as
// before org rulesets were managed (the old line, no file, no ruleset read
// in full). Adopting (no org/org.yaml yet) writes the file only for an org
// with a branch or tag ruleset; opted in, it is always written ({} without
// one).
func TestExportOrg_RulesetsOptIn(t *testing.T) {
	f, c := newFake(t, loadRoutes(t, "org_base", "org_rulesets"))
	out, uns, err := Org(c, "acme-org", []string{"Admin1"}, PropertiesOn, PropertiesOff)
	if err != nil {
		t.Fatalf("Org: %v", err)
	}
	if _, ok := out["org/rulesets.yaml"]; ok {
		t.Error("org/rulesets.yaml written without the opt-in")
	}
	if !contains(uns, "org rulesets: 10 (not managed)") {
		t.Errorf("unsupported %q lacks the count line", uns)
	}
	for _, u := range uns {
		if strings.HasPrefix(u, "org ruleset ") || strings.HasPrefix(u, "org rulesets (") {
			t.Errorf("not opted in, unsupported has %q", u)
		}
	}
	if got := f.Requested("/orgs/acme-org/rulesets/"); len(got) != 0 {
		t.Errorf("not opted in, read %v", got)
	}

	_, c = newFake(t, loadRoutes(t, "org_base", "org_rulesets"))
	if out, _, err = Org(c, "acme-org", []string{"Admin1"}, PropertiesOn, PropertiesAdopt); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["org/rulesets.yaml"]; !ok {
		t.Error("adoption of an org with branch rulesets wrote no org/rulesets.yaml")
	}

	for props, want := range map[Properties]bool{PropertiesOff: false, PropertiesAdopt: false, PropertiesOn: true} {
		_, c := newFake(t, loadRoutes(t, "org_base", "org_members"))
		out, _, err := Org(c, "acme-org", []string{"Admin1"}, PropertiesOff, props)
		if err != nil {
			t.Fatal(err)
		}
		if b, ok := out["org/rulesets.yaml"]; ok != want || ok && !strings.HasSuffix(string(b), "{}\n") {
			t.Errorf("rulesets %d: org/rulesets.yaml written=%v %q, want written=%v ({})", props, ok, b, want)
		}
	}
}
