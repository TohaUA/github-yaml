package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// testStateKey is the dummy state key of the git-mode runner tests.
const testStateKey = "k1:dummy-passphrase-for-runner-tests-01"

func TestParseStateKey_Valid(t *testing.T) {
	pass := strings.Repeat("x", 32)
	k, err := ParseStateKey("key-2026:" + pass)
	if err != nil {
		t.Fatal(err)
	}
	if k.ID != "key-2026" || k.Passphrase != pass {
		t.Fatalf("got %+v", k)
	}
	// Only the first ':' separates: a passphrase may hold ':'.
	k, err = ParseStateKey("k1:" + pass + ":more")
	if err != nil || k.Passphrase != pass+":more" {
		t.Fatalf("got %+v, %v", k, err)
	}
	// 32 is the id's upper bound.
	if _, err := ParseStateKey(strings.Repeat("a", 32) + ":" + pass); err != nil {
		t.Fatal(err)
	}
}

func TestParseStateKey_ShortPassphrase(t *testing.T) {
	_, err := ParseStateKey("k1:" + strings.Repeat("x", 31))
	if err == nil || !strings.Contains(err.Error(), "at least 32") {
		t.Fatalf("err = %v", err)
	}
	// Characters, not bytes: 31 two-byte runes are still too short.
	if _, err := ParseStateKey("k1:" + strings.Repeat("é", 31)); err == nil {
		t.Fatal("31 characters accepted")
	}
}

func TestParseStateKey_BadID(t *testing.T) {
	pass := strings.Repeat("x", 32)
	for _, s := range []string{
		"",                                   // empty
		pass,                                 // no ':'
		":" + pass,                           // empty id
		"K1:" + pass,                         // upper case
		"k_1:" + pass,                        // underscore
		"k.1:" + pass,                        // dot
		strings.Repeat("a", 33) + ":" + pass, // too long
		"2026-11:" + pass,                    // starts with a digit: not an OpenTofu identifier
		"1k:" + pass,                         // starts with a digit
		"-k1:" + pass,                        // starts with '-'
	} {
		if _, err := ParseStateKey(s); err == nil || !strings.HasPrefix(err.Error(), "state key: ") {
			t.Errorf("ParseStateKey(%q) err = %v, want a state key: error", s, err)
		}
	}
}

// A passphrase is a template string in TF_ENCRYPTION's JSON: "${" and "%{"
// start a template sequence, so they are rejected, and the error holds no
// part of the key.
func TestParseStateKey_TemplateSequence(t *testing.T) {
	pass := strings.Repeat("x", 32)
	for _, s := range []string{
		"k1:" + pass + "${var.x}",
		"k1:" + pass + "%{if true}y%{endif}",
		"k1:$${" + pass,
		"k1:%%{" + pass,
	} {
		_, err := ParseStateKey(s)
		if err == nil || !strings.HasPrefix(err.Error(), "state key: ") || !strings.Contains(err.Error(), "template") {
			t.Errorf("ParseStateKey(%q) err = %v, want a template-sequence error", s, err)
			continue
		}
		if strings.Contains(err.Error(), pass) {
			t.Errorf("error holds the passphrase: %v", err)
		}
	}
	// A lone '$' or '%' is fine.
	if _, err := ParseStateKey("k1:" + pass + "$x%y{"); err != nil {
		t.Fatal(err)
	}
}

func TestParseStateKey_Whitespace(t *testing.T) {
	pass := strings.Repeat("x", 32)
	for _, s := range []string{"k1:" + pass + "\n", " k1:" + pass, "k1:" + pass + " ", "\tk1:" + pass, "k1:" + pass + "\r\n"} {
		_, err := ParseStateKey(s)
		if err == nil || err.Error() != "state key: surrounding whitespace" {
			t.Errorf("ParseStateKey(%q) err = %v", s, err)
		}
	}
}

func TestParseStateKey_ErrorHidesPassphrase(t *testing.T) {
	pass := "Secret-Passphrase-Value-0123456789"
	for _, s := range []string{
		"k1:" + pass[:20],          // short
		"BAD:" + pass,              // bad id
		pass + "\n",                // whitespace, no id
		"k1:" + pass + "\n",        // whitespace
		pass,                       // no separator
		"Bad_" + pass + ":" + pass, // id holding passphrase text
	} {
		_, err := ParseStateKey(s)
		if err == nil {
			t.Fatalf("ParseStateKey(%q) accepted", s)
		}
		for _, frag := range []string{pass, pass[:20], "Secret-Passphrase"} {
			if strings.Contains(err.Error(), frag) {
				t.Errorf("error %q holds passphrase text %q", err, frag)
			}
		}
	}
}

func TestEncryptionConfig_Golden(t *testing.T) {
	primary := StateKey{ID: "k2", Passphrase: "dummy-new-passphrase-for-tests-0002"}
	fallback := StateKey{ID: "k1", Passphrase: "dummy-old-passphrase-for-tests-0001"}
	got, err := EncryptionConfig(primary, &fallback)
	if err != nil {
		t.Fatal(err)
	}
	var ind bytes.Buffer
	if err := json.Indent(&ind, got, "", "  "); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	ind.WriteByte('\n')
	want := mustRead(t, filepath.Join("testdata", "encryption", "primary_fallback.json"))
	if ind.String() != string(want) {
		t.Fatalf("EncryptionConfig =\n%s\nwant\n%s", ind.String(), want)
	}
	// TF_ENCRYPTION is one env var: compact, one line.
	if bytes.ContainsAny(got, "\n\r") {
		t.Errorf("TF_ENCRYPTION holds a newline: %q", got)
	}

	// Without a fallback: one provider, one method, no fallback blocks.
	one, err := EncryptionConfig(primary, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"fallback", `"k1"`} {
		if bytes.Contains(one, []byte(bad)) {
			t.Errorf("primary-only config holds %s: %s", bad, one)
		}
	}
	if !bytes.Contains(one, []byte(`"enforced":true`)) {
		t.Errorf("primary-only config not enforced: %s", one)
	}

	// The ids become HCL names and references: invalid ones are refused, and
	// a fallback with the primary's id would be a duplicate provider.
	if _, err := EncryptionConfig(StateKey{ID: "a.b", Passphrase: primary.Passphrase}, nil); err == nil {
		t.Error("invalid primary id accepted")
	}
	dup := StateKey{ID: "k2", Passphrase: fallback.Passphrase}
	if _, err := EncryptionConfig(primary, &dup); err == nil {
		t.Error("fallback with the primary's id accepted")
	}
}

// encOf returns the TF_ENCRYPTION the engine would build for key s.
func encOf(t *testing.T, s string) string {
	t.Helper()
	k, err := ParseStateKey(s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := EncryptionConfig(k, nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// childEnv replaces any inherited TF_ENCRYPTION with the engine's own (git
// mode always, s3 mode only with a key) and never passes the key variables
// to OpenTofu.
func TestChildEnv_SetsEncryptionDropsKeyVars(t *testing.T) {
	t.Run("s3 with key", func(t *testing.T) {
		e := setup(t)
		t.Setenv("TF_ENCRYPTION", `{"inherited":true}`)
		t.Setenv(EnvStateKey, testStateKey)
		t.Setenv(EnvStateKeyNext, "k9:dummy-next-passphrase-for-tests-09")
		cfg := userTree(t, "a")
		if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		checkEncEnv(t, e, encOf(t, testStateKey))
	})
	t.Run("s3 without key", func(t *testing.T) {
		e := setup(t)
		t.Setenv("TF_ENCRYPTION", `{"inherited":true}`)
		t.Setenv(EnvStateKey, "")
		t.Setenv(EnvStateKeyNext, "k9:dummy-next-passphrase-for-tests-09")
		cfg := userTree(t, "a")
		if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		checkEncEnv(t, e, "")
	})
	t.Run("git", func(t *testing.T) {
		e := setup(t)
		cfg := userTree(t, "a")
		gitMode(t, e, &cfg)
		t.Setenv("TF_ENCRYPTION", `{"inherited":true}`)
		t.Setenv(EnvStateKeyNext, "k9:dummy-next-passphrase-for-tests-09")
		if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		if err := Apply(cfg, RepoStack("a"), DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		checkEncEnv(t, e, encOf(t, testStateKey))
	})
}

// checkEncEnv asserts every recorded tofu call (version included) saw
// TF_ENCRYPTION=want (unset when want is "") and no key variable.
func checkEncEnv(t *testing.T, e *env, want string) {
	t.Helper()
	calls := readCalls(t, e.tfLog)
	if len(calls) < 3 {
		t.Fatalf("only %d tofu calls", len(calls))
	}
	for _, c := range calls {
		got, set := c.env["TF_ENCRYPTION"]
		if c.sub() == "version" {
			if set {
				t.Errorf("version: TF_ENCRYPTION set")
			}
		} else if want == "" && set {
			t.Errorf("%s: TF_ENCRYPTION=%q, want unset", c.sub(), got)
		} else if want != "" && got != want {
			t.Errorf("%s: TF_ENCRYPTION=%q, want %q", c.sub(), got, want)
		}
		for _, k := range []string{EnvStateKey, EnvStateKeyNext} {
			if v, ok := c.env[k]; ok {
				t.Errorf("%s: %s=%q reached tofu", c.sub(), k, v)
			}
		}
	}
}

// Git mode without a key fails before any OpenTofu call and before the
// state repository is cloned; a malformed key fails the same way.
func TestPrepare_GitModeNeedsKey(t *testing.T) {
	for _, tc := range []struct{ key, want string }{
		{"", "state key: GITHUB_YAML_STATE_KEY is required for state.mode git"},
		{testStateKey + "\n", "state key: surrounding whitespace"},
	} {
		e := setup(t)
		cfg := userTree(t, "a")
		gitMode(t, e, &cfg)
		t.Setenv(EnvStateKey, tc.key)
		_, err := prepare(cfg, DefaultOptions(), nil, nil)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("key %q: err = %v, want %q", tc.key, err, tc.want)
		}
		if calls := readCalls(t, e.tfLog); len(calls) != 0 {
			t.Errorf("key %q: %d tofu calls before the key check", tc.key, len(calls))
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, statestore.Dir)); !os.IsNotExist(err) {
			t.Errorf("key %q: state cloned before the key check: %v", tc.key, err)
		}
	}
}

// OpenTofu 1.13.9's output for a state written with key k1 read with a
// TF_ENCRYPTION holding only k2 (observed with the pinned binary, local
// backend; see the commit message). init reports it as a refresh error;
// plan wraps the same cause in a state-lock error, which must not read as a
// held lock.
const (
	tofuInitDecryptFail = `
Error: Error refreshing state

decryption failed for all provided methods
attempted decryption failed for state: no decryption key available
`
	tofuPlanDecryptFail = "\x1b[31m╷\x1b[0m\x1b[0m\n" +
		"\x1b[31m│\x1b[0m \x1b[0m\x1b[1m\x1b[31mError: \x1b[0m\x1b[0m\x1b[1mError acquiring the state lock\x1b[0m\n" +
		"\x1b[31m│\x1b[0m \x1b[0m\n" +
		"\x1b[31m│\x1b[0m \x1b[0m\x1b[0mError message: failed to write backup file: decryption failed for all\n" +
		"\x1b[31m│\x1b[0m \x1b[0mprovided methods\n" +
		"\x1b[31m│\x1b[0m \x1b[0mattempted decryption failed for state: decryption failed: cipher: message\n" +
		"\x1b[31m│\x1b[0m \x1b[0mauthentication failed\n" +
		"\x1b[31m│\x1b[0m \x1b[0m\n" +
		"\x1b[31m│\x1b[0m \x1b[0mOpenTofu acquires a state lock to protect the state from being written\n" +
		"\x1b[31m│\x1b[0m \x1b[0mby multiple users at the same time. Please resolve the issue above and try\n" +
		"\x1b[31m│\x1b[0m \x1b[0magain. For most commands, you can disable locking with the \"-lock=false\"\n" +
		"\x1b[31m│\x1b[0m \x1b[0mflag, but this is not recommended.\n" +
		"\x1b[31m╵\x1b[0m\x1b[0m\n"
)

func TestPlan_WrongKeyIDIsClearError(t *testing.T) {
	const key = "wrong-id:dummy-passphrase-for-wrong-key-77"
	for _, tc := range []struct{ cmd, out string }{
		{"init", tofuInitDecryptFail},
		{"plan", tofuPlanDecryptFail},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			e := setup(t)
			cfg := userTree(t, "a")
			gitMode(t, e, &cfg)
			t.Setenv(EnvStateKey, key)
			script(t, e, tc.cmd, 1, "", tc.out, 1)
			_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
			if err == nil {
				t.Fatal("Plan succeeded")
			}
			msg := err.Error()
			if !strings.Contains(msg, `cannot decrypt state with key "wrong-id"`) {
				t.Fatalf("err = %v", err)
			}
			var le *LockedError
			if errors.As(err, &le) || strings.Contains(msg, "state locked by another run") {
				t.Errorf("decrypt failure read as a held lock: %v", err)
			}
			if strings.Contains(msg, "dummy-passphrase-for-wrong-key-77") {
				t.Errorf("error holds the passphrase: %v", err)
			}
			if n := countSub(t, e, tc.cmd); n != 1 {
				t.Errorf("%s calls %d, want 1 (never retried)", tc.cmd, n)
			}
		})
	}
}

// The id names a key provider and a method in TF_ENCRYPTION
// (key_provider.pbkdf2.<id>), so every id ParseStateKey accepts must be one
// the real OpenTofu takes as an identifier there: `tofu init` with the
// engine's TF_ENCRYPTION succeeds for each.
func TestEncryption_RealTofu_AcceptedIDsInit(t *testing.T) {
	if testing.Short() {
		t.Skip("real tofu: skipped under -short")
	}
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	pass := strings.Repeat("p", 32)
	for _, id := range []string{"k1", "key-2026", "a", "k2026-11", "z-", strings.Repeat("a", 32)} {
		k, err := ParseStateKey(id + ":" + pass)
		if err != nil {
			t.Fatalf("ParseStateKey(%q): %v", id, err)
		}
		enc, err := EncryptionConfig(k, nil)
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte("terraform {\n  backend \"local\" {}\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(tofu, "-chdir="+root, "init", "-input=false", "-backend=true")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "TF_DATA_DIR=" + filepath.Join(root, ".data"), "TF_ENCRYPTION=" + string(enc)}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("id %q: tofu init failed: %v\n%s", id, err, out)
		}
	}
	// Control: the same config with an id starting with a digit fails in
	// OpenTofu, so the loop above can fail.
	k, _ := ParseStateKey("k1:" + pass)
	enc, _ := EncryptionConfig(k, nil)
	bad := strings.ReplaceAll(string(enc), ".k1", ".2026-11")
	bad = strings.ReplaceAll(bad, `"k1"`, `"2026-11"`)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte("terraform {\n  backend \"local\" {}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tofu, "-chdir="+root, "init", "-input=false", "-backend=true")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "TF_DATA_DIR=" + filepath.Join(root, ".data"), "TF_ENCRYPTION=" + bad}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "static variable reference") {
		t.Errorf("control: id 2026-11 did not fail tofu init as expected: %v\n%s", err, out)
	}
}

// The real OpenTofu writes a git-mode stack's state encrypted under the
// engine's TF_ENCRYPTION, and what reaches the state remote has no
// plaintext resources. A terraform_data root (no provider download) stands
// in for the embedded roots, through the engine's own init args, child env
// and state store.
func TestEncryption_RealTofu_StateFileIsEncrypted(t *testing.T) {
	if testing.Short() {
		t.Skip("real tofu: skipped under -short")
	}
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	t.Setenv("PATH", filepath.Dir(tofu)+":/usr/bin:/bin")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GITHUB_TOKEN", "")
	tmp := t.TempDir()
	base := filepath.Join(tmp, "remote")
	old := statestore.GitHubURL
	statestore.GitHubURL = "file://" + base
	t.Cleanup(func() { statestore.GitHubURL = old })
	bare := filepath.Join(base, "acme-org", "cfg.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitQ(t, bare, "init", "--quiet", "--bare", "--initial-branch=main")

	raw := make([]byte, 33)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	key := StateKey{ID: "k1", Passphrase: base64.StdEncoding.EncodeToString(raw)}
	enc, err := EncryptionConfig(key, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := statestore.Open(ctx, statestore.Location{Repo: "acme-org/cfg", Branch: "tfstate", Path: "."}, cfgDir, statestore.ExecGit)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	tf := "terraform {\n  backend \"local\" {}\n}\n\nresource \"terraform_data\" \"x\" {\n  input = \"hello\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{
		cfg:        config.Config{Owner: "example-user", Kind: "user", State: config.State{Mode: config.StateGit}},
		dir:        cfgDir,
		plugins:    filepath.Join(tmp, "plugins"),
		store:      st,
		encryption: enc,
		keyID:      key.ID,
	}
	const k = "repos/x.tfstate"
	dd := filepath.Join(tmp, "data")
	var log bytes.Buffer
	if err := e.tf(root, dd, &log, &log, e.initArgs(k)...); err != nil {
		t.Fatalf("init: %v\n%s", err, log.String())
	}
	if err := e.tf(root, dd, &log, &log, "apply", "-auto-approve", "-input=false"); err != nil {
		t.Fatalf("apply: %v\n%s", err, log.String())
	}
	if err := st.CommitAndPush(ctx, "state: repos/x (test)", []string{k}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", bare, "show", "tfstate:"+k).CombinedOutput()
	if err != nil {
		t.Fatalf("git show: %v\n%s", err, out)
	}
	if bytes.Contains(out, []byte(`"resources"`)) || bytes.Contains(out, []byte("hello")) {
		t.Fatalf("pushed state holds plaintext:\n%s", out)
	}
	for _, want := range []string{`"encrypted_data"`, `"key_provider.pbkdf2.k1"`} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("pushed state lacks %s:\n%s", want, out)
		}
	}
	// Positive control: with the same key, the state reads back as plaintext
	// holding the resource, so the check above can fail.
	pulled, err := e.tfOut(root, dd, &log, "state", "pull")
	if err != nil {
		t.Fatalf("state pull: %v\n%s", err, log.String())
	}
	if !bytes.Contains(pulled, []byte(`"resources"`)) || !bytes.Contains(pulled, []byte("terraform_data")) {
		t.Fatalf("state pull = %s", pulled)
	}
	if strings.Contains(log.String(), key.Passphrase) {
		t.Error("tofu output holds the passphrase")
	}
}

// The engine's TF_ENCRYPTION has no `unencrypted` fallback method, so the
// real OpenTofu refuses a state already written in plaintext. This pins the
// documented S3 rule (docs/reference/state.md, docs/upgrading.md): set the state
// key only before the first apply; there is no plaintext-to-encrypted
// migration. A local backend stands in for S3: encryption does not depend on
// the backend type.
func TestEncryption_RealTofu_PlaintextStateIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("real tofu: skipped under -short")
	}
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	tf := "terraform {\n  backend \"local\" {}\n}\n\nresource \"terraform_data\" \"x\" {\n  input = \"hello\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(enc []byte, args ...string) (string, error) {
		cmd := exec.Command(tofu, append([]string{"-chdir=" + root}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + tmp, "TF_DATA_DIR=" + filepath.Join(tmp, "data"), "TF_IN_AUTOMATION=1"}
		if enc != nil {
			cmd.Env = append(cmd.Env, "TF_ENCRYPTION="+string(enc))
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(nil, "init", "-input=false"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if out, err := run(nil, "apply", "-auto-approve", "-input=false"); err != nil {
		t.Fatalf("plaintext apply: %v\n%s", err, out)
	}
	// Positive control: without encryption the plaintext state plans fine,
	// so the failure below comes from the encryption settings alone.
	if out, err := run(nil, "plan", "-input=false", "-detailed-exitcode"); err != nil {
		t.Fatalf("plaintext plan: %v\n%s", err, out)
	}
	raw := make([]byte, 33)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	enc, err := EncryptionConfig(StateKey{ID: "k1", Passphrase: base64.StdEncoding.EncodeToString(raw)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := run(enc, "plan", "-input=false")
	if err == nil {
		t.Fatalf("plan with the state key read plaintext state; the docs say it cannot:\n%s", out)
	}
	if !strings.Contains(out, "unencrypted payload") {
		t.Fatalf("plan failed for another reason:\n%s", out)
	}
}
