package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// RekeyResult counts the state files Rekey rewrote with the next key and
// read back with it alone (Rekeyed), and those it could not (Failed).
type RekeyResult struct{ Rekeyed, Failed int }

// Rekey rewrites every *.tfstate under the state path in the git state
// clone, stacks and forgotten/ copies alike, with the key in
// GITHUB_YAML_STATE_KEY_NEXT (design section 8). It never touches GitHub.
//
// Per file, with the next key primary and the current key
// (GITHUB_YAML_STATE_KEY) as fallback, it runs `tofu state pull`, raises the
// serial by one in memory and pipes the state back through `tofu state push
// -` (spike S5, mechanism (c): no plaintext file, no -force, no refresh, and
// the serial check still refuses a concurrent write). It then re-opens the
// file with the next key alone (`tofu state list`). A file that fails any
// step is counted in Failed and the others go on.
//
// All files are committed in one commit `state: rekey (…)` and pushed, in a
// defer that runs on success and on failure. Nothing it prints or returns
// names a stack or a state file (public config repos): OpenTofu's output is
// discarded, and a failed commit is reported without git's text. After the
// push it lists the state files again: one another run added during the
// rekey was never rekeyed, and is an error (counted, not named).
//
// It refuses, before any OpenTofu call or clone, outside state mode git,
// without a valid next key, or when the next key has the current key's id.
// It refuses, before any OpenTofu call, a clone that holds commits the
// remote does not have (run `state push` first).
func Rekey(cfg config.Config) (res RekeyResult, err error) {
	if cfg.StateMode() != config.StateGit {
		return res, errors.New("rekey: only for state.mode git")
	}
	next, err := rekeyKey(EnvStateKeyNext)
	if err != nil {
		return res, err
	}
	cur, err := rekeyKey(EnvStateKey)
	if err != nil {
		return res, err
	}
	if next.ID == cur.ID {
		return res, fmt.Errorf("rekey: %s has the same id as %s (%q); a rotation needs a new id", EnvStateKeyNext, EnvStateKey, cur.ID)
	}
	rotate, err := EncryptionConfig(next, &cur)
	if err != nil {
		return res, fmt.Errorf("rekey: %w", err)
	}
	alone, err := EncryptionConfig(next, nil)
	if err != nil {
		return res, fmt.Errorf("rekey: %w", err)
	}
	e, err := prepare(cfg, DefaultOptions(), nil, nil)
	if err != nil {
		return res, err
	}
	// A commit an earlier failed push left would ride along with the rekey
	// commit, and removing the clone after a conflict would lose it: push it
	// first, so the clone holds nothing but the rekey commit.
	if unpushed, err := e.store.Unpushed(e.opt.ctx()); err != nil {
		return res, fmt.Errorf("rekey: %w", err)
	} else if unpushed {
		return res, fmt.Errorf("rekey: %s/ holds state commits the remote does not have; run github-yaml state push first, then rekey", statestore.Dir)
	}
	keys, err := e.store.StateKeys()
	if err != nil {
		return res, fmt.Errorf("rekey: %w", err)
	}
	defer func() {
		if cerr := e.store.CommitAndPush(e.opt.ctx(), stateCommitMsg(e.dir, []string{"rekey"}), statePaths(e.cfg, keys)); cerr != nil {
			err = errors.Join(err, rekeyCommitErr(cerr))
			return
		}
		// The push may have rebased onto state files another run added
		// meanwhile: never rekeyed, they still open only with the current
		// key. Counted, never named (public config repos).
		after, lerr := e.store.StateKeys()
		if lerr != nil {
			err = errors.Join(err, fmt.Errorf("rekey: %w", lerr))
			return
		}
		if n := len(after) - countIn(after, keys); n > 0 {
			err = errors.Join(err, fmt.Errorf("rekey: %d state file(s) were pushed by another run during the rekey and were not rekeyed; do not swap the keys yet, run rekey again (it reads with %s first, then %s)", n, EnvStateKeyNext, EnvStateKey))
		}
	}()
	root, err := stateRoot(cfg.StateMode())
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(root)
	for i, k := range keys {
		if e.rekeyFile(root, filepath.Join(root, "data-"+strconv.Itoa(i)), k, rotate, alone) == nil {
			res.Rekeyed++
		} else {
			res.Failed++
		}
	}
	return res, nil
}

// countIn counts the elements of after that are in keys.
func countIn(after, keys []string) int {
	n := 0
	for _, k := range after {
		if slices.Contains(keys, k) {
			n++
		}
	}
	return n
}

// rekeyKey parses the state key in the variable name; an unset variable is
// an error. Errors name the variable, never its value.
func rekeyKey(name string) (StateKey, error) {
	v := os.Getenv(name)
	if v == "" {
		return StateKey{}, fmt.Errorf("rekey: %s is required", name)
	}
	k, err := ParseStateKey(v)
	if err != nil {
		return StateKey{}, fmt.Errorf("rekey: %s: %w", name, err)
	}
	return k, nil
}

// rekeyCommitErr is a failed rekey commit or push without git's text, which
// can name state files: the sentinel and what to do next.
func rekeyCommitErr(err error) error {
	switch {
	case errors.Is(err, statestore.ErrStateMoved):
		// A local rerun would rebase the same commit into the same conflict.
		// Rekey refuses a clone with unpushed commits before it starts, so
		// the clone holds only the rekey commit and removing it loses
		// nothing.
		return fmt.Errorf("rekey: %w: a state file changed on the remote during the rekey; nothing was pushed; remove %s/ (it holds only the unpushed rekey commit, and the remote state still opens with %s) and run rekey again", statestore.ErrStateMoved, statestore.Dir, EnvStateKey)
	case errors.Is(err, statestore.ErrNotPushed):
		return fmt.Errorf("rekey: %w (the commit stays in %s/; run github-yaml state push)", statestore.ErrNotPushed, statestore.Dir)
	}
	return errors.New("rekey: the rekey commit failed")
}

// rekeyFile rewrites the state file key with TF_ENCRYPTION rotate (next
// primary, current fallback) through dd, a data dir in root, then lists it
// with alone (the next key only). OpenTofu's output is discarded: it can
// name the file.
func (e *engine) rekeyFile(root, dd, key string, rotate, alone []byte) error {
	defer func(enc []byte) { e.encryption = enc }(e.encryption)
	var log bytes.Buffer
	e.encryption = rotate
	if err := e.tf(root, dd, &log, &log, e.initArgs(key)...); err != nil {
		return err
	}
	out, err := e.tfOut(root, dd, &log, "state", "pull")
	if err != nil {
		return err
	}
	st, err := parseState(out)
	if err != nil {
		return err
	}
	if st == nil {
		return errors.New("rekey: no state in the file")
	}
	bumped, err := bumpSerial(out, st.Serial)
	if err != nil {
		return err
	}
	if _, err := e.tfCallIn("", root, dd, bytes.NewReader(bumped), &log, &log,
		"state", "push", "-lock-timeout="+DefaultOptions().LockTimeout.String(), "-"); err != nil {
		return err
	}
	e.encryption = alone
	return e.tf(root, dd, &log, &log, "state", "list")
}

// bumpSerial is the state JSON out with its serial set to serial+1; every
// other field is kept as it was.
func bumpSerial(out []byte, serial int) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, errors.New("rekey: `tofu state pull` did not return a state")
	}
	m["serial"] = json.RawMessage(strconv.Itoa(serial + 1))
	return json.Marshal(m)
}
