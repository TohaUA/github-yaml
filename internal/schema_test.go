// Package internal holds engine-level tests that span the schemas and the
// Terraform roots.
package internal

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// providerAddr is the provider's address in the roots' lock files, which
// `tofu init` writes against the OpenTofu registry.
const providerAddr = "registry.opentofu.org/integrations/github"

// Arguments of github_organization_settings that org.yaml settings does not
// hold: billing_email comes from TF_VAR_billing_email, and id is the
// resource ID (Optional+Computed in the SDK schema, never configured).
var settingsExcluded = []string{"billing_email", "id"}

// org.schema.json settings must list every argument of
// github_organization_settings for the provider version locked in
// terraform/root/org (settings_cover_provider_schema), so an argument added
// or removed by a provider bump fails here.
func TestSettingsCoverProviderSchema(t *testing.T) {
	tf, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("tofu not on PATH")
	}

	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	// The provider is fixed by versions.tf and the lock file alone, so those
	// two files are copied into a temporary directory and the schema is read
	// there, with nothing else of the root (`providers schema` refuses to run
	// on a root whose backend is not initialised, and the extracted roots
	// carry a generated backend.tf).
	dir := t.TempDir()
	for _, f := range []string{"versions.tf", ".terraform.lock.hcl"} {
		b, err := os.ReadFile(filepath.Join(root, "terraform", "root", "org", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// init and providers schema share one data dir, outside the source tree.
	dataDir := t.TempDir()
	runIn := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tf, append([]string{"-chdir=" + dir}, args...)...)
		cmd.Env = append(os.Environ(), "TF_DATA_DIR="+dataDir, "TF_IN_AUTOMATION=1")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("tofu %v: %v\n%s", args, err, stderr.String())
		}
		return stdout.Bytes()
	}

	runIn("init", "-backend=false", "-input=false", "-lockfile=readonly")
	out := runIn("providers", "schema", "-json")

	var ps struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas map[string]struct {
				Block struct {
					Attributes map[string]struct {
						Required bool `json:"required"`
						Optional bool `json:"optional"`
					} `json:"attributes"`
				} `json:"block"`
			} `json:"resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := json.Unmarshal(out, &ps); err != nil {
		t.Fatal(err)
	}
	res, ok := ps.ProviderSchemas[providerAddr].ResourceSchemas["github_organization_settings"]
	if !ok {
		t.Fatalf("github_organization_settings not in the %s schema", providerAddr)
	}
	var want []string
	for name, a := range res.Block.Attributes {
		if (a.Required || a.Optional) && !slices.Contains(settingsExcluded, name) {
			want = append(want, name)
		}
	}
	slices.Sort(want)

	raw, err := os.ReadFile(filepath.Join(root, "schema", "org.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	var got []string
	for name := range s.Defs["settings"].Properties {
		got = append(got, name)
	}
	slices.Sort(got)

	for _, n := range want {
		if !slices.Contains(got, n) {
			t.Errorf("org.schema.json settings lacks provider argument %s", n)
		}
	}
	for _, n := range got {
		if !slices.Contains(want, n) {
			t.Errorf("org.schema.json settings has %s, which is not a provider argument", n)
		}
	}
	if len(want) == 0 {
		t.Fatal("provider schema listed no arguments")
	}
}

// Both roots pin the provider's legacy client (the v6.13.0 default, and the
// client every proof ran on) and its retry count as literals, so neither the
// shell (GITHUB_LEGACY_CLIENT) nor a provider default change can switch it.
// terraform test cannot assert provider arguments, hence hclparse.
func TestRootsPinProviderClient(t *testing.T) {
	for _, f := range []string{"../terraform/root/repo/providers.tf", "../terraform/root/org/providers.tf"} {
		file, diags := hclparse.NewParser().ParseHCLFile(f)
		if diags.HasErrors() {
			t.Fatalf("%s: %s", f, diags)
		}
		var provider *hclsyntax.Block
		for _, b := range file.Body.(*hclsyntax.Body).Blocks {
			if b.Type == "provider" && len(b.Labels) == 1 && b.Labels[0] == "github" {
				provider = b
			}
		}
		if provider == nil {
			t.Fatalf("%s: no provider \"github\" block", f)
		}
		for name, want := range map[string]cty.Value{"legacy_client": cty.True, "max_retries": cty.NumberIntVal(3)} {
			attr, ok := provider.Body.Attributes[name]
			if !ok {
				t.Errorf("%s: provider \"github\" does not set %s", f, name)
				continue
			}
			got, diags := attr.Expr.Value(nil)
			if diags.HasErrors() {
				t.Errorf("%s: %s is not a literal: %s", f, name, diags)
				continue
			}
			if !got.Type().Equals(want.Type()) || !got.Equals(want).True() {
				t.Errorf("%s: %s = %#v, want %#v", f, name, got, want)
			}
		}
	}
}
