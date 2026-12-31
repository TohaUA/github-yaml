package docfacts

import (
	"strings"
	"testing"
)

// howtoRunbook maps each runbook section of the config README that init
// writes to the engine page that covers the same task.
var howtoRunbook = map[string]string{
	"Org check":                                "docs/how-to/organization.md#check-the-organization-stack",
	"First adoption":                           "docs/how-to/repositories.md#adopt-all-your-repositories",
	"Add a repository":                         "docs/how-to/repositories.md#create-a-repository",
	"Change a setting":                         "docs/how-to/repositories.md#change-a-setting",
	"Archive a repository":                     "docs/how-to/repositories.md#archive-a-repository",
	"Rename a repository":                      "docs/how-to/repositories.md#rename-a-repository",
	"Retire a repository":                      "docs/how-to/repositories.md#stop-managing-a-repository-that-left",
	"Upgrade the engine":                       "docs/upgrading.md#update-flow",
	"Adopt a repository created in the UI":     "docs/how-to/repositories.md#adopt-one-repository",
	"Drift: revert":                            "docs/how-to/drift.md#undo-a-change-made-on-github",
	"Drift: accept live state":                 "docs/how-to/drift.md#keep-a-change-made-on-github",
	"Keep or remove an object added in the UI": "docs/how-to/drift.md#keep-or-remove-an-object-added-on-github",
	"Add a member, team or runner group":       "docs/how-to/organization.md#add-a-member-team-or-runner-group",
	"Remove a member, team or runner group":    "docs/how-to/organization.md#remove-a-member-team-or-runner-group",
	"After exit 75":                            "docs/how-to/recover.md",
	"An object was recreated in the UI":        "docs/how-to/recover.md#an-object-was-recreated-on-github",
	"PAT rotation":                             "docs/how-to/rotate-credentials.md#github-tokens-of-a-user",
	"Unsupported baseline changed":             "docs/how-to/drift.md#something-unsupported-changed",
	"Round trip after adoption":                "docs/how-to/repositories.md#adopt-all-your-repositories",
	"Repositories excluded from adoption":      "docs/how-to/repositories.md#empty-repositories",
	"Flip a repository's visibility":           "docs/how-to/split-by-visibility.md#change-a-repositorys-visibility",
	"State in git":                             "docs/reference/state.md#state-in-git",
	"Rotate the state key":                     "docs/how-to/rotate-credentials.md#the-state-key",
	"After a suspected key leak":               "docs/how-to/rotate-credentials.md#after-a-leak-of-the-state-key",
	"CI":                                       "docs/how-to/set-up-ci.md",
}

// TestHowTo_CoversTheRunbook: every runbook section of every rendered config
// README has an engine page (that the page and its anchor exist too), so a
// procedure added to the template is not missing from the docs.
func TestHowTo_CoversTheRunbook(t *testing.T) {
	used := map[string]bool{}
	for _, g := range secrefGoldens {
		_, runbook, ok := strings.Cut(templateREADME(t, g), "\n## Runbook\n")
		if !ok {
			t.Fatalf("%s README: no Runbook section", g)
		}
		for _, l := range strings.Split(runbook, "\n") {
			h, ok := strings.CutPrefix(l, "### ")
			if !ok {
				continue
			}
			used[h] = true
			if howtoRunbook[h] == "" {
				t.Errorf("%s README: runbook section %q has no page in howtoRunbook", g, h)
			}
		}
	}
	index := engineRead(t, "docs/README.md")
	for h, target := range howtoRunbook {
		if !used[h] {
			t.Errorf("howtoRunbook: no config README has a section %q", h)
		}
		page, anchor, _ := strings.Cut(target, "#")
		body := engineRead(t, page)
		if anchor != "" && !mdSlugs(body)[anchor] {
			t.Errorf("howtoRunbook[%q]: %s has no anchor #%s", h, page, anchor)
		}
		if !strings.Contains(index, "]("+strings.TrimPrefix(page, "docs/")+")") {
			t.Errorf("docs/README.md does not link %s", page)
		}
	}
}
