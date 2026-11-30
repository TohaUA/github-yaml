package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// The state key variables (design section 7, "Encryption"; section 8). Each
// holds `<id>:<passphrase>`. Neither ever reaches an OpenTofu child: the
// engine turns the key into TF_ENCRYPTION (childEnv). Nor does any git
// child (statestore.Environ, which owns the names).
const EnvStateKey = statestore.EnvStateKey
const EnvStateKeyNext = statestore.EnvStateKeyNext

// minPassphrase is the shortest passphrase accepted, in characters: stricter
// than the 16 OpenTofu's pbkdf2 key provider requires.
const minPassphrase = 32

// keyIDRe: the id names a key provider and a method in TF_ENCRYPTION
// (key_provider.pbkdf2.<id>), so it must be an OpenTofu identifier: a letter
// first, then letters, digits or '-'.
var keyIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// StateKey is one state key. ID names the key provider and the method in
// TF_ENCRYPTION, so it is written into every state file's metadata
// (key_provider.pbkdf2.<id>); Passphrase is secret.
type StateKey struct{ ID, Passphrase string }

// ParseStateKey reads `<id>:<passphrase>`: the id matches
// ^[a-z][a-z0-9-]{0,31}$ (an OpenTofu identifier) and the passphrase is at least 32 characters; only the
// first ':' separates them. Leading or trailing whitespace (a secret pasted
// with its newline) is an error. No error holds any part of s: before the
// first ':' may be passphrase text when the separator was left out.
func ParseStateKey(s string) (StateKey, error) {
	if s == "" {
		return StateKey{}, errors.New("state key: empty; want <id>:<passphrase>")
	}
	if strings.TrimSpace(s) != s {
		return StateKey{}, errors.New("state key: surrounding whitespace")
	}
	id, pass, ok := strings.Cut(s, ":")
	if !ok {
		return StateKey{}, errors.New("state key: no ':'; want <id>:<passphrase>")
	}
	if !keyIDRe.MatchString(id) {
		return StateKey{}, errors.New("state key: the id (before the first ':') must match ^[a-z][a-z0-9-]{0,31}$: a lower-case letter first, since OpenTofu reads it as an identifier")
	}
	if n := utf8.RuneCountInString(pass); n < minPassphrase {
		return StateKey{}, fmt.Errorf("state key: the passphrase has %d characters; it needs at least %d", n, minPassphrase)
	}
	// TF_ENCRYPTION reads the passphrase as a template string: "${" fails
	// every run and "$${" changes the effective key. Not escaped, so an
	// existing key keeps the meaning it has today.
	if strings.Contains(pass, "${") || strings.Contains(pass, "%{") {
		return StateKey{}, errors.New("state key: the passphrase holds \"${\" or \"%{\", which OpenTofu reads as a template sequence in TF_ENCRYPTION; generate a passphrase without them")
	}
	return StateKey{ID: id, Passphrase: pass}, nil
}

// encConfig is TF_ENCRYPTION in OpenTofu's JSON syntax. References are bare
// traversal strings; a "${…}" template is rejected (docs/opentofu-spike.md,
// "TF_ENCRYPTION in JSON").
type encConfig struct {
	KeyProvider map[string]map[string]encPassphrase `json:"key_provider"`
	Method      map[string]map[string]encKeys       `json:"method"`
	Plan        encTarget                           `json:"plan"`
	State       encTarget                           `json:"state"`
}

type encPassphrase struct {
	Passphrase string `json:"passphrase"`
}

type encKeys struct {
	Keys string `json:"keys"`
}

type encTarget struct {
	Method   string       `json:"method"`
	Enforced bool         `json:"enforced"`
	Fallback *encFallback `json:"fallback,omitempty"`
}

type encFallback struct {
	Method string `json:"method"`
}

// EncryptionConfig is the TF_ENCRYPTION value (compact JSON) for primary
// and, when fallback is not nil, a fallback key: a pbkdf2 key provider and an
// aes_gcm method per key, both named after the key's id, with state and plan
// on the primary's method, enforced, and the fallback's method as their
// fallback (OpenTofu's key rollover: reads try the primary, then the
// fallback; writes use the primary). The shape is the one the spike ran
// (docs/opentofu-spike.md, S5).
func EncryptionConfig(primary StateKey, fallback *StateKey) ([]byte, error) {
	keys := []StateKey{primary}
	if fallback != nil {
		if fallback.ID == primary.ID {
			return nil, fmt.Errorf("state key: the fallback key has the primary's id %q", primary.ID)
		}
		keys = append(keys, *fallback)
	}
	c := encConfig{
		KeyProvider: map[string]map[string]encPassphrase{"pbkdf2": {}},
		Method:      map[string]map[string]encKeys{"aes_gcm": {}},
	}
	for _, k := range keys {
		if !keyIDRe.MatchString(k.ID) {
			return nil, errors.New("state key: an id must match ^[a-z][a-z0-9-]{0,31}$")
		}
		c.KeyProvider["pbkdf2"][k.ID] = encPassphrase{Passphrase: k.Passphrase}
		c.Method["aes_gcm"][k.ID] = encKeys{Keys: "key_provider.pbkdf2." + k.ID}
	}
	t := encTarget{Method: "method.aes_gcm." + primary.ID, Enforced: true}
	if fallback != nil {
		t.Fallback = &encFallback{Method: "method.aes_gcm." + fallback.ID}
	}
	c.Plan, c.State = t, t
	return json.Marshal(c)
}

// stateEncryption is the run's TF_ENCRYPTION and its key id, from
// EnvStateKey: required in state mode git, optional in s3 mode (an unset or
// empty variable there means no encryption: nil, ""). It reads only the
// environment, so prepare calls it before any OpenTofu call or clone.
func stateEncryption(cfg config.Config) ([]byte, string, error) {
	v := os.Getenv(EnvStateKey)
	if v == "" {
		if cfg.StateMode() == config.StateGit {
			return nil, "", errors.New("state key: " + EnvStateKey + " is required for state.mode git")
		}
		return nil, "", nil
	}
	k, err := ParseStateKey(v)
	if err != nil {
		return nil, "", err
	}
	enc, err := EncryptionConfig(k, nil)
	if err != nil {
		return nil, "", err
	}
	return enc, k.ID, nil
}

// encryptionEnv reports the variables no OpenTofu child inherits: its
// TF_ENCRYPTION comes from the engine alone, and the key variables never
// reach it.
func encryptionEnv(k string) bool {
	return k == "TF_ENCRYPTION" || k == EnvStateKey || k == EnvStateKeyNext
}

// DecryptError is an OpenTofu call that could not decrypt a state or plan
// file with the configured key: a wrong key id or passphrase. It is never
// retried, and never holds the passphrase.
type DecryptError struct {
	Stack  Stack
	KeyID  string // the configured key's id; "" when the run has none
	Reason string // OpenTofu's cause, e.g. "state: no decryption key available"
}

func (e *DecryptError) Error() string {
	return fmt.Sprintf("%s: state key: cannot decrypt state with key %q (wrong key id or passphrase in %s; tofu: decryption failed for %s)",
		StackName(e.Stack), e.KeyID, EnvStateKey, e.Reason)
}

// decryptFailRe is OpenTofu's decrypt-failure line, the same on init,
// plan, apply and show of a state or a saved plan (OpenTofu 1.13.9,
// observed): `attempted decryption failed for <state|plan>: <cause>`. The
// cause ends at the line end or the next ANSI code.
var decryptFailRe = regexp.MustCompile(`attempted decryption failed for (state|plan): ([^\x1b\r\n]*)`)
