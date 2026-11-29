package export

import (
	"os"
	"path/filepath"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// trickyStrings look like another YAML type to some resolver: YAML 1.1 and
// 1.2 booleans, nulls, numbers in every base and spelling, timestamps,
// sexagesimals, merge keys, and near misses of each.
var trickyStrings = []string{
	"1.0", "+1", "0x1F", "0X1F", "+0x1F", "-0x1F", "2024-01-01", ".inf", "~", "Y", "on", "null", "1e3", "1_000",
	"0b1", "0B1", "12:30", "<<", "0", "00", "-0", "0b2", "0b9", "0b1_2", "0b_", "0_", "08", "0o17", "0O17",
	"+0o17", "0o8", "-0b1", "+0b1", "1:30:00", "190:20:30", "0x_1", "1__0", "2001-12-14t21:59:43.10-05:00",
	"2002-12-14", "2001-12-14 21:59:43.10 -5", "True", "TRUE", "False", "FALSE", "true", "false", "Off",
	"NULL", "Null", ".NaN", ".nan", "-.inf", "+.inf", ".Inf", "1e", "1.", ".5", "+.5", "1E1000", "0.", "-",
	"=", "1,000", "0b", "0x", "0o", "+0", "-00", "+00", "0_0", "1_", "_1", "1_0.5", "1.0_0", "0b1.1",
	"0177", "-017", "+017", "1e_3", "123_456_789", "0.1_1", "yes", "n", "N", "0b12", "0b3_", "00b1", "0_b1",
}

// Every string export writes, in every position a config string takes,
// passes validate: export's quoting covers whatever validate refuses plain.
func TestExportOutputPassesValidate(t *testing.T) {
	cfg := validate.Header("config", EngineVersion) + "\nowner: acme-org\nkind: org\n" +
		"backend: {bucket: b, endpoint: \"https://s3.example.test\", region: main, key_prefix: github/acme-org}\n"
	for _, s := range trickyStrings {
		doc := obj{}
		doc.set("description", s)
		doc.set("topics", []string{s})
		doc.set("labels", obj{{s, obj{{"color", "ededed"}, {"description", s}}}})
		doc.set("variables", obj{{"V", s}})
		dir := t.TempDir()
		for p, c := range map[string]string{"github-yaml.yaml": cfg, "repos/demo.yaml": string(render("repo", doc))} {
			full := filepath.Join(dir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: EngineVersion})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range probs {
			t.Errorf("%q: %s", s, p)
		}
	}
}
