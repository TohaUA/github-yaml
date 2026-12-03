package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
	"gopkg.in/yaml.v3"
)

// cmdLabelRename is `label-rename --repo R --from A --to B`
// (docs/reference/cli.md#label-rename): it
// renames the live label A to B with the REST rename (PATCH
// /repos/{o}/{r}/labels/{A} with new_name), so issues and pull requests keep
// the label, then renames the key A under labels in repos/R.yaml, changing
// nothing else in the file. Before any write it refuses when A is not a live
// label, when B is one (GitHub compares names case-insensitively; a rename
// that only changes A's case is allowed), when repos/R.yaml declares no
// label A (a label from defaults.yaml is renamed there by hand), and when it
// already declares B. It writes with the token in the environment (GH_TOKEN,
// else GITHUB_TOKEN; the Taskfile passes the operator's gh token).
func cmdLabelRename(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("label-rename", stderr)
	repo := fl.String("repo", "", "repository whose label is renamed")
	from := fl.String("from", "", "current label name, as GitHub and repos/<repo>.yaml spell it")
	to := fl.String("to", "", "new label name")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if *repo == "" || *from == "" || *to == "" || *from == *to {
		fmt.Fprintln(stderr, "label-rename: --repo R, --from A and --to B (B differs from A) are required")
		return exitError
	}
	if err := labelRename(*dir, *repo, *from, *to, stdout); err != nil {
		fmt.Fprintln(stderr, "label-rename:", err)
		return exitError
	}
	return 0
}

func labelRename(dir, repo, from, to string, stdout io.Writer) error {
	if err := config.ValidRepoName(repo); err != nil {
		return err
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return err
	}
	file := "repos/" + repo + ".yaml"
	path := filepath.Join(cfg.Dir, "repos", repo+".yaml")
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	c, err := ghapi.NewFromEnv()
	if err != nil {
		return err
	}
	ctx := context.Background()
	live, err := imports.Labels(ctx, c, cfg.Owner, repo)
	if err != nil {
		return err
	}
	full := cfg.Owner + "/" + repo
	found := false
	for _, l := range live {
		if l.Name == from {
			found = true
		} else if strings.EqualFold(l.Name, to) {
			return fmt.Errorf("label %s is live on %s; rename or delete it first", l.Name, full)
		}
	}
	if !found {
		return fmt.Errorf("label %s is not live on %s (names are matched exactly)", from, full)
	}
	out, err := renameLabelKey(src, from, to)
	if err != nil {
		return fmt.Errorf("%s %w", file, err)
	}
	p := "/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(repo) + "/labels/" + url.PathEscape(from)
	if err := c.Do(ctx, http.MethodPatch, p, map[string]string{"new_name": to}, nil); err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("renamed %s to %s on GitHub, but %s was not rewritten (rename the key by hand): %w", from, to, file, err)
	}
	if err := os.WriteFile(path, out, st.Mode().Perm()); err != nil {
		return fmt.Errorf("renamed %s to %s on GitHub, but %s was not rewritten (rename the key by hand): %w", from, to, file, err)
	}
	fmt.Fprintf(stdout, "%s: label %s renamed to %s on GitHub and in %s\n", full, from, to, file)
	return nil
}

// renameLabelKey returns src with the key from of its top-level labels
// mapping replaced by to, and every other byte unchanged: the key's token is
// found through the yaml.v3 node's line and column and replaced in place,
// written as YAML would write the string to (quoted only when needed). The
// error completes "repos/<repo>.yaml …".
func renameLabelKey(src []byte, from, to string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("does not parse: %w", err)
	}
	var labels *yaml.Node
	if len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
		m := doc.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == "labels" {
				labels = m.Content[i+1]
			}
		}
	}
	if labels == nil || labels.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("declares no label %s (labels from defaults.yaml are renamed there by hand)", from)
	}
	var key *yaml.Node
	for i := 0; i+1 < len(labels.Content); i += 2 {
		k := labels.Content[i]
		switch {
		case k.Value == from:
			key = k
		case strings.EqualFold(k.Value, to):
			return nil, fmt.Errorf("already declares label %s", k.Value)
		}
	}
	if key == nil {
		return nil, fmt.Errorf("declares no label %s (labels from defaults.yaml are renamed there by hand)", from)
	}
	start, err := offset(src, key.Line, key.Column)
	if err != nil {
		return nil, err
	}
	tok, err := keyToken(src[start:], key)
	if err != nil {
		return nil, err
	}
	enc, err := yaml.Marshal(to)
	if err != nil {
		return nil, err
	}
	repl := strings.TrimSuffix(string(enc), "\n")
	if strings.Contains(repl, "\n") {
		return nil, fmt.Errorf("cannot hold the label name %q as a key on one line", to)
	}
	var out bytes.Buffer
	out.Write(src[:start])
	out.WriteString(repl)
	out.Write(src[start+len(tok):])
	return out.Bytes(), nil
}

// offset is the byte offset of 1-based line and column (in characters).
func offset(src []byte, line, col int) (int, error) {
	off := 0
	for l := 1; l < line; l++ {
		i := bytes.IndexByte(src[off:], '\n')
		if i < 0 {
			return 0, errors.New("key position is outside the file")
		}
		off += i + 1
	}
	for c := 1; c < col; c++ {
		if off >= len(src) || src[off] == '\n' {
			return 0, errors.New("key position is outside its line")
		}
		_, n := utf8.DecodeRune(src[off:])
		off += n
	}
	return off, nil
}

// keyToken is the text of key's token at the start of rest: the plain,
// single- or double-quoted scalar whose value is key.Value. Anything else
// (an alias, a multi-line key) is refused rather than guessed.
func keyToken(rest []byte, key *yaml.Node) ([]byte, error) {
	var tok []byte
	switch key.Style {
	case 0:
		tok = rest[:min(len(key.Value), len(rest))]
	case yaml.DoubleQuotedStyle, yaml.SingleQuotedStyle:
		q := rest[0]
		for i := 1; i < len(rest) && rest[i] != '\n'; i++ {
			if key.Style == yaml.DoubleQuotedStyle && rest[i] == '\\' {
				i++
				continue
			}
			if rest[i] == q {
				if key.Style == yaml.SingleQuotedStyle && i+1 < len(rest) && rest[i+1] == q {
					i++
					continue
				}
				tok = rest[:i+1]
				break
			}
		}
	default:
		return nil, errors.New("spells the label key in a style label-rename does not edit; rename it by hand")
	}
	var v string
	if tok == nil || yaml.Unmarshal(tok, &v) != nil || v != key.Value {
		return nil, errors.New("could not locate the label key's text; rename it by hand")
	}
	return tok, nil
}
