package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

const policyFile = "dependabot-policy.yaml"

// splitDependabot moves each dependabot-policy.yaml repositories.<r> entry
// into dependabot/<r>.yaml (v0.8.0) and deletes the repositories key. An
// entry's head and line comments open its file and its foot comment ends
// it; the comments of the repositories key and of its mapping stay in the
// policy. It is idempotent: a dependabot/<r>.yaml that already holds what
// it would write is kept, and a policy without repositories is left alone.
func splitDependabot(files map[string][]byte, toVersion string) (map[string][]byte, error) {
	src, ok := files[policyFile]
	if !ok {
		return nil, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", policyFile, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil // empty, comment-only or not a mapping: validate reports it
	}
	root := doc.Content[0]
	at := -1
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "repositories" {
			at = i
			break
		}
	}
	if at < 0 {
		return nil, nil
	}
	from := versionOf(src)
	if n, what := firstRestricted(root); n != nil {
		return nil, fmt.Errorf("migrate: %s line %d: %s are not allowed (github-yaml validate refuses them too); replace each anchor, alias and merge key with the value it stands for, then rerun github-yaml upgrade --from %s", policyFile, n.Line, what, from)
	}
	// The YAML value decoder next: it is the duplicate-key guard (the node
	// decode above accepts duplicate keys, and the loop above would move only
	// the first repositories). Unknown keys are left to the strict decode of
	// each file written, which names that file.
	var value any
	if err := yaml.Unmarshal(src, &value); err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", policyFile, err)
	}
	key, repos := root.Content[at], root.Content[at+1]
	empty := repos.Kind == yaml.ScalarNode && repos.ShortTag() == "!!null"
	if !empty && repos.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("migrate: %s: repositories is not a mapping; fix it by hand, then rerun github-yaml upgrade", policyFile)
	}
	out := map[string][]byte{}
	var names []string
	for i := 0; i+1 < len(repos.Content); i += 2 {
		names = append(names, repos.Content[i].Value)
	}
	for _, n := range names {
		if err := config.ValidRepoName(n); err != nil {
			return nil, fmt.Errorf("migrate: %s repositories: %w; rename it by hand, then rerun github-yaml upgrade --from %s", policyFile, err, from)
		}
	}
	if c := validate.CaseCollisions(names); len(c) > 0 {
		return nil, fmt.Errorf("migrate: %s repositories.%s and repositories.%s differ only in case and would share one file on a case-insensitive disk; keep one, then rerun github-yaml upgrade --from %s", policyFile, c[0][0], c[0][1], from)
	}
	for i := 0; i+1 < len(repos.Content); i += 2 {
		k, v := repos.Content[i], repos.Content[i+1]
		rel := dependabot.OverrideDir + "/" + k.Value + ".yaml"
		entry := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{v},
			HeadComment: joinComments(k.HeadComment, k.LineComment), FootComment: k.FootComment}
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(entry); err != nil {
			return nil, fmt.Errorf("migrate: %s repositories.%s: %w", policyFile, k.Value, err)
		}
		if err := enc.Close(); err != nil {
			return nil, err
		}
		b := append([]byte(validate.Header("dependabot-repo", toVersion)+"\n"), buf.Bytes()...)
		if err := decodeStrict(b, &dependabot.Rules{}); err != nil {
			return nil, fmt.Errorf("migrate: %s (from %s repositories.%s): %w; fix the entry by hand, then rerun github-yaml upgrade --from %s", rel, policyFile, k.Value, err, from)
		}
		for f, existing := range files {
			if !strings.EqualFold(f, rel) {
				continue
			}
			if f != rel || !bytes.Equal(rewriteHeader(existing, "dependabot-repo", toVersion), b) {
				return nil, fmt.Errorf("migrate: %s already exists with other content; merge it with %s repositories.%s by hand, then rerun github-yaml upgrade --from %s", f, policyFile, k.Value, from)
			}
		}
		if _, exists := files[rel]; !exists {
			out[rel] = b
		}
	}
	// Only the comments of the repositories key and of its mapping stay:
	// each entry's comments went into its own file (nodeComments would
	// copy them back).
	kept := []string{key.HeadComment, key.LineComment, repos.HeadComment, repos.LineComment, repos.FootComment, key.FootComment}
	root.Content = append(root.Content[:at], root.Content[at+2:]...)
	keepComments(&doc, root, at, kept)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", policyFile, err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	if err := decodeStrict(buf.Bytes(), &dependabot.Policy{}); err != nil {
		return nil, fmt.Errorf("migrate: %s without repositories: %w; fix it by hand, then rerun github-yaml upgrade --from %s", policyFile, err, from)
	}
	out[policyFile] = buf.Bytes()
	return out, nil
}

// decodeStrict decodes b into v as the engine reads it (KnownFields); an
// empty or comment-only document decodes to nothing.
func decodeStrict(b []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// firstRestricted is the first node under n, in document order, that
// validate refuses in a config file: an anchor, or a merge key. It uses
// validate's predicates and never follows an alias. YAML puts an anchor
// before its aliases, so a policy that uses an alias hits its anchor first.
func firstRestricted(n *yaml.Node) (*yaml.Node, string) {
	if n.Anchor != "" {
		return n, "anchors (&" + n.Anchor + ")"
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Kind == yaml.ScalarNode && (c.Tag == "!!merge" || (c.Value == "<<" && c.Style == 0)) {
			return c, "merge keys (<<)"
		}
		if c.Kind == yaml.AliasNode {
			continue
		}
		if r, what := firstRestricted(c); r != nil {
			return r, what
		}
	}
	return nil, ""
}

// versionOf is the version the `$schema` header of b names, or "<version>"
// when it has none: the from-version a rerun of upgrade needs.
func versionOf(b []byte) string {
	if i, v, _ := headerLine(strings.Split(string(b), "\n")); i >= 0 {
		return v
	}
	return "<version>"
}

func joinComments(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n" + b
}
