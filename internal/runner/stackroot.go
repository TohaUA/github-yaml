package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/repofile"
)

// Leaving a part of the module never destroys what it manages on GitHub
// (design "Decisions after builder check" 3, and the v0.5.0 Pages and
// Dependabot alerts resources). Provider 6.13.0 deletes every label
// github_issue_labels holds when the resource is destroyed, deletes the Pages
// site when github_repository_pages is destroyed, turns Dependabot alerts
// off when github_repository_vulnerability_alerts is destroyed, and sends
// DELETE .../automated-security-fixes when
// github_repository_dependabot_security_updates is destroyed (an archived
// repository refuses it). So a repo stack whose state holds one of them
// while the effective config no longer manages it (labels: key removed,
// labels: null, or the repo archived; pages: null; alerts and security
// updates: the repo archived) is planned in a per-stack copy of
// the root. The copy's module lacks the part's file and the copy's root
// adds a removed block with destroy = false: the plan forgets the resource,
// and GitHub keeps what it holds. OpenTofu refuses a removed block while the
// resource block still exists, even with count = 0, so the module itself is
// copied without the file (docs/opentofu-spike.md S2, variant b).
//
// The org stack has one such part: the OIDC subject template
// (github_actions_organization_oidc_subject_claim_customization_template).
// Provider 6.13.0's Delete of it PUTs include_claim_keys ["repo",
// "context"], which changes the sub claim of every repository, so removing
// org.yaml oidc.subject_claims forgets it the same way: the org stack plans
// in a copy of terraform/root/org whose module has no oidc.tf.

// unmanagePart is one part of the module a stack root can leave: the module
// file that declares it, its import block in terraform/root/repo's
// imports.blocks.hcl (dropped from the copy, whose target does not exist
// there) and the address its removed block forgets.
type unmanagePart struct {
	name, moduleFile, importBlock, removedFrom string
	// cutFile and cut: text another module file holds only because of
	// this part (a reference to its resource), cut from the copy with it.
	// Nothing is cut when the copy leaves cutFile out too (another part
	// leaves it).
	cutFile, cut string
}

// alertsDependsOn is the line of the repository module's security.tf that
// orders security updates after the alerts resource.
const alertsDependsOn = "  depends_on = [github_repository_vulnerability_alerts.this]\n"

// importBlock is the import block of imports.blocks.hcl for a singleton
// import key into a module resource, with the blank line that follows it.
func importBlock(key, to string) string {
	return "import {\n  for_each = local.import_one." + key + "\n  to       = " + to + "[0]\n  id       = each.value\n}\n\n"
}

// labelsImportBlock is the labels import of terraform/root/repo's
// imports.blocks.hcl.
var labelsImportBlock = importBlock("labels", "module.repository.github_issue_labels.this")

// unmanageParts is every part a repo stack root can leave, in the order the
// record and removed.tf list them.
var unmanageParts = []unmanagePart{
	{"labels", "labels.tf", labelsImportBlock, "module.repository.github_issue_labels.this", "", ""},
	{"pages", "pages.tf", importBlock("pages", "module.repository.github_repository_pages.this"), "module.repository.github_repository_pages.this", "", ""},
	{"vulnerability_alerts", "vulnerability_alerts.tf", importBlock("vulnerability_alerts", "module.repository.github_repository_vulnerability_alerts.this"), "module.repository.github_repository_vulnerability_alerts.this", "security.tf", alertsDependsOn},
	// security.tf also holds the dependabot_security_updates_managed output,
	// so no other module file refers to the resource.
	{"dependabot_security_updates", "security.tf", importBlock("dependabot_security_updates", "module.repository.github_repository_dependabot_security_updates.this"), "module.repository.github_repository_dependabot_security_updates.this", "", ""},
}

// oidcSubjectImportBlock is the OIDC subject template's import block in
// terraform/root/org's imports.blocks.hcl (the file's last block), with
// the blank line before it.
const oidcSubjectImportBlock = "\nimport {\n  for_each = local.import_oidc_subject\n  to       = " + oidcSubjectResource + "[0]\n  id       = each.value\n}\n"

// oidcSubjectResource is the org module's OIDC subject template.
const oidcSubjectResource = "module.organization.github_actions_organization_oidc_subject_claim_customization_template.this"

// orgUnmanageParts is every part the org stack root can leave. oidc.tf
// declares only the template; outputs.tf's oidc_subject_claims output
// refers to it and is cut from the copy.
var orgUnmanageParts = []unmanagePart{
	{"oidc_subject_claims", "oidc.tf", oidcSubjectImportBlock, oidcSubjectResource, "outputs.tf", oidcSubjectOutput},
}

// partsTable is the parts table of a stack kind.
func partsTable(kind string) []unmanagePart {
	if kind == "org" {
		return orgUnmanageParts
	}
	return unmanageParts
}

// customPropertyPart prefixes the part name of one custom property value
// a stack root forgets: custom_property:<property name>. Unlike the table
// parts it leaves the module whole (the resource still holds the defined
// properties' values): the root moves the instance to
// github_repository_custom_property.forgotten, which one removed block
// forgets. OpenTofu refuses a removed block that names one instance
// ("Resource instance address with keys is not allowed"); the moved +
// removed form, declared in the root with addresses inside
// module.repository, was planned locally on OpenTofu 1.13.11 ("1 to
// forget").
const customPropertyPart = "custom_property:"

// customPropertyAddr is the resource address custom property values live at.
const customPropertyAddr = "module.repository.github_repository_custom_property"

// lookupParts returns the entries of kind's table (partsTable) for names,
// in table order, and, for a repo stack, the property names of the
// custom_property:<name> entries, in the order given, or an error naming
// the first name that is neither. A property name holds only the
// characters org/custom-properties.yaml allows.
func lookupParts(kind string, names []string) ([]unmanagePart, []string, error) {
	table := partsTable(kind)
	var props []string
	for _, n := range names {
		if p, ok := strings.CutPrefix(n, customPropertyPart); ok && kind == "repo" {
			if !propertyName.MatchString(p) {
				return nil, nil, fmt.Errorf("unknown part %q", n)
			}
			props = append(props, p)
			continue
		}
		if !slices.ContainsFunc(table, func(p unmanagePart) bool { return p.name == n }) {
			return nil, nil, fmt.Errorf("unknown part %q", n)
		}
	}
	var out []unmanagePart
	for _, p := range table {
		if slices.Contains(names, p.name) {
			out = append(out, p)
		}
	}
	return out, props, nil
}

// propertyName is schema/custom-properties.schema.json's propertyNames
// pattern.
var propertyName = regexp.MustCompile(`^[A-Za-z0-9_$#-]{1,75}$`)

// UnmanageFile is the record, relative to the config dir, that a stack's
// saved plan was made in its stack root (stackRoot with parts): the part
// names, one per line. apply and show rebuild that root and run there. plan
// removes it before planning and writes it only for such a plan.
func UnmanageFile(s Stack) string {
	if s.Kind == "org" {
		return filepath.Join(".plans", "org.unmanage")
	}
	return filepath.Join(".plans", "repos", s.Repo+".unmanage")
}

// legacyUnmanageLabelsFile is v0.4's record (labels only). Nothing reads it;
// plan, forget and removeStalePlans remove it.
func legacyUnmanageLabelsFile(s Stack) string {
	return filepath.Join(".plans", "repos", s.Repo+".unmanage-labels")
}

func (e *engine) unmanageFile(s Stack) string {
	return filepath.Join(e.dir, UnmanageFile(s))
}

// stackRoot is the root a stack plans in. With no parts it is the shared
// extracted root. With parts, it rebuilds, under the config dir's
// git-ignored .terraform-data/stacks/<repo>/ (the org stack:
// .terraform-data/org-root/, as a repository may be named org), the
// extracted root (terraform/root/repo or terraform/root/org), its module
// (terraform/modules/repository or terraform/modules/organization) and
// schema/ at the same relative paths (so the module source and the schema
// path resolve to the copy unchanged), with each part's module file left
// out, each part's import block dropped from the import blocks and
// removed.tf added, and returns the copy's root.
func (e *engine) stackRoot(s Stack, parts []string) (string, error) {
	if len(parts) == 0 {
		return e.rootDir(s), nil
	}
	ps, props, err := lookupParts(s.Kind, parts)
	if err != nil {
		return "", fmt.Errorf("runner: stack root: %w", err)
	}
	skip := map[string]bool{}
	var names []string
	removed := ""
	for _, p := range ps {
		skip[p.moduleFile] = true
		names = append(names, p.name)
		removed += "removed {\n  from = " + p.removedFrom + "\n  lifecycle {\n    destroy = false\n  }\n}\n"
	}
	for _, p := range props {
		names = append(names, "custom property "+p)
		removed += "moved {\n  from = " + customPropertyAddr + ".this[\"" + p + "\"]\n  to   = " + customPropertyAddr + ".forgotten[\"" + p + "\"]\n}\n"
	}
	if len(props) > 0 {
		removed += "removed {\n  from = " + customPropertyAddr + ".forgotten\n  lifecycle {\n    destroy = false\n  }\n}\n"
	}
	removed = "# Generated by github-yaml: the effective config no longer manages " + strings.Join(names, ", ") +
		", so they leave state without being destroyed.\n" + removed

	base := filepath.Join(e.dir, ".terraform-data", "stacks", s.Repo)
	rootRel, modRel := filepath.Join("terraform", "root", "repo"), filepath.Join("terraform", "modules", "repository")
	if s.Kind == "org" {
		base = filepath.Join(e.dir, ".terraform-data", "org-root")
		rootRel, modRel = filepath.Join("terraform", "root", "org"), filepath.Join("terraform", "modules", "organization")
	}
	if err := os.RemoveAll(base); err != nil {
		return "", fmt.Errorf("runner: stack root: %w", err)
	}
	root := filepath.Join(base, rootRel)
	copies := []struct {
		rel  string
		skip func(name string) bool
	}{
		{rootRel, nil},
		{modRel, func(n string) bool { return skip[n] }},
		{"schema", nil},
	}
	for _, c := range copies {
		if err := copyFiles(filepath.Join(e.root, c.rel), filepath.Join(base, c.rel), c.skip); err != nil {
			return "", fmt.Errorf("runner: stack root: %w", err)
		}
	}
	blocks := filepath.Join(root, importBlocksFile)
	b, err := os.ReadFile(blocks)
	if err != nil {
		return "", fmt.Errorf("runner: stack root: %w", err)
	}
	text := string(b)
	for _, p := range ps {
		if strings.Count(text, p.importBlock) != 1 {
			return "", fmt.Errorf("runner: stack root: the %s import block is not in the import blocks exactly once", p.name)
		}
		text = strings.Replace(text, p.importBlock, "", 1)
	}
	if err := os.WriteFile(blocks, []byte(text), 0o644); err != nil {
		return "", fmt.Errorf("runner: stack root: %w", err)
	}
	for _, p := range ps {
		if p.cutFile == "" || skip[p.cutFile] {
			continue
		}
		f := filepath.Join(base, modRel, p.cutFile)
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("runner: stack root: %w", err)
		}
		if strings.Count(string(b), p.cut) != 1 {
			return "", fmt.Errorf("runner: stack root: the %s reference is not in %s exactly once", p.name, p.cutFile)
		}
		if err := os.WriteFile(f, []byte(strings.Replace(string(b), p.cut, "", 1)), 0o644); err != nil {
			return "", fmt.Errorf("runner: stack root: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "removed.tf"), []byte(removed), 0o644); err != nil {
		return "", fmt.Errorf("runner: stack root: %w", err)
	}
	return root, nil
}

// copyFiles copies the regular files directly in src into dst (created),
// leaving out those skip reports; subdirectories (tests, .terraform) are not
// copied.
func copyFiles(src, dst string, skip func(string) bool) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, en := range entries {
		if !en.Type().IsRegular() || (skip != nil && skip(en.Name())) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(src, en.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, en.Name()), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// unmanagedParts returns, in table order, the parts a repo stack must
// leave: st (the stack's state) holds the part's module.repository resource
// and the effective config does not manage it. Then, sorted,
// custom_property:<name> for each custom property value in state whose
// property org/custom-properties.yaml does not define (an absent file
// defines none): the plan would otherwise destroy it, which clears the
// value on GitHub, while the property's definition is no longer managed.
// When the org stack deleted the definition, the destroy could not even
// run: deleting a definition clears its values on every repository, and a
// later PATCH of a null value for it returns 422 "Unexpected property
// '<name>'" (both verified against the GitHub REST API on 2026-12-05), so
// forgetting is what leaves state and GitHub in step. labels:
// repofile.Labels says unmanaged; pages: the effective pages is null;
// vulnerability_alerts and
// dependabot_security_updates: the repository is archived (the module has
// neither resource for one; GitHub turns security updates off on archive,
// issue #41).
//
// The org stack leaves oidc_subject_claims when st holds the OIDC subject
// template and org.yaml has no oidc.subject_claims.
func (e *engine) unmanagedParts(s Stack, st *tfState) ([]string, error) {
	if st == nil {
		return nil, nil
	}
	if s.Kind == "org" {
		if !st.hasIn("module.organization", "github_actions_organization_oidc_subject_claim_customization_template") {
			return nil, nil
		}
		o, err := repofile.OrgOIDC(e.dir)
		if err != nil || o.SubjectClaimsSet {
			return nil, err
		}
		return []string{"oidc_subject_claims"}, nil
	}
	if s.Kind != "repo" {
		return nil, nil
	}
	var out []string
	if st.has("github_issue_labels") {
		_, managed, _, err := repofile.Labels(e.dir, s.Repo)
		if err != nil {
			return nil, err
		}
		if !managed {
			out = append(out, "labels")
		}
	}
	if st.has("github_repository_pages") {
		m, err := repofile.Merged(e.dir, s.Repo)
		if err != nil {
			return nil, err
		}
		if m["pages"] == nil {
			out = append(out, "pages")
		}
	}
	alerts, updates := st.has("github_repository_vulnerability_alerts"), st.has("github_repository_dependabot_security_updates")
	if alerts || updates {
		meta, err := repofile.Effective(e.dir, s.Repo)
		if err != nil {
			return nil, err
		}
		if meta.Archived && alerts {
			out = append(out, "vulnerability_alerts")
		}
		if meta.Archived && updates {
			out = append(out, "dependabot_security_updates")
		}
	}
	if keys := st.keys("github_repository_custom_property"); len(keys) > 0 {
		defs, _, err := repofile.CustomProperties(e.dir)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if _, ok := defs[k]; !ok {
				out = append(out, customPropertyPart+k)
			}
		}
	}
	return out, nil
}

// keys returns, sorted, the string instance keys of module.repository's
// <typ>.this in the state.
func (st *tfState) keys(typ string) []string {
	var out []string
	for _, r := range st.Resources {
		if r.Mode != "managed" || r.Module != "module.repository" || r.Type != typ || r.Name != "this" {
			continue
		}
		for _, in := range r.Instances {
			if k, ok := in.IndexKey.(string); ok {
				out = append(out, k)
			}
		}
	}
	slices.Sort(out)
	return out
}

// has reports whether the state holds an instance of module.repository's
// <typ>.this.
func (st *tfState) has(typ string) bool { return st.hasIn("module.repository", typ) }

// hasIn reports whether the state holds an instance of module's <typ>.this.
func (st *tfState) hasIn(module, typ string) bool {
	for _, r := range st.Resources {
		if r.Mode == "managed" && r.Module == module && r.Type == typ && r.Name == "this" && len(r.Instances) > 0 {
			return true
		}
	}
	return false
}

// planRoot is the root a stack's saved plan was made in: its stack root,
// rebuilt for the parts plan recorded in UnmanageFile, else the shared root.
func (e *engine) planRoot(s Stack) (string, error) {
	b, err := os.ReadFile(e.unmanageFile(s))
	if errors.Is(err, fs.ErrNotExist) {
		return e.rootDir(s), nil
	}
	if err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	var parts []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}
	if _, _, err := lookupParts(s.Kind, parts); err != nil {
		return "", fmt.Errorf("runner: %s: %w", UnmanageFile(s), err)
	}
	return e.stackRoot(s, parts)
}

// oidcSubjectOutput is the org module's outputs.tf output that refers to
// the OIDC subject template, with the blank line before it.
const oidcSubjectOutput = "\noutput \"oidc_subject_claims\" {\n" +
	"  description = \"include_claim_keys of the managed OIDC subject claim template; null when org.yaml has no oidc.subject_claims.\"\n" +
	"  value       = one(github_actions_organization_oidc_subject_claim_customization_template.this[*].include_claim_keys)\n" +
	"}\n"
