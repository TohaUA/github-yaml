// Package dependabot renders a repository's selected ecosystems using the
// policy in the owner's config checkout. Repository names and registry
// references stay in that checkout.
package dependabot

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type Label struct {
	Color       string `yaml:"color" json:"color"`
	Description string `yaml:"description,omitempty" json:"description"`
}

type Rules struct {
	Labels     map[string]Label            `yaml:"labels,omitempty"`
	Ecosystems map[string][]map[string]any `yaml:"ecosystems"`
	Registries map[string]any              `yaml:"registries,omitempty"`
	Groups     map[string]map[string]any   `yaml:"multi-ecosystem-groups,omitempty"`
}

type Policy struct {
	Rules `yaml:",inline"`
	// Repositories holds per-repository overrides.
	//
	// Deprecated: since v0.8.0; read for one release, then removed. Use
	// dependabot/<repo>.yaml (ReadOverride).
	Repositories map[string]Rules `yaml:"repositories"`
}

type Document struct {
	Version    int                       `yaml:"version"`
	Registries map[string]any            `yaml:"registries,omitempty"`
	Groups     map[string]map[string]any `yaml:"multi-ecosystem-groups,omitempty"`
	Updates    []map[string]any          `yaml:"updates"`
}

type Desired struct {
	Content string
	Labels  map[string]Label
}

// Resolve compiles the effective repo document. An absent selection, an
// empty list, and an archived repository leave the live file untouched.
func Resolve(dir, repo string, effective map[string]any) (Desired, error) {
	section, _ := effective["dependabot"].(map[string]any)
	selected, _ := section["ecosystems"].([]any)
	if effective["archived"] == true || len(selected) == 0 {
		return Desired{}, nil
	}
	if effective["fork"] != nil {
		return Desired{}, fmt.Errorf("Dependabot policy cannot target a configured fork")
	}
	f, err := os.Open(filepath.Join(dir, "dependabot-policy.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return Desired{}, errors.New("dependabot-policy.yaml is required when a repository selects dependabot.ecosystems")
	}
	if err != nil {
		return Desired{}, policyReadError(err)
	}
	defer f.Close()
	var policy Policy
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&policy); err != nil {
		return Desired{}, fmt.Errorf("dependabot-policy.yaml: %w", err)
	}
	file, found, err := ReadOverride(dir, repo)
	if err != nil {
		return Desired{}, err
	}
	legacy, inLegacy := policy.Repositories[repo]
	if found && inLegacy {
		return Desired{}, fmt.Errorf("%s: %w", BothPlacesMessage(repo), ErrBothPlaces)
	}
	override := legacy
	if found {
		override = file
	}
	where := "dependabot-policy.yaml or " + OverrideDir + "/" + repo + ".yaml"
	doc := Document{Version: 2}
	definitions := map[string]Label{}
	maps.Copy(definitions, policy.Labels)
	maps.Copy(definitions, override.Labels)
	needed := map[string]Label{}
	for _, v := range selected {
		ecosystem, ok := v.(string)
		if !ok {
			return Desired{}, fmt.Errorf("ecosystem must be a string")
		}
		blocks, ok := override.Ecosystems[ecosystem]
		if !ok {
			blocks = policy.Ecosystems[ecosystem]
		}
		if len(blocks) == 0 {
			return Desired{}, fmt.Errorf("no update blocks for ecosystem %q", ecosystem)
		}
		for _, block := range blocks {
			if _, set := block["package-ecosystem"]; set {
				return Desired{}, fmt.Errorf("%s: package-ecosystem comes from the selection", ecosystem)
			}
			block["package-ecosystem"] = ecosystem
			if err := collectLabels(needed, definitions, block, where); err != nil {
				return Desired{}, err
			}
			if group, ok := block["multi-ecosystem-group"].(string); ok {
				rules, ok := override.Groups[group]
				if !ok {
					rules, ok = policy.Groups[group]
				}
				if !ok {
					return Desired{}, fmt.Errorf("undefined multi-ecosystem-group %q", group)
				}
				if doc.Groups == nil {
					doc.Groups = map[string]map[string]any{}
				}
				doc.Groups[group] = rules
				if err := collectLabels(needed, definitions, rules, where); err != nil {
					return Desired{}, err
				}
			}
			if err := doc.includeRegistries(block["registries"], policy.Registries, override.Registries); err != nil {
				return Desired{}, err
			}
			doc.Updates = append(doc.Updates, block)
		}
	}
	content, err := yaml.Marshal(doc)
	if err != nil {
		return Desired{}, err
	}
	return Desired{Content: string(content), Labels: needed}, nil
}

func collectLabels(needed, definitions map[string]Label, block map[string]any, where string) error {
	if block["labels"] == nil {
		return nil
	}
	names, ok := block["labels"].([]any)
	if !ok {
		return fmt.Errorf("labels must be a list")
	}
	for _, v := range names {
		name, ok := v.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return fmt.Errorf("invalid label name")
		}
		def, ok := definitions[name]
		if !ok {
			return fmt.Errorf("no label definition for %q in %s", name, where)
		}
		for existing := range needed {
			if existing != name && strings.EqualFold(name, existing) {
				return fmt.Errorf("label names %q and %q differ only in case", name, existing)
			}
		}
		needed[name] = def
	}
	return nil
}

func (doc *Document) includeRegistries(raw any, shared, overrides map[string]any) error {
	if raw == nil {
		return nil
	}
	refs, ok := raw.([]any)
	if raw == "*" {
		refs = []any{"*"}
	} else if !ok {
		return fmt.Errorf("registries must be a list or '*'")
	}
	if doc.Registries == nil {
		doc.Registries = map[string]any{}
	}
	for _, v := range refs {
		key, ok := v.(string)
		if !ok {
			return fmt.Errorf("registry name must be a string")
		}
		if key == "*" {
			maps.Copy(doc.Registries, shared)
			maps.Copy(doc.Registries, overrides)
			continue
		}
		registry, ok := overrides[key]
		if !ok {
			registry, ok = shared[key]
		}
		if !ok {
			return fmt.Errorf("undefined registry %q", key)
		}
		doc.Registries[key] = registry
	}
	return nil
}

// policyReadError names dependabot-policy.yaml relative to the config, not
// by its path on this machine.
func policyReadError(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("dependabot-policy.yaml: %w", err)
}
