package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/TohaUA/github-yaml/internal/repofile"
	"gopkg.in/yaml.v3"
)

// A live export cannot infer policy ownership from a generated file.
// Retain the existing selection and leave policy-owned labels in the policy.
func retainDependabot(dir, repo string, live []byte) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "repos", repo+".yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return live, nil
	}
	if err != nil {
		return nil, err
	}
	var old map[string]any
	if err = yaml.Unmarshal(raw, &old); err != nil {
		// Explicit export can replace an invalid pre-existing manifest.
		return live, nil
	}
	selection, owned := old["dependabot"]
	if !owned {
		return live, nil
	}
	desired, err := repofile.Dependabot(dir, repo)
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	if err = yaml.Unmarshal(live, &root); err != nil {
		return nil, err
	}
	if len(root.Content) == 0 {
		return live, nil
	}
	doc := root.Content[0]
	value := new(yaml.Node)
	if err = value.Encode(selection); err != nil {
		return nil, err
	}
	doc.Content = append(doc.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "dependabot"}, value)
	if len(desired.Labels) > 0 {
		declared, managed, _, err := repofile.Labels(dir, repo)
		if err != nil {
			return nil, err
		}
		policyOnly := map[string]bool{}
		for name := range desired.Labels {
			policyOnly[strings.ToLower(name)] = true
		}
		for _, name := range declared {
			delete(policyOnly, strings.ToLower(name))
		}
		for i := 0; i < len(doc.Content); i += 2 {
			if doc.Content[i].Value != "labels" {
				continue
			}
			if !managed {
				if _, set := old["labels"]; set {
					doc.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
				} else {
					doc.Content = append(doc.Content[:i], doc.Content[i+2:]...)
				}
				break
			}
			labels := doc.Content[i+1]
			pairs := labels.Content
			labels.Content = nil
			for j := 0; j < len(pairs); j += 2 {
				if !policyOnly[strings.ToLower(pairs[j].Value)] {
					labels.Content = append(labels.Content, pairs[j], pairs[j+1])
				}
			}
			break
		}
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err = enc.Encode(&root); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
