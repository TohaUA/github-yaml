package docfacts

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// modulesRead returns the file at path (relative to this package) as text.
func modulesRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// modulesDirs returns every terraform/modules/<name>/ directory.
func modulesDirs(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join("..", "..", "terraform", "modules", "*"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			out = append(out, d)
		}
	}
	if len(out) < 2 {
		t.Fatalf("found %d module directories, want at least 2 (organization, repository)", len(out))
	}
	return out
}

var modulesRequiredVersionRe = regexp.MustCompile(`(?m)^\s*required_version\s*=\s*"([^"]+)"`)

// modulesCIEnv returns the env the ci.yml terraform job sets, as KEY=value.
func modulesCIEnv(t *testing.T) []string {
	t.Helper()
	ci := modulesRead(t, filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	i := strings.Index(ci, "\n  terraform:\n")
	if i < 0 {
		t.Fatal("ci.yml has no terraform job")
	}
	job := ci[i+1:]
	j := strings.Index(job, "\n    env:\n")
	k := strings.Index(job, "\n    steps:\n")
	if j < 0 || k < 0 || j > k {
		t.Fatal("ci.yml terraform job has no env block before steps")
	}
	kv := regexp.MustCompile(`^\s{6}([A-Z_]+):\s*"?([^"\s]+)"?\s*$`)
	var env []string
	for _, line := range strings.Split(job[j+len("\n    env:\n"):k], "\n") {
		if m := kv.FindStringSubmatch(line); m != nil {
			env = append(env, m[1]+"="+m[2])
		}
	}
	if len(env) == 0 {
		t.Fatal("ci.yml terraform job env block has no KEY: value lines")
	}
	return env
}

// TestModulesReadmeToolAndVersion: each module README names the
// required_version of its versions.tf, says OpenTofu at the pinned
// .opentofu-version and `tofu test`, gives the env the CI terraform job sets,
// and no longer tells the reader to use Terraform.
func TestModulesReadmeToolAndVersion(t *testing.T) {
	tofuVer := strings.TrimSpace(modulesRead(t, filepath.Join("..", "..", ".opentofu-version")))
	env := modulesCIEnv(t)
	for _, dir := range modulesDirs(t) {
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			m := modulesRequiredVersionRe.FindStringSubmatch(modulesRead(t, filepath.Join(dir, "versions.tf")))
			if m == nil {
				t.Fatal("versions.tf has no required_version")
			}
			readme := modulesRead(t, filepath.Join(dir, "README.md"))
			if want := "OpenTofu `" + m[1] + "`"; !strings.Contains(readme, want) {
				t.Errorf("README does not state %q (versions.tf required_version)", want)
			}
			for _, want := range []string{"tofu test", tofuVer, ".opentofu-version"} {
				if !strings.Contains(readme, want) {
					t.Errorf("README does not mention %q", want)
				}
			}
			for _, kv := range env {
				if !strings.Contains(readme, kv) {
					t.Errorf("README does not give the CI env %s", kv)
				}
			}
			for _, bad := range []string{"terraform test", "terraform init", "Terraform `>=", "Terraform >="} {
				if strings.Contains(readme, bad) {
					t.Errorf("README still says %q", bad)
				}
			}
		})
	}
}
