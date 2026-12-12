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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// A plans bundle is the plan job's whole .plans/, sealed with the state key
// for the apply job: the .tfplan files are already encrypted by OpenTofu,
// but changes.txt, summary.txt and the api/ and imports/ JSON are not, and
// a workflow artifact may be public. The format:
//
//	magic     "GHYAML-PLANS\x00\x01"   14 bytes
//	idLen     uint8
//	keyID     idLen bytes (StateKey.ID)
//	salt      32 random bytes
//	nonce     12 random bytes
//	body      AES-256-GCM(key, nonce, plaintext, aad = every byte above)
//	key       = pbkdf2(sha512, passphrase, salt, 600000, 32), the KDF of
//	            OpenTofu's pbkdf2 key provider
//	plaintext = gzip(tar): "manifest.json" ({"format":1,"dir":<abs dir>})
//	            first, then every regular file under <dir>/.plans as
//	            ".plans/<slash path>", mode 0644, sorted by name.
const (
	bundleMagic    = "GHYAML-PLANS\x00\x01"
	bundleSaltLen  = 32
	bundleNonceLen = 12
	bundleIter     = 600000
	bundleFormat   = 1
	bundleManifest = "manifest.json"
	// maxPlansSize caps the unpacked .plans/: the sum of the entry sizes.
	maxPlansSize = 1 << 30
)

type bundleManifestJSON struct {
	Format int    `json:"format"`
	Dir    string `json:"dir"`
}

// PackPlans writes dir/.plans to w as a plans bundle sealed with key. It
// refuses a summary.txt without the `# digest:` trailer plan-all writes,
// and anything under .plans that is neither a directory nor a regular
// file.
func PackPlans(dir string, key StateKey, w io.Writer) error {
	sum, err := os.ReadFile(filepath.Join(dir, SummaryFile))
	if err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	if !hasDigestTrailer(sum) {
		return fmt.Errorf("plans pack: %s has no # digest: trailer; run plan-all (a single-stack plan drops it)", filepath.ToSlash(SummaryFile))
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	plans := filepath.Join(dir, ".plans")
	var names []string
	err = filepath.WalkDir(plans, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", filepath.ToSlash(rel))
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	m, err := json.Marshal(bundleManifestJSON{Format: bundleFormat, Dir: abs})
	if err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	add := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(b))}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	if err := add(bundleManifest, m); err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(n)))
		if err != nil {
			return fmt.Errorf("plans pack: %w", err)
		}
		if err := add(n, b); err != nil {
			return fmt.Errorf("plans pack: %s: %w", n, err)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}

	salt, nonce := make([]byte, bundleSaltLen), make([]byte, bundleNonceLen)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	sealed, err := sealBundle(key, salt, nonce, buf.Bytes())
	if err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	if _, err := w.Write(sealed); err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	return nil
}

// hasDigestTrailer reports whether summary has a `# digest: sha256:` line.
func hasDigestTrailer(summary []byte) bool {
	for _, l := range strings.Split(string(summary), "\n") {
		if strings.HasPrefix(l, digestTrailerPrefix+"sha256:") {
			return true
		}
	}
	return false
}

// bundleHeader is the bundle's clear header, the AES-GCM additional data.
func bundleHeader(keyID string, salt, nonce []byte) []byte {
	h := []byte(bundleMagic)
	h = append(h, byte(len(keyID)))
	h = append(h, keyID...)
	h = append(h, salt...)
	return append(h, nonce...)
}

// bundleAEAD is AES-256-GCM under the key pbkdf2 derives from key's
// passphrase and salt.
func bundleAEAD(key StateKey, salt []byte) (cipher.AEAD, error) {
	k, err := pbkdf2.Key(sha512.New, key.Passphrase, salt, bundleIter, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// sealBundle is the bundle of plaintext tarGz.
func sealBundle(key StateKey, salt, nonce, tarGz []byte) ([]byte, error) {
	if len(key.ID) == 0 || len(key.ID) > 255 || len(salt) != bundleSaltLen || len(nonce) != bundleNonceLen {
		return nil, errors.New("bad key id, salt or nonce")
	}
	aead, err := bundleAEAD(key, salt)
	if err != nil {
		return nil, err
	}
	h := bundleHeader(key.ID, salt, nonce)
	// Seal into a copy of h: dst and additionalData may not overlap.
	return aead.Seal(bytes.Clone(h), nonce, tarGz, h), nil
}

// UnpackPlans reads a plans bundle from r and writes it as dir/.plans. It
// decrypts and checks everything before it writes anything: every entry is
// a regular file under .plans/ (local, clean, at most 1 GiB in all), the
// manifest's dir is filepath.Abs(dir), and the PlanDigest of the unpacked
// summary.txt, changes.txt and state-blobs.json is wantDigest. The files go
// to a dir/.plans.unpack-* directory, renamed to dir/.plans at the end. It
// refuses a dir/.plans that already holds a file. On any error nothing is
// left behind.
func UnpackPlans(dir string, key StateKey, r io.Reader, wantDigest string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("plans unpack: %w", err)
		}
	}()
	plans := filepath.Join(dir, ".plans")
	if err := checkNoPlans(plans); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	plain, err := openBundle(key, data)
	if err != nil {
		return err
	}
	files, man, err := readBundleTar(plain)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if man.Dir != abs {
		return fmt.Errorf("plans were made in %s, this config is %s", man.Dir, abs)
	}
	summary, ok := files[filepath.ToSlash(SummaryFile)]
	if !ok {
		return fmt.Errorf("the bundle has no %s", filepath.ToSlash(SummaryFile))
	}
	var blobs map[string]string
	if b, ok := files[filepath.ToSlash(StateBlobsFile)]; ok {
		blobs = map[string]string{}
		if err := json.Unmarshal(b, &blobs); err != nil {
			return fmt.Errorf("%s: %w", filepath.ToSlash(StateBlobsFile), err)
		}
	}
	if got := PlanDigest(summary, files[filepath.ToSlash(ChangesFile)], blobs); got != wantDigest {
		return fmt.Errorf("plan digest %s, want %s (--digest): these are not the approved plans", got, wantDigest)
	}
	return writePlans(dir, plans, files)
}

// checkNoPlans refuses a .plans that holds anything but directories.
func checkNoPlans(plans string) error {
	err := filepath.WalkDir(plans, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return errors.New(".plans already holds files; unpack needs a checkout without plans")
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// openBundle checks the header against key and decrypts the body.
func openBundle(key StateKey, data []byte) ([]byte, error) {
	if len(data) < len(bundleMagic)+1 || string(data[:len(bundleMagic)]) != bundleMagic {
		return nil, errors.New("cannot decrypt: not a plans bundle")
	}
	n := int(data[len(bundleMagic)])
	idEnd := len(bundleMagic) + 1 + n
	hdrEnd := idEnd + bundleSaltLen + bundleNonceLen
	if len(data) < hdrEnd {
		return nil, errors.New("cannot decrypt: the bundle is truncated")
	}
	id := string(data[len(bundleMagic)+1 : idEnd])
	if !keyIDRe.MatchString(id) {
		return nil, errors.New("cannot decrypt: the bundle's state key id is not valid")
	}
	if id != key.ID {
		return nil, fmt.Errorf("bundle encrypted with state key %s, %s is %s", id, EnvStateKey, key.ID)
	}
	salt := data[idEnd : idEnd+bundleSaltLen]
	nonce := data[idEnd+bundleSaltLen : hdrEnd]
	aead, err := bundleAEAD(key, salt)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nonce, data[hdrEnd:], data[:hdrEnd])
	if err != nil {
		return nil, fmt.Errorf("cannot decrypt the bundle with state key %s (wrong passphrase in %s, or a damaged file)", key.ID, EnvStateKey)
	}
	return plain, nil
}

// readBundleTar reads the decrypted gzip(tar): the manifest, then the
// .plans files by slash name. It refuses any entry that is not a regular
// file under .plans/ with a local, clean name, a repeated name, and more
// than maxPlansSize bytes in all.
func readBundleTar(plain []byte) (map[string][]byte, bundleManifestJSON, error) {
	var man bundleManifestJSON
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, man, fmt.Errorf("bad bundle body: %w", err)
	}
	tr := tar.NewReader(zr)
	files := map[string][]byte{}
	var total int64
	first := true
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, man, fmt.Errorf("bad entry: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			return nil, man, fmt.Errorf("bad entry %q: not a regular file", h.Name)
		}
		if h.Size < 0 || h.Size > maxPlansSize-total {
			return nil, man, fmt.Errorf("bad entry %q: the plans exceed %d bytes", h.Name, maxPlansSize)
		}
		total += h.Size
		if first {
			first = false
			if h.Name != bundleManifest {
				return nil, man, fmt.Errorf("bad entry %q: the first entry must be %s", h.Name, bundleManifest)
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, man, fmt.Errorf("bad entry %q: %w", h.Name, err)
			}
			if err := json.Unmarshal(b, &man); err != nil {
				return nil, man, fmt.Errorf("bad manifest: %w", err)
			}
			if man.Format != bundleFormat {
				return nil, man, fmt.Errorf("bad manifest: format %d, want %d", man.Format, bundleFormat)
			}
			continue
		}
		name := h.Name
		if !strings.HasPrefix(name, ".plans/") || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(name)) {
			return nil, man, fmt.Errorf("bad entry %q: not a clean path under .plans/", name)
		}
		if _, dup := files[name]; dup {
			return nil, man, fmt.Errorf("bad entry %q: repeated", name)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, man, fmt.Errorf("bad entry %q: %w", name, err)
		}
		files[name] = b
	}
	if first {
		return nil, man, errors.New("bad bundle: no manifest")
	}
	return files, man, nil
}

// writePlans writes files into a new dir/.plans.unpack-* and renames it to
// plans; the temporary directory is removed on any error.
func writePlans(dir, plans string, files map[string][]byte) (err error) {
	tmp, err := os.MkdirTemp(dir, ".plans.unpack-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	for name, b := range files {
		p := filepath.Join(tmp, filepath.FromSlash(strings.TrimPrefix(name, ".plans/")))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return err
		}
	}
	// A .plans of empty directories only (checked again: a file may have
	// appeared since UnpackPlans began) gives way to the unpacked one.
	if err := checkNoPlans(plans); err != nil {
		return err
	}
	if err := os.RemoveAll(plans); err != nil {
		return err
	}
	return os.Rename(tmp, plans)
}
