package docgen

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const ciWorkflowsSource = ".github/workflows/ghyaml-*.yml"

func init() {
	register(Page{Path: "docs/reference/ci-workflows.md", Source: ciWorkflowsSource, Render: renderCIWorkflows})
}

// renderCIWorkflows lists, per reusable workflow, its workflow_call inputs,
// secrets and outputs and its jobs, in the order the file declares them.
func renderCIWorkflows(root string) ([]byte, error) {
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "ghyaml-*.yml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no %s", ciWorkflowsSource)
	}
	sort.Strings(files)
	var b strings.Builder
	b.WriteString(Header(ciWorkflowsSource) + "\n\n# CI workflows\n\n")
	b.WriteString("The reusable workflows (`on: workflow_call`) in `.github/workflows/`: ")
	b.WriteString("their inputs, secrets, outputs and jobs, read from the workflow files.\n")
	for _, f := range files {
		name := filepath.Base(f)
		sec, err := ciWorkflowSection(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		fmt.Fprintf(&b, "\n## %s\n%s", name, sec)
	}
	return []byte(b.String()), nil
}

func ciWorkflowSection(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return "", fmt.Errorf("not a YAML document")
	}
	top := doc.Content[0]
	call := ciChild(ciChild(top, "on"), "workflow_call")
	if call == nil {
		return "", fmt.Errorf("no on.workflow_call")
	}
	var b strings.Builder

	b.WriteString("\n### Inputs\n\n")
	var rows [][]string
	err = ciEach(ciChild(call, "inputs"), func(k string, v *yaml.Node) error {
		def := ""
		if d := ciChild(v, "default"); d != nil {
			if d.Kind != yaml.ScalarNode {
				return fmt.Errorf("input %s: default is not a scalar", k)
			}
			def = code(d.Value)
		}
		rows = append(rows, []string{code(k), ciScalar(v, "type"), ciRequired(v), def, ciScalar(v, "description")})
		return nil
	})
	if err != nil {
		return "", err
	}
	ciTable(&b, []string{"Name", "Type", "Required", "Default", "Description"}, rows)

	b.WriteString("\n### Secrets\n\n")
	rows = nil
	_ = ciEach(ciChild(call, "secrets"), func(k string, v *yaml.Node) error {
		rows = append(rows, []string{code(k), ciRequired(v), ciScalar(v, "description")})
		return nil
	})
	ciTable(&b, []string{"Name", "Required", "Description"}, rows)

	if outs := ciChild(call, "outputs"); outs != nil {
		b.WriteString("\n### Outputs\n\n")
		rows = nil
		_ = ciEach(outs, func(k string, v *yaml.Node) error {
			rows = append(rows, []string{code(k), ciScalar(v, "description")})
			return nil
		})
		ciTable(&b, []string{"Name", "Description"}, rows)
	}

	b.WriteString("\n### Jobs\n\n")
	jobs := ciChild(top, "jobs")
	if jobs == nil {
		return "", fmt.Errorf("no jobs")
	}
	err = ciEach(jobs, func(k string, v *yaml.Node) error {
		line := "- " + code(k)
		if n := ciScalar(v, "name"); n != "" {
			line += ": " + n
		}
		var needs []string
		if nd := ciChild(v, "needs"); nd != nil {
			switch nd.Kind {
			case yaml.ScalarNode:
				needs = append(needs, code(nd.Value))
			case yaml.SequenceNode:
				for _, e := range nd.Content {
					needs = append(needs, code(e.Value))
				}
			default:
				return fmt.Errorf("job %s: needs is neither a string nor a list", k)
			}
		}
		if len(needs) > 0 {
			line += " (needs " + strings.Join(needs, ", ") + ")"
		}
		b.WriteString(line + "\n")
		return nil
	})
	if err != nil {
		return "", err
	}
	return b.String(), nil
}

// ciChild returns the value of key in mapping m, or nil.
func ciChild(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// ciEach calls fn for every entry of mapping m, in file order.
func ciEach(m *yaml.Node, fn func(string, *yaml.Node) error) error {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if err := fn(m.Content[i].Value, m.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// ciScalar returns the scalar value of key in m, or "".
func ciScalar(m *yaml.Node, key string) string {
	if v := ciChild(m, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

// ciRequired renders `required`, which GitHub treats as false when absent.
func ciRequired(m *yaml.Node) string {
	if ciScalar(m, "required") == "true" {
		return "yes"
	}
	return "no"
}

func ciTable(b *strings.Builder, header []string, rows [][]string) {
	if len(rows) == 0 {
		b.WriteString("None.\n")
		return
	}
	b.WriteString(Table(header, rows))
}
