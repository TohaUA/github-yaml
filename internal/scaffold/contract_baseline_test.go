package scaffold

import (
	"sort"
	"testing"
)

// v030Contract is the workflow_call contract each engine workflow shipped
// with in v0.3.0: its input names and secret names (the table of plan Tasks
// 10a-10c). A caller pinned to v0.3.0 passes exactly these.
//
// FROZEN: never edit an entry after v0.3.0 is released. A later engine
// workflow may only add inputs and secrets, each optional or with a default
// (design §8.5, §11.1); this test checks that against the frozen list.
var v030Contract = map[string]struct{ inputs, secrets []string }{
	planApplyFile: {
		inputs:  []string{"approve_digest", "runner", "scope"},
		secrets: []string{"GHYAML_READ_TOKEN", "GHYAML_STATE_KEY", "GHYAML_STATE_REPO", "GHYAML_WRITE_TOKEN"},
	},
	rotateFile: {
		inputs:  []string{"purge_history", "runner", "scope"},
		secrets: []string{"GHYAML_READ_TOKEN", "GHYAML_STATE_KEY", "GHYAML_STATE_KEY_NEXT", "GHYAML_STATE_REPO", "GHYAML_WRITE_TOKEN"},
	},
	adoptFile: {
		inputs:  []string{"repos", "runner", "scope"},
		secrets: []string{"GHYAML_READ_TOKEN", "GHYAML_STATE_KEY"},
	},
}

// A caller rendered for v0.3.0 keeps working when only its pin moves to a
// later v0.3.x commit (design §8.5: within a minor release inputs and
// secrets are only added, optionally): every input or secret an engine workflow declares beyond
// the v0.3.0 baseline is optional (not required: true). A removed
// baseline name breaks those callers too (an undeclared input or secret is
// an error), so it is refused as well. TestCallers_ContractSubset cannot
// catch either: init and upgrade rewrite the caller in the same change.
func TestCallees_AdditionsAfterV030AreOptional(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range engineWorkflows(t) {
		base, ok := v030Contract[f.name]
		if !ok {
			// A workflow added after v0.3.0 has no pinned callers yet.
			continue
		}
		seen[f.name] = true
		wc, _ := f.w.On["workflow_call"].(map[string]any)
		for _, kind := range []string{"inputs", "secrets"} {
			declared, _ := wc[kind].(map[string]any)
			baseline := base.inputs
			if kind == "secrets" {
				baseline = base.secrets
			}
			inBase := map[string]bool{}
			for _, n := range baseline {
				inBase[n] = true
				if _, ok := declared[n]; !ok {
					t.Errorf("%s: v0.3.0 %s %s is gone; callers pinned to v0.3.0 still pass it", f.name, kind, n)
				}
			}
			var names []string
			for n := range declared {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				if inBase[n] {
					continue
				}
				// required: true fails a caller that does not pass the name,
				// default or not, so an addition must not be required.
				spec, _ := declared[n].(map[string]any)
				if spec["required"] == true {
					t.Errorf("%s: %s %s was added after v0.3.0 as required; callers pinned to v0.3.0 do not pass it", f.name, kind, n)
				}
			}
		}
	}
	for name := range v030Contract {
		if !seen[name] {
			t.Errorf("engine workflow %s of the v0.3.0 baseline is gone", name)
		}
	}
}
