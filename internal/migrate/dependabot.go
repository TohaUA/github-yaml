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
	// The YAML value decoder first: it refuses what the node walk below
	// cannot handle (an anchor that contains itself would recurse forever;
	// an invalid merge would be dropped). Unknown keys are left to the
	// strict decode of each file written, which names that file.
	var value any
	if err := yaml.Unmarshal(src, &value); err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", policyFile, err)
	}
	key, repos := root.Content[at], root.Content[at+1]
	empty := repos.Kind == yaml.ScalarNode && repos.ShortTag() == "!!null"
	if !empty && repos.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("migrate: %s: repositories is not a mapping; fix it by hand, then rerun github-yaml upgrade", policyFile)
	}
	from := versionOf(src)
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
		entry := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{expand(v, false)},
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
	inside := map[*yaml.Node]bool{}
	walk(repos, func(n *yaml.Node) { inside[n] = true })
	var dangling *yaml.Node
	walk(root, func(n *yaml.Node) {
		if n.Kind == yaml.AliasNode && inside[n.Alias] && dangling == nil {
			dangling = n
		}
	})
	if dangling != nil {
		return nil, fmt.Errorf("migrate: %s line %d uses anchor &%s, defined inside repositories, which moves to dependabot/; inline it by hand (copy the anchored value in place of *%s), then rerun github-yaml upgrade --from %s", policyFile, dangling.Line, dangling.Value, dangling.Value, from)
	}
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

// walk calls f on n and every node below it, aliases not followed.
func walk(n *yaml.Node, f func(*yaml.Node)) {
	f(n)
	for _, c := range n.Content {
		walk(c, f)
	}
}

// expand returns a deep copy of n that stands alone: an alias becomes a
// copy of its target, a merge key (<<) becomes the keys it merges, and no
// anchor is left. Per YAML merge semantics a key of the mapping itself wins
// over a merged one, and an earlier merged mapping over a later one. A
// copy made for an alias drops the target's comments (they stay with the
// anchor), as does a copy made inside one (dropComments).
func expand(n *yaml.Node, dropComments bool) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return expand(n.Alias, true)
	}
	c := *n
	c.Anchor = ""
	if dropComments {
		c.HeadComment, c.LineComment, c.FootComment = "", "", ""
	}
	c.Content = nil
	if n.Kind != yaml.MappingNode {
		for _, k := range n.Content {
			c.Content = append(c.Content, expand(k, dropComments))
		}
		return &c
	}
	own := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if !isMerge(n.Content[i]) {
			own[n.Content[i].Value] = true
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !isMerge(k) {
			c.Content = append(c.Content, expand(k, dropComments), expand(v, dropComments))
			continue
		}
		sources := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			sources = v.Content
		}
		first := len(c.Content)
		for _, src := range sources {
			m := expand(src, true)
			for j := 0; j+1 < len(m.Content); j += 2 {
				if mk := m.Content[j].Value; !own[mk] {
					own[mk] = true
					c.Content = append(c.Content, m.Content[j], m.Content[j+1])
				}
			}
		}
		if first < len(c.Content) && !dropComments {
			c.Content[first].HeadComment = joinComments(k.HeadComment, joinComments(k.LineComment, c.Content[first].HeadComment))
		}
	}
	return &c
}

func isMerge(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && (k.Tag == "!!merge" || k.ShortTag() == "!!merge")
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
