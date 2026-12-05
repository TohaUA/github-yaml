package internal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/repofile"
	"gopkg.in/yaml.v3"
)

// The export -> Terraform seam: every exporter golden (repos/ and org/ as
// `github-yaml export` writes them) is planned by the real root with a mock
// provider and, as var.imports_file, the import map internal/imports
// resolves from the same API fixture; the root's output.import_keys must
// equal that map, less pages for a repo (seamWant). An entry the root drops (key mismatch, case, filtering)
// or a golden the root cannot load fails here.

// Every import target of each root, overridden so the mock provider accepts
// the imports (it refuses an import into a target without an override).
var seamOverrides = map[string]string{
	"repo": `
  override_resource {
    target = module.repository.github_repository.this
  }
  override_resource {
    target = module.repository.github_branch_default.this
  }
  override_resource {
    target = module.repository.github_repository_ruleset.this
  }
  override_resource {
    target = module.repository.github_branch_protection.this
  }
  override_resource {
    target = module.repository.github_repository_collaborators.this
  }
  override_resource {
    target = module.repository.github_repository_dependabot_security_updates.this
  }
  override_resource {
    target = module.repository.github_actions_repository_permissions.this
  }
  override_resource {
    target = module.repository.github_workflow_repository_permissions.this
  }
  override_resource {
    target = module.repository.github_repository_deploy_key.this
  }
  override_resource {
    target = module.repository.github_actions_variable.this
  }
  override_resource {
    target = module.repository.github_repository_environment.this
  }
  override_resource {
    target = module.repository.github_repository_environment_deployment_policy.this
  }
  override_resource {
    target = module.repository.github_issue_labels.this
  }
  override_resource {
    target = module.repository.github_repository_vulnerability_alerts.this
  }
  override_resource {
    target = module.repository.github_repository_pages.this
  }
  override_resource {
    target = module.repository.github_repository_custom_property.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "%VISIBILITY%" }
  }
`,
	"org": `
  override_resource {
    target = module.organization.github_organization_settings.this
  }
  override_resource {
    target = module.organization.github_membership.this
  }
  override_resource {
    target = module.organization.github_team.this
  }
  override_resource {
    target = module.organization.github_team_members.this
  }
  override_resource {
    target = module.organization.github_actions_runner_group.this
  }
  override_resource {
    target = module.organization.github_actions_organization_permissions.this
  }
  override_resource {
    target = module.organization.github_organization_custom_properties.this
  }
  override_resource {
    target = module.organization.github_organization_ruleset.this
  }
  override_resource {
    target = module.organization.github_actions_organization_oidc_subject_claim_customization_template.this
  }
  override_data {
    target = data.github_repository.runner_group
    values = { repo_id = 555 }
  }
`,
}

// copyTree copies src into dst, skipping .terraform directories and the
// roots' own tests (only the generated seam tests run).
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".terraform" || d.Name() == "tests") {
			return fs.SkipDir
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestExportGoldensSeamTerraform(t *testing.T) {
	tf, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	root := repoRoot(t)
	work := t.TempDir()
	for _, d := range []string{"terraform", "schema"} {
		copyTree(t, filepath.Join(root, d), filepath.Join(work, d))
	}

	exported := filepath.Join(root, "internal", "export", "testdata")
	goldens := filepath.Join(root, "internal", "imports", "testdata")
	entries, err := os.ReadDir(goldens)
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string][]string{} // root -> run blocks
	var cases []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		var rootKind, imports string
		switch {
		case exists(filepath.Join(goldens, name, "org.json")):
			rootKind, imports = "org", filepath.Join(goldens, name, "org.json")
		case exists(filepath.Join(goldens, name, "demo.json")):
			rootKind, imports = "repo", filepath.Join(goldens, name, "demo.json")
		default:
			t.Fatalf("imports golden %s holds neither demo.json nor org.json", name)
		}
		src := filepath.Join(exported, name)
		cfg := filepath.Join(work, "configs", name)
		for _, d := range []string{"repos", "org"} {
			if exists(filepath.Join(src, d)) {
				copyTree(t, filepath.Join(src, d), filepath.Join(cfg, d))
			}
		}
		vars := fmt.Sprintf("    config_dir   = %q\n    imports_file = %q\n", cfg, imports)
		want := imports
		if rootKind == "repo" {
			want = seamWant(t, imports, cfg, filepath.Join(work, "want", name+".json"))
		}
		if rootKind == "repo" {
			owner, kind := "acme-org", "org"
			if name == "user" {
				owner, kind = "jdoe", "user"
			}
			vars += fmt.Sprintf("    owner      = %q\n    owner_kind = %q\n    repo       = \"demo\"\n", owner, kind)
		}
		overrides := seamOverrides[rootKind]
		if rootKind == "repo" {
			// The live repository has the exported visibility (no change).
			meta, err := repofile.Effective(cfg, "demo")
			if err != nil {
				t.Fatal(err)
			}
			overrides = strings.ReplaceAll(overrides, "%VISIBILITY%", meta.Visibility)
		}
		extra := ""
		if rootKind == "org" {
			extra = seamPropertyOrder(t, src)
		}
		runs[rootKind] = append(runs[rootKind], fmt.Sprintf(`run %q {
  command = plan

  variables {
%s  }
%s
  assert {
    condition     = jsonencode(output.import_keys) == jsonencode(jsondecode(file(%q)))
    error_message = "%s: output.import_keys is not %s: ${jsonencode(output.import_keys)}"
  }
%s}
`, name, vars, overrides, want, name, filepath.Base(imports)+seamWantNote(want != imports), extra))
		cases = append(cases, rootKind+"/"+name)
	}
	slices.Sort(cases)
	// The goldens this seam was written for must all be covered.
	for _, want := range []string{"repo/full", "repo/archived_children", "repo/deployment_policies", "org/org_members", "org/org_rulesets", "org/org_unmodeled"} {
		if !slices.Contains(cases, want) {
			t.Fatalf("golden %s not found; cases %v", want, cases)
		}
	}
	t.Logf("cases: %v", cases)

	for _, rootKind := range []string{"repo", "org"} {
		t.Run(rootKind, func(t *testing.T) {
			dir := filepath.Join(work, "terraform", "root", rootKind)
			if err := os.MkdirAll(filepath.Join(dir, "tests"), 0o755); err != nil {
				t.Fatal(err)
			}
			body := "mock_provider \"github\" {}\n\n"
			if rootKind == "org" {
				body += "variables {\n  org           = \"acme-org\"\n  billing_email = \"billing@example.test\"\n}\n\n"
			}
			body += strings.Join(runs[rootKind], "\n")
			if err := os.WriteFile(filepath.Join(dir, "tests", "seam.tftest.hcl"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_IN_AUTOMATION=1",
				"GITHUB_APP_ID=1", "GITHUB_APP_INSTALLATION_ID=1", "GITHUB_APP_PEM_FILE=dummy")
			run := func(args ...string) {
				t.Helper()
				cmd := exec.Command(tf, append([]string{"-chdir=" + dir}, args...)...)
				cmd.Env = env
				var out bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &out
				if err := cmd.Run(); err != nil {
					t.Fatalf("tofu %v: %v\n%s", args, err, out.String())
				}
				if args[0] == "test" {
					t.Logf("%s", lastLine(out.String()))
				}
			}
			run("init", "-backend=false", "-input=false", "-lockfile=readonly")
			run("test", "-no-color")
		})
	}
}

// seamWant is the import map a repo root must keep for an exported config:
// the golden without pages, and with only the custom_properties names the
// exported repo file sets. Export always writes pages: null (a live site
// is reported, not managed), so the root drops the pages entry by design;
// export leaves out a custom property value equal to the property's
// default and an enterprise-level property's value, and the root keeps only
// the names the effective config lists. Every other key must survive. It
// writes the map to out and returns out.
func seamWant(t *testing.T, golden, cfg, out string) string {
	t.Helper()
	b, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", golden, err)
	}
	delete(m, "pages")
	if cp, ok := m["custom_properties"].(map[string]any); ok {
		merged, err := repofile.Merged(cfg, "demo")
		if err != nil {
			t.Fatal(err)
		}
		set, _ := merged["custom_properties"].(map[string]any)
		for k := range cp {
			if _, ok := set[k]; !ok {
				delete(cp, k)
			}
		}
		if len(cp) == 0 {
			delete(m, "custom_properties")
		}
	}
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// seamPropertyOrder is one assert per org ruleset the golden in src holds
// with a property condition: the root must hand the module its include and
// exclude conditions, and each condition's values, in the order GitHub
// lists them in src/api.json (the module sends them in that order, see
// terraform/modules/organization ruleset_property_order_as_written), so
// adoption plans no reorder of a ruleset whose conditions are not in name
// order.
func seamPropertyOrder(t *testing.T, src string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(src, "api.json"))
	if err != nil {
		return ""
	}
	var api map[string]json.RawMessage
	if err := json.Unmarshal(b, &api); err != nil {
		t.Fatalf("%s/api.json: %v", src, err)
	}
	exported, err := os.ReadFile(filepath.Join(src, "org", "rulesets.yaml"))
	if err != nil {
		return ""
	}
	var golden map[string]any
	if err := yaml.Unmarshal(exported, &golden); err != nil {
		t.Fatal(err)
	}
	type cond struct {
		Name   string   `json:"name"`
		Values []string `json:"values"`
	}
	var out strings.Builder
	for path, raw := range api {
		if !strings.HasPrefix(path, "/orgs/acme-org/rulesets/") {
			continue
		}
		var r struct {
			Name       string `json:"name"`
			Conditions struct {
				Property *struct {
					Include []struct {
						Name   string   `json:"name"`
						Values []string `json:"property_values"`
					} `json:"include"`
					Exclude []struct {
						Name   string   `json:"name"`
						Values []string `json:"property_values"`
					} `json:"exclude"`
				} `json:"repository_property"`
			} `json:"conditions"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if _, ok := golden[r.Name]; !ok || r.Conditions.Property == nil {
			continue // not exported (skipped) or a name selection
		}
		for side, cs := range map[string][]cond{"include": nil, "exclude": nil} {
			src := r.Conditions.Property.Include
			if side == "exclude" {
				src = r.Conditions.Property.Exclude
			}
			cs = []cond{}
			for _, c := range src {
				cs = append(cs, cond{c.Name, c.Values})
			}
			want, _ := json.Marshal(cs)
			expr := fmt.Sprintf("local.rulesets[%q].repositories.properties.%s", r.Name, side)
			fmt.Fprintf(&out, `  assert {
    condition     = jsonencode(%s) == jsonencode(jsondecode(%q))
    error_message = "ruleset %s: property %s is not GitHub's order %s: ${jsonencode(%s)}"
  }
`, expr, want, r.Name, side, strings.ReplaceAll(string(want), `"`, `\"`), expr)
		}
	}
	return out.String()
}

func seamWantNote(derived bool) string {
	if derived {
		return " without pages (custom_properties: the names the file sets)"
	}
	return ""
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}
