package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var bundleKey = StateKey{ID: "k1", Passphrase: strings.Repeat("p", 32)}

// sealPlans seals tarGz in the bundle format with key, salt and nonce.
func sealPlans(key StateKey, salt, nonce []byte, tarGz []byte) []byte {
	b, err := sealBundle(key, salt, nonce, tarGz)
	if err != nil {
		panic(err)
	}
	return b
}

// plansFixture writes a plan-all .plans/ in a new dir and returns the dir
// and the plan digest (64 hex).
func plansFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	summary := "repos/web: Plan: 0 to add, 1 to change, 0 to destroy. class=safe\n"
	changes := "repos/web github_repository.this update after=" + strings.Repeat("a", 64) + "\n"
	blobs := map[string]string{"repos/web": "abc"}
	digest := PlanDigest([]byte(summary), []byte(changes), blobs)
	tfplan := make([]byte, 64)
	if _, err := rand.Read(tfplan); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		SummaryFile:    []byte(summary + "# digest: sha256:" + digest + "\n"),
		ChangesFile:    []byte(changes),
		StateBlobsFile: []byte(`{"repos/web":"abc"}` + "\n"),
		filepath.Join(".plans", "repos", "web.tfplan"):           tfplan,
		filepath.Join(".plans", "repos", "web.tfplan.nochanges"): nil,
		filepath.Join(".plans", "api", "repos", "web.json"):      []byte(`{"changes":[]}` + "\n"),
		filepath.Join(".plans", "imports", "repos", "web.json"):  []byte(`{"github_repository.this":"web"}` + "\n"),
	}
	for p, b := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, digest
}

// readPlans maps every regular file under dir/.plans (slash path relative
// to dir) to its content; it fails on anything else but directories.
func readPlans(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(filepath.Join(dir, ".plans"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			t.Errorf("%s is not a regular file", p)
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pack(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := PackPlans(dir, bundleKey, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// packed is the fixture's bundle, with .plans removed from its dir.
func packed(t *testing.T) (dir, digest string, b []byte) {
	t.Helper()
	dir, digest = plansFixture(t)
	b = pack(t, dir)
	if err := os.RemoveAll(filepath.Join(dir, ".plans")); err != nil {
		t.Fatal(err)
	}
	return dir, digest, b
}

// assertEmpty fails unless dir holds nothing: no .plans and no
// .plans.unpack-* left behind.
func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		t.Errorf("%s left in %s", e.Name(), dir)
	}
}

func wantErr(t *testing.T, err error, subs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error; want %q", subs)
	}
	for _, s := range subs {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q lacks %q", err, s)
		}
	}
}

func TestPlansBundle_RoundTrip(t *testing.T) {
	dir, digest := plansFixture(t)
	want := readPlans(t, dir)
	b := pack(t, dir)
	if err := os.RemoveAll(filepath.Join(dir, ".plans")); err != nil {
		t.Fatal(err)
	}
	if err := UnpackPlans(dir, bundleKey, bytes.NewReader(b), digest); err != nil {
		t.Fatal(err)
	}
	got := readPlans(t, dir)
	if len(got) != len(want) {
		t.Errorf("got %d files, want %d: %v", len(got), len(want), got)
	}
	for p, w := range want {
		if g, ok := got[p]; !ok || g != w {
			t.Errorf("%s: got %q (present %v), want %q", p, g, ok, w)
		}
	}
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].Name() != ".plans" {
		t.Errorf("dir holds %v, want only .plans", es)
	}
}

func TestPlansBundle_Opaque(t *testing.T) {
	_, _, b := packed(t)
	if !bytes.HasPrefix(b, []byte("GHYAML-PLANS\x00\x01\x02k1")) {
		t.Errorf("header %q", b[:min(len(b), 17)])
	}
	for _, s := range []string{"repos/web", "class=safe", "abc"} {
		if bytes.Contains(b, []byte(s)) {
			t.Errorf("bundle holds %q", s)
		}
	}
}

func TestPlansBundle_WrongPassphrase(t *testing.T) {
	dir, digest, b := packed(t)
	k := StateKey{ID: "k1", Passphrase: strings.Repeat("q", 32)}
	err := UnpackPlans(dir, k, bytes.NewReader(b), digest)
	wantErr(t, err, "plans unpack: ", "cannot decrypt the bundle with state key k1")
	if strings.Contains(err.Error(), k.Passphrase) {
		t.Error("error names the passphrase")
	}
	assertEmpty(t, dir)
}

func TestPlansBundle_KeyIDMismatch(t *testing.T) {
	dir, digest, b := packed(t)
	k := StateKey{ID: "k2", Passphrase: bundleKey.Passphrase}
	wantErr(t, UnpackPlans(dir, k, bytes.NewReader(b), digest), "bundle encrypted with state key k1, GITHUB_YAML_STATE_KEY is k2")
	assertEmpty(t, dir)
}

func TestPlansBundle_Tampered(t *testing.T) {
	dir, digest, b := packed(t)
	b[len(b)-20] ^= 1
	wantErr(t, UnpackPlans(dir, bundleKey, bytes.NewReader(b), digest), "cannot decrypt")
	assertEmpty(t, dir)
}

func TestPlansBundle_Truncated(t *testing.T) {
	dir, digest, b := packed(t)
	wantErr(t, UnpackPlans(dir, bundleKey, bytes.NewReader(b[:len(b)-10]), digest), "cannot decrypt")
	assertEmpty(t, dir)
}

func TestPlansBundle_DigestMismatch(t *testing.T) {
	dir, digest, b := packed(t)
	zero := strings.Repeat("0", 64)
	wantErr(t, UnpackPlans(dir, bundleKey, bytes.NewReader(b), zero), "plan digest", digest, zero)
	assertEmpty(t, dir)
}

func TestPlansBundle_DirMismatch(t *testing.T) {
	a, digest := plansFixture(t)
	b := pack(t, a)
	other := t.TempDir()
	absA, _ := filepath.Abs(a)
	absB, _ := filepath.Abs(other)
	wantErr(t, UnpackPlans(other, bundleKey, bytes.NewReader(b), digest), "plans were made in "+absA+", this config is "+absB)
	assertEmpty(t, other)
}

func TestPlansBundle_ExistingPlans(t *testing.T) {
	dir, digest, b := packed(t)
	if err := os.MkdirAll(filepath.Join(dir, ".plans"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".plans", "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantErr(t, UnpackPlans(dir, bundleKey, bytes.NewReader(b), digest), ".plans already holds files")
	if got := readPlans(t, dir); len(got) != 1 || got[".plans/x"] != "x" {
		t.Errorf(".plans changed: %v", got)
	}
}

// An empty .plans/ (a directory with no files) is no refusal.
func TestPlansBundle_EmptyPlansDir(t *testing.T) {
	dir, digest, b := packed(t)
	if err := os.MkdirAll(filepath.Join(dir, ".plans", "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := UnpackPlans(dir, bundleKey, bytes.NewReader(b), digest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, SummaryFile)); err != nil {
		t.Fatal(err)
	}
}

type tarEntry struct {
	name string
	typ  byte
	body string
	link string
}

func tarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPlansBundle_BadEntry(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cfg")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(dir)
	manifest := func(format int) tarEntry {
		b, _ := json.Marshal(map[string]any{"format": format, "dir": abs})
		return tarEntry{name: "manifest.json", typ: tar.TypeReg, body: string(b)}
	}
	file := func(name string) tarEntry { return tarEntry{name: name, typ: tar.TypeReg, body: "x"} }
	for name, entries := range map[string][]tarEntry{
		"dotdot":           {manifest(1), file("../evil")},
		"absolute":         {manifest(1), file("/abs")},
		"plans dotdot":     {manifest(1), file(".plans/../evil")},
		"symlink":          {manifest(1), {name: ".plans/l", typ: tar.TypeSymlink, link: "/etc/passwd"}},
		"outside .plans":   {manifest(1), file("other/x")},
		"no manifest":      {file(".plans/summary.txt")},
		"manifest format2": {manifest(2), file(".plans/summary.txt")},
	} {
		t.Run(name, func(t *testing.T) {
			salt, nonce := make([]byte, 32), make([]byte, 12)
			rand.Read(salt)
			rand.Read(nonce)
			b := sealPlans(bundleKey, salt, nonce, tarGz(t, entries))
			err := UnpackPlans(dir, bundleKey, bytes.NewReader(b), strings.Repeat("0", 64))
			if err == nil || !(strings.Contains(err.Error(), "bad entry") || strings.Contains(err.Error(), "manifest")) {
				t.Fatalf("error %v; want bad entry or manifest", err)
			}
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err == nil && p != root && p != dir {
					t.Errorf("%s created", p)
				}
				return nil
			})
		})
	}
}

func TestPackPlans_NoDigest(t *testing.T) {
	dir, _ := plansFixture(t)
	if err := os.WriteFile(filepath.Join(dir, SummaryFile), []byte("repos/web: Plan: 0 to add, 1 to change, 0 to destroy. class=safe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	wantErr(t, PackPlans(dir, bundleKey, &buf), "plans pack: ", "no # digest: trailer")
}

// The bundle format, decoded here independently of bundle.go: magic, id
// length and id, a 32-byte salt, a 12-byte nonce, then AES-256-GCM under
// pbkdf2(sha512, passphrase, salt, 600000, 32) with the header as AAD (the
// KDF of OpenTofu's pbkdf2 key provider); the plaintext is a gzip tar whose
// first entry is manifest.json.
func TestPlansBundle_Format(t *testing.T) {
	_, _, b := packed(t)
	const magic = "GHYAML-PLANS\x00\x01"
	hdr := len(magic) + 1 + len("k1") + 32 + 12
	if len(b) < hdr+16 || string(b[:len(magic)]) != magic || b[len(magic)] != 2 || string(b[len(magic)+1:len(magic)+3]) != "k1" {
		t.Fatalf("header %q", b[:min(len(b), hdr)])
	}
	salt := b[len(magic)+3 : len(magic)+3+32]
	nonce := b[len(magic)+3+32 : hdr]
	k, err := pbkdf2.Key(sha512.New, bundleKey.Passphrase, salt, 600000, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := aead.Open(nil, nonce, b[hdr:], b[:hdr])
	if err != nil {
		t.Fatalf("decrypt with pbkdf2-sha512 and a 32-byte salt: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	h, err := tar.NewReader(zr).Next()
	if err != nil || h.Name != "manifest.json" {
		t.Fatalf("first entry %v, %v", h, err)
	}
}
