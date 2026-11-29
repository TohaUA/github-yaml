package export

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

// obj is an ordered YAML mapping, so exported files keep the data
// contract's key order.
type obj []field

type field struct {
	key string
	val any
}

func (o *obj) set(k string, v any) { *o = append(*o, field{k, v}) }

// sortedObj builds a mapping from m with keys in sorted order.
func sortedObj[V any](m map[string]V, less func(a, b string) bool) obj {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	if less == nil {
		sort.Strings(keys)
	} else {
		sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
	}
	o := obj{}
	for _, k := range keys {
		o.set(k, m[k])
	}
	return o
}

// caseless orders logins and names case-insensitively, then exactly.
func caseless(a, b string) bool {
	la, lb := strings.ToLower(a), strings.ToLower(b)
	if la != lb {
		return la < lb
	}
	return a < b
}

// yaml11Words decode as booleans (or null) under YAML 1.1 resolvers; yaml.v3
// would leave them plain, so they are quoted for any reader. So is <<, which
// yaml.v3 writes plain but OpenTofu reads as a merge key.
var yaml11Words = map[string]bool{"y": true, "n": true, "yes": true, "no": true, "on": true, "off": true, "~": true, "<<": true}

// floatLike is YAML's float form. yaml.v3 leaves a match plain when the
// number overflows float64 (a label color 1E1000), but other resolvers, such
// as OpenTofu's yamldecode, still read it as a number, so it is quoted.
var floatLike = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)

// strNode is s as a string scalar, quoted where a plain scalar would read
// as something else. "<<" is quoted too: yaml.v3 leaves it plain, and a
// plain "<<" is a merge key, which validate refuses (and decodes as one).
func strNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if s == "<<" || yaml11Words[strings.ToLower(s)] || floatLike.MatchString(s) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

func toNode(v any) *yaml.Node {
	switch x := v.(type) {
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	case string:
		return strNode(x)
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(x)}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(x)}
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(x, 10)}
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: x.String()}
	case []string:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, s := range x {
			n.Content = append(n.Content, strNode(s))
		}
		return n
	case []obj:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if len(x) == 0 {
			n.Style = yaml.FlowStyle
		}
		for _, o := range x {
			n.Content = append(n.Content, toNode(o))
		}
		return n
	case obj:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if len(x) == 0 {
			n.Style = yaml.FlowStyle
		}
		for _, f := range x {
			n.Content = append(n.Content, strNode(f.key), toNode(f.val))
		}
		return n
	}
	panic(fmt.Sprintf("export: unsupported YAML value %T", v))
}

// render writes the $schema header for schema and then doc.
func render(schema string, doc obj) []byte {
	var b bytes.Buffer
	b.WriteString(validate.Header(schema, EngineVersion) + "\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(toNode(doc)); err != nil {
		panic(err) // nodes built above always encode
	}
	_ = enc.Close()
	return b.Bytes()
}
