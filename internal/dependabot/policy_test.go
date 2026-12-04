package dependabot

import (
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePolicy(t *testing.T) {
	dir := t.TempDir()
	policy := `labels:
  deps: {color: "123456"}
  infra: {color: "aaaaaa"}
ecosystems:
  gomod:
    - directory: /
      labels: [deps]
      schedule: {interval: weekly}
  npm:
    - directory: /
      schedule: {interval: daily}
registries:
  shared: {type: git}
multi-ecosystem-groups:
  weekly: {labels: [infra], schedule: {interval: weekly}}
repositories:
  demo:
    labels: {deps: {color: "aaaaaa"}}
    ecosystems:
      gomod:
        - directories: [/one, /two]
          registries: ["*"]
          multi-ecosystem-group: weekly
          labels: [deps]
        - directory: /three
          schedule: {interval: daily}
          ignore: [{dependency-name: "*"}]
`
	if err := os.WriteFile(filepath.Join(dir, "dependabot-policy.yaml"), []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	effective := map[string]any{"dependabot": map[string]any{"ecosystems": []any{"gomod"}}}
	got, err := Resolve(dir, "demo", effective)
	if err != nil {
		t.Fatal(err)
	}
	var doc Document
	if err := yaml.Unmarshal([]byte(got.Content), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Updates) != 2 || doc.Updates[1]["directory"] != "/three" || doc.Updates[1]["ignore"] == nil || doc.Updates[0]["package-ecosystem"] != "gomod" || len(doc.Registries) != 1 || len(doc.Groups) != 1 || len(got.Labels) != 2 || got.Labels["deps"].Color != "aaaaaa" {
		t.Fatalf("rendered %s, labels %v", got.Content, got.Labels)
	}
	effective["archived"] = true
	if got, err = Resolve(dir, "demo", effective); err != nil || got.Content != "" {
		t.Fatal(got, err)
	}
	effective["archived"] = false
	effective["dependabot"] = map[string]any{"ecosystems": []any{"missing"}}
	if _, err = Resolve(dir, "demo", effective); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatal(err)
	}
}
