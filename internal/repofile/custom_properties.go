package repofile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// CustomProperty is the part of one org/custom-properties.yaml definition
// the CLI needs.
type CustomProperty struct {
	ValueType    string  `yaml:"value_type"`
	Required     bool    `yaml:"required"`
	DefaultValue *string `yaml:"default_value"`
}

// NoDefault reports whether a definition of value type t may not have a
// default_value (and so may not be required, which GitHub ties to a
// default). Provider integrations/github v6.13.0 reads the default back
// with go-github's CustomProperty.DefaultValueString, which returns "" for
// every type but string, single_select and url, so a true_false or
// multi_select default would plan an update on every run. Lift this when
// the provider reads those defaults back.
func NoDefault(t string) bool {
	return t == "true_false" || t == "multi_select"
}

// NoDefaultReason is why a type NoDefault refuses cannot have a default.
// For messages; t is the value type.
func NoDefaultReason(t string) string {
	return "provider integrations/github v6.13.0 reads a " + t + " default back as empty, so every plan would update it"
}

// NoDefaultInstead is what to use instead of a default for a type NoDefault
// refuses. For messages; t is the value type.
func NoDefaultInstead(t string) string {
	if t == "multi_select" {
		return "use single_select instead if one value is enough"
	}
	return `use single_select with allowed_values ["true", "false"] instead`
}

// CustomProperties reads dir/org/custom-properties.yaml: the definitions by
// name, and whether the file exists (an absent file manages nothing; a
// present one, even {} or comments only, is authoritative).
func CustomProperties(dir string) (defs map[string]CustomProperty, present bool, err error) {
	p := filepath.Join(dir, "org", "custom-properties.yaml")
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defs = map[string]CustomProperty{}
	if err := yaml.Unmarshal(b, &defs); err != nil {
		return nil, true, fmt.Errorf("%s: %w", p, err)
	}
	if defs == nil {
		defs = map[string]CustomProperty{}
	}
	return defs, true, nil
}
