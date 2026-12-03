package runner

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// orphanMsg is the refusal for repo's orphaned state, as plan-all and plan
// print it.
func orphanMsg(repo string) string {
	return "repos/" + repo + ": state exists but repos/" + repo + ".yaml is gone; restore the file, then: to retire the repository set archived: true and keep the file; if it was renamed run task rename -- --from " + repo + " --to NEW; if it left this owner run task forget -- --repo " + repo + " --reason transferred|other|moved"
}

// Deleting repos/<name>.yaml must not orphan the repository silently: in
// state mode git, a repos/<name>.tfstate that still holds a managed resource
// without its repo file fails plan-all before any stack is planned, one
// line per such state, and leaves no summary for apply-all.
func TestPlanAll_GitMode_RefusesOrphanedState(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{
		"repos/a.tfstate":    stateWithRepo,
		"repos/gone.tfstate": stateWithRepo,
		"repos/lost.tfstate": stateWithRepo,
	})
	_, err := PlanAll(cfg, 2, DefaultOptions())
	if err == nil {
		t.Fatal("plan-all accepted orphaned state")
	}
	if got, want := err.Error(), orphanMsg("gone")+"\n"+orphanMsg("lost"); got != want {
		t.Fatalf("err =\n%s\nwant\n%s", got, want)
	}
	if n := countSub(t, e, "plan"); n != 0 {
		t.Errorf("plan calls %d, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, SummaryFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("summary written: %v", err)
	}
	// --only does not hide it: the orphan is a property of the whole tree.
	opt := DefaultOptions()
	opt.Only = []string{"repos/a"}
	if _, err := PlanAll(cfg, 1, opt); err == nil || !strings.Contains(err.Error(), orphanMsg("gone")) {
		t.Fatalf("--only: err = %v", err)
	}
}

// What forget and rename leave behind is no orphan: the emptied state of a
// forgotten or renamed repository, a state holding only data sources, the
// forgotten/ copies and the org state. A state whose name matches a repo
// file only up to case is that repository's (GitHub names are
// case-insensitive).
func TestPlanAll_GitMode_EmptiedStateIsNoOrphan(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{
		"repos/forgot.tfstate":                stateEmptied,
		"repos/dataonly.tfstate":              stateDataOnly,
		"forgotten/forgot-2026-11-28.tfstate": stateWithRepo,
		"org.tfstate":                         stateWithRepo,
		"repos/A.tfstate":                     stateWithRepo,
	})
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
}

// forget and rename, run for real, leave a tree plan-all accepts.
func TestPlanAll_GitMode_AfterForgetAndRename(t *testing.T) {
	e := setup(t)
	fixNow(t, "2026-11-28T10:00:00Z")
	cfg := userTree(t, "demo", "old", "keep")
	r := gitMode(t, e, &cfg)
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	r.push(t, map[string]string{"repos/demo.tfstate": stateWithRepo, "repos/old.tfstate": stateWithRepo})
	if err := Forget(cfg, "demo", "transferred", "", false); err != nil {
		t.Fatal(err)
	}
	if err := Rename(cfg, "old", "new"); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	// Deleting a managed repository's file afterwards still trips it.
	if err := os.Remove(filepath.Join(cfg.Dir, "repos", "new.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err == nil || err.Error() != orphanMsg("new") {
		t.Fatalf("err = %v", err)
	}
}

// plan for the repository whose file is gone names the orphaned state; with
// no state, or an emptied one, it fails as before on the missing file.
func TestPlan_GitMode_OrphanedState(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/gone.tfstate": stateWithRepo, "repos/forgot.tfstate": stateEmptied})
	if _, err := Plan(cfg, RepoStack("gone"), DefaultOptions()); err == nil || err.Error() != orphanMsg("gone") {
		t.Fatalf("gone: err = %v", err)
	}
	for _, n := range []string{"forgot", "never"} {
		_, err := Plan(cfg, RepoStack(n), DefaultOptions())
		if err == nil || !strings.Contains(err.Error(), "repos/"+n+".yaml") || strings.Contains(err.Error(), "state exists") {
			t.Fatalf("%s: err = %v", n, err)
		}
	}
	if n := countSub(t, e, "plan"); n != 0 {
		t.Errorf("plan calls %d, want 0", n)
	}
}

// An orphaned state that cannot be read fails closed: plan-all cannot tell
// it was emptied.
func TestPlanAll_GitMode_UnreadableOrphanFails(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/bad.tfstate": "not a state\n"})
	_, err := PlanAll(cfg, 1, DefaultOptions())
	if err == nil || !strings.HasPrefix(err.Error(), "repos/bad: state exists but repos/bad.yaml is gone, and the state could not be read: ") {
		t.Fatalf("err = %v", err)
	}
	if n := countSub(t, e, "plan"); n != 0 {
		t.Errorf("plan calls %d, want 0", n)
	}
}
