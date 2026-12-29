package scaffold

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

// The engine updater (docs/ci.md#engine-updates): ci.engine_updates
// updatecli renders the caller updaterCaller and the engine ignore in
// dependabotFile. EngineUpdateProblems keeps the two in step with the
// config; ResolveEngineRelease and VerifyEngineUpdate are what the
// reusable workflow ghyaml-updatecli.yml runs.
const (
	updaterCaller  = ".github/workflows/updatecli-engine.yml"
	updaterEngine  = "ghyaml-updatecli.yml"
	dependabotFile = ".github/dependabot.yml"
)

// stableRe is a stable release: vMAJOR.MINOR.PATCH with no suffix. The
// updater moves a config repo only to one of these.
var stableRe = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// sumRe is a go.sum hash.
var sumRe = regexp.MustCompile(`^h1:[A-Za-z0-9+/]{43}=$`)

// enginePath is the engine's Go module path.
func enginePath() string { return InitOptions{}.EnginePath() }

// ignoresEngine reads a .github/dependabot.yml and reports whether a gomod
// update of the root directory ignores the engine module by its exact name,
// for every version: an entry narrowed by versions or update-types still
// lets Dependabot bump the engine. ok is false when b is not YAML of the
// expected shape.
func ignoresEngine(b []byte) (ignored, ok bool) {
	var doc struct {
		Updates []struct {
			Ecosystem string `yaml:"package-ecosystem"`
			Directory string `yaml:"directory"`
			Ignore    []map[string]any
		}
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return false, false
	}
	for _, u := range doc.Updates {
		if u.Ecosystem != "gomod" || (u.Directory != "/" && u.Directory != "") {
			continue
		}
		for _, ig := range u.Ignore {
			if ig["dependency-name"] == enginePath() && len(ig) == 1 {
				return true, true
			}
		}
	}
	return false, true
}

// callsUpdater reports whether workflow file b has a job that calls the
// engine's updater workflow.
func callsUpdater(b []byte) bool {
	var doc struct {
		Jobs map[string]struct{ Uses string }
	}
	if yaml.Unmarshal(b, &doc) != nil {
		return false
	}
	prefix := strings.TrimPrefix(enginePath(), "github.com/") + "/.github/workflows/" + updaterEngine + "@"
	for _, j := range doc.Jobs {
		if strings.HasPrefix(j.Uses, prefix) {
			return true
		}
	}
	return false
}

// EngineUpdateProblems reports where the generated files of the config repo
// at dir disagree with ci.engine_updates. Opted in, the managed updater
// caller must be there, intact, and Dependabot must ignore exactly the
// engine; otherwise no working updater caller may be left and Dependabot
// must not ignore the engine, or nothing would update it. A config repo
// without callers has neither file managed and is not checked. The files
// are read as YAML, never matched as text.
func EngineUpdateProblems(dir string, cfg config.Config) []validate.Problem {
	if !callerOptions(cfg, "").Workflows() {
		return nil
	}
	optIn := cfg.CI.EngineUpdates == config.EngineUpdatesUpdatecli
	const fix = "; run `go tool github-yaml upgrade`"
	var probs []validate.Problem
	add := func(file, msg string) {
		probs = append(probs, validate.Problem{File: file, Message: msg})
	}
	caller, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(updaterCaller)))
	switch {
	case errors.Is(err, os.ErrNotExist):
		if optIn {
			add(config.FileName, "ci.engine_updates is updatecli but "+updaterCaller+" is missing"+fix)
		}
	case err != nil:
		add(updaterCaller, err.Error())
	case optIn:
		if _, intact := checkHeader(caller); !intact {
			add(updaterCaller, "ci.engine_updates is updatecli but this file is not the engine's intact render (no managed header, or a hand edit); move it aside and run `go tool github-yaml upgrade`")
		} else if !callsUpdater(caller) {
			add(updaterCaller, "no job calls the engine's "+updaterEngine+fix)
		}
	default:
		if managed, _ := checkHeader(caller); managed || callsUpdater(caller) {
			add(updaterCaller, "ci.engine_updates is not updatecli but the updater caller is still there"+fix+" (a hand-edited one is left for you to delete)")
		}
	}
	dep, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(dependabotFile)))
	if err != nil {
		if optIn && errors.Is(err, os.ErrNotExist) {
			add(config.FileName, "ci.engine_updates is updatecli but "+dependabotFile+" is missing"+fix)
		}
		return probs
	}
	ignored, ok := ignoresEngine(dep)
	switch {
	case !ok:
		add(dependabotFile, "not readable as a Dependabot configuration")
	case optIn && !ignored:
		add(dependabotFile, "ci.engine_updates is updatecli but the gomod update does not ignore "+enginePath()+" (by exact dependency-name, with no versions or update-types), so Dependabot would bump the engine without its callers"+fix)
	case !optIn && ignored:
		add(dependabotFile, "the gomod update ignores "+enginePath()+" but ci.engine_updates is not updatecli, so nothing updates the engine"+fix)
	}
	return probs
}

// EngineRelease is one engine release as the updater resolves it, once:
// every later step of a run uses these values and never asks again.
type EngineRelease struct {
	Version  string // vX.Y.Z, stable
	Commit   string // the commit the tag points to (the callers' pin)
	Sum      string // the module's go.sum hash, h1:…
	GoModSum string // the hash of its go.mod, h1:…
}

// ResolveEngineRelease resolves the stable release version: its commit as
// ResolveEngineSHA finds it (refused when the Go proxy and git ls-remote
// disagree),
// and its module hashes from go mod download, which checks them against
// the checksum database.
func ResolveEngineRelease(version string) (EngineRelease, error) {
	dir, err := os.MkdirTemp("", "github-yaml-resolve-")
	if err != nil {
		return EngineRelease{}, err
	}
	defer os.RemoveAll(dir)
	return resolveRelease(runIn(dir), version)
}

// resolveRelease is ResolveEngineRelease with the commands run by run.
func resolveRelease(run func(name string, args ...string) ([]byte, error), version string) (EngineRelease, error) {
	if !stableRe.MatchString(version) {
		return EngineRelease{}, fmt.Errorf("resolve engine release: %q is not a stable vX.Y.Z release", version)
	}
	rel := EngineRelease{Version: version}
	out, err := run("go", "mod", "download", "-json", enginePath()+"@"+version)
	var info struct{ Error, Version, Sum, GoModSum string }
	if jerr := json.Unmarshal(out, &info); jerr != nil && err == nil {
		return rel, errors.New("resolve engine release: go mod download: unreadable answer")
	}
	switch {
	case info.Error != "":
		return rel, fmt.Errorf("resolve engine release: go mod download: %s", info.Error)
	case err != nil:
		return rel, fmt.Errorf("resolve engine release: %w", err)
	case info.Version != version:
		return rel, fmt.Errorf("resolve engine release: go mod download answered %q for %s", info.Version, version)
	case !sumRe.MatchString(info.Sum) || !sumRe.MatchString(info.GoModSum):
		return rel, fmt.Errorf("resolve engine release: go mod download gave no module hashes for %s", version)
	}
	rel.Sum, rel.GoModSum = info.Sum, info.GoModSum
	if rel.Commit, err = resolveSHA(run, version); err != nil {
		return rel, err
	}
	return rel, nil
}

// updatePathRes are the files an engine upgrade may change besides go.mod,
// go.sum and the managed files: the config files validate locates
// (internal/validate locate), which carry the $schema headers and take the
// migrations.
var updatePathRes = []*regexp.Regexp{
	regexp.MustCompile(`^(github-yaml|defaults|dependabot-policy)\.yaml$`),
	regexp.MustCompile(`^(repos|dependabot)/[A-Za-z0-9._-]+\.yaml$`),
	regexp.MustCompile(`^org/(org|members|teams|runner-groups|custom-properties|rulesets)\.yaml$`),
}

// updatePath reports whether an engine upgrade may change the file p.
func updatePath(p string) (ok, configFile bool) {
	if p == "go.mod" || p == "go.sum" || slices.Contains(managedFiles, p) {
		return true, false
	}
	for _, re := range updatePathRes {
		if re.MatchString(p) {
			return true, true
		}
	}
	return false, false
}

// stagedChange is one entry of git diff --cached --raw.
type stagedChange struct {
	mode string // the new mode; 000000 for a deletion
	path string
}

// stagedChanges lists what the index of the work tree at dir changes
// against HEAD.
func stagedChanges(dir string) ([]stagedChange, error) {
	cmd := exec.Command("git", "-C", dir, "diff", "--cached", "--raw", "-z", "--no-renames", "--no-abbrev", "HEAD", "--")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --cached: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var changes []stagedChange
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		// ":<old mode> <new mode> <old sha> <new sha> <status>", then the path.
		meta := strings.Fields(fields[i])
		if len(meta) != 5 || !strings.HasPrefix(meta[0], ":") {
			return nil, fmt.Errorf("git diff --cached: unexpected entry %q", fields[i])
		}
		changes = append(changes, stagedChange{mode: meta[1], path: fields[i+1]})
	}
	return changes, nil
}

// VerifyEngineUpdate checks the engine upgrade staged in the git work tree
// at dir, without running anything from it: the publishing job of the
// updater runs it from the engine release the default branch pins, on a
// patch another job generated. The staged change must be an upgrade to
// exactly rel and nothing else:
//
//   - it changes only go.mod, go.sum, the managed files and the config
//     files, each a regular file (no symlink, no executable, no .new);
//   - nothing but a config file is deleted;
//   - go.mod requires the engine at rel.Version, keeps it as a tool, does
//     not replace it and has no replace HEAD does not have, and go.sum
//     holds rel's two hashes;
//   - a caller HEAD already has keeps its on: unchanged;
//   - every managed file there is carries an intact managed header for
//     rel.Version, and every uses: of a caller is an engine workflow pinned
//     to rel.Commit;
//   - every changed config file names rel.Version in its $schema header;
//   - the config still opts in, with the updater caller and the engine
//     ignore in place.
//
// It returns every finding; none means the change may be published.
func VerifyEngineUpdate(dir string, rel EngineRelease) ([]string, error) {
	if !stableRe.MatchString(rel.Version) || !shaRe.MatchString(rel.Commit) || !sumRe.MatchString(rel.Sum) || !sumRe.MatchString(rel.GoModSum) {
		return nil, errors.New("verify engine update: the release needs a stable version, a commit SHA and two h1: hashes")
	}
	changes, err := stagedChanges(dir)
	if err != nil {
		return nil, err
	}
	var finds []string
	bad := func(format string, args ...any) { finds = append(finds, fmt.Sprintf(format, args...)) }
	read := func(p string) ([]byte, bool) {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if fi, err := os.Lstat(full); err != nil || !fi.Mode().IsRegular() {
			return nil, false
		}
		b, err := os.ReadFile(full)
		return b, err == nil
	}

	gomod := false
	for _, c := range changes {
		ok, cfgFile := updatePath(c.path)
		switch {
		case !ok:
			bad("%s: an engine upgrade does not change this file", c.path)
			continue
		case c.mode == "000000":
			// A migration may move a config file away. Nothing else goes:
			// a patch without a caller would merge plan and apply away.
			if !cfgFile {
				bad("%s: deleted; an engine upgrade keeps go.mod, go.sum and the managed files", c.path)
			}
			continue
		case c.mode != "100644":
			bad("%s: mode %s, want a regular file (100644)", c.path, c.mode)
			continue
		}
		gomod = gomod || c.path == "go.mod"
		if !cfgFile {
			continue
		}
		b, _ := read(c.path)
		line, _, _ := strings.Cut(string(b), "\n")
		if v, _, ok := validate.ParseHeader(line); !ok || v != rel.Version {
			bad("%s: line 1 is not the $schema header of %s", c.path, rel.Version)
		}
	}
	if !gomod {
		bad("go.mod: not changed, so this is not an engine upgrade")
	}

	// go.mod and go.sum, read as data: go mod edit only parses.
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local")
	var mod struct {
		Require []struct{ Path, Version string }
		Replace []modReplace
		Tool    []struct{ Path string }
	}
	if out, err := cmd.Output(); err != nil || json.Unmarshal(out, &mod) != nil {
		bad("go.mod: not readable (go mod edit -json)")
	} else {
		var got []string
		for _, r := range mod.Require {
			if r.Path == enginePath() {
				got = append(got, r.Version)
			}
		}
		if !slices.Equal(got, []string{rel.Version}) {
			bad("go.mod: requires the engine at %v, want %s", got, rel.Version)
		}
		// A replace the default branch does not have would run another
		// module's code in the first plan of the upgrade.
		before := headReplaces(dir)
		for _, r := range mod.Replace {
			switch {
			case r.Old.Path == enginePath():
				bad("go.mod: replaces the engine module")
			case !slices.Contains(before, r):
				bad("go.mod: a replace of %s that the default branch does not have", r.Old.Path)
			}
		}
		if !slices.ContainsFunc(mod.Tool, func(t struct{ Path string }) bool { return t.Path == ToolPackage }) {
			bad("go.mod: %s is not a tool", ToolPackage)
		}
	}
	sum, _ := read("go.sum")
	for _, want := range []string{
		enginePath() + " " + rel.Version + " " + rel.Sum,
		enginePath() + " " + rel.Version + "/go.mod " + rel.GoModSum,
	} {
		if !slices.Contains(strings.Split(string(sum), "\n"), want) {
			bad("go.sum: no line %q, so go.mod does not pin the release that was resolved", want)
		}
	}

	// The managed files, whether this upgrade changed them or not: a caller
	// left at another release would fail every job's engine-version check.
	callers := 0
	for _, p := range managedFiles {
		b, ok := read(p)
		if !ok {
			if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
				bad("%s: not a regular file", p)
			}
			continue
		}
		line, _, _ := strings.Cut(string(b), "\n")
		m := headerRe.FindStringSubmatch(line)
		if _, intact := checkHeader(b); !intact || m == nil || m[1] != rel.Version {
			bad("%s: no intact managed header of %s (a hand-edited managed file is upgraded by hand)", p, rel.Version)
			continue
		}
		if !strings.HasPrefix(p, ".github/workflows/") {
			continue
		}
		callers++
		for _, f := range callerFindings(b, rel) {
			bad("%s: %s", p, f)
		}
		// The triggers decide which pushes and pull requests run the
		// branch's code with the repository's secrets, before any review.
		if old, err := headFile(dir, p); err == nil && !sameTriggers(old, b) {
			bad("%s: on: differs from the default branch's (an upgrade that changes a caller's triggers is done by hand)", p)
		}
	}
	if callers == 0 {
		bad("no managed caller under .github/workflows/")
	}

	// The opt-in, read leniently: this engine may be older than the config
	// it checks, so config.Load could refuse a key it does not know yet.
	var cfg struct {
		CI struct {
			EngineUpdates string `yaml:"engine_updates"`
		}
	}
	if b, ok := read(config.FileName); !ok || yaml.Unmarshal(b, &cfg) != nil {
		bad("%s: not readable", config.FileName)
	} else if cfg.CI.EngineUpdates != config.EngineUpdatesUpdatecli {
		bad("%s: ci.engine_updates is %q after the upgrade, want %s", config.FileName, cfg.CI.EngineUpdates, config.EngineUpdatesUpdatecli)
	}
	if b, ok := read(updaterCaller); !ok || !callsUpdater(b) {
		bad("%s: missing, or it does not call the engine's %s", updaterCaller, updaterEngine)
	}
	if b, ok := read(dependabotFile); !ok {
		bad("%s: missing", dependabotFile)
	} else if ignored, _ := ignoresEngine(b); !ignored {
		bad("%s: the gomod update does not ignore %s", dependabotFile, enginePath())
	}
	return finds, nil
}

// modReplace is one replace directive of go mod edit -json.
type modReplace struct {
	Old, New struct{ Path, Version string }
}

// headFile is path as HEAD has it; an error when HEAD has no such file.
func headFile(dir, path string) ([]byte, error) {
	return exec.Command("git", "-C", dir, "show", "HEAD:"+path).Output()
}

// headReplaces are the replace directives of HEAD's go.mod, parsed by go
// mod edit from a copy outside the work tree. None when it cannot be read:
// every replace of the staged go.mod is then a new one.
func headReplaces(dir string) []modReplace {
	b, err := headFile(dir, "go.mod")
	if err != nil {
		return nil
	}
	tmp, err := os.MkdirTemp("", "ghyaml-gomod-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(tmp)
	f := filepath.Join(tmp, "go.mod")
	if os.WriteFile(f, b, 0o600) != nil {
		return nil
	}
	cmd := exec.Command("go", "mod", "edit", "-json", f)
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local")
	var mod struct{ Replace []modReplace }
	if out, err := cmd.Output(); err != nil || json.Unmarshal(out, &mod) != nil {
		return nil
	}
	return mod.Replace
}

// sameTriggers reports whether two workflows have the same on:, compared as
// YAML values, so that formatting and comments do not count.
func sameTriggers(a, b []byte) bool {
	on := func(src []byte) (any, bool) {
		var doc yaml.Node
		if yaml.Unmarshal(src, &doc) != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
			return nil, false
		}
		n := mappingValue(doc.Content[0], "on")
		if n == nil {
			return nil, false
		}
		var v any
		return v, n.Decode(&v) == nil
	}
	va, oka := on(a)
	vb, okb := on(b)
	return oka && okb && reflect.DeepEqual(va, vb)
}

// callerJobKeys are the keys a job of a caller may have: it calls an engine
// workflow and runs nothing itself.
var callerJobKeys = []string{"name", "needs", "if", "permissions", "concurrency", "uses", "with", "secrets"}

// callerFindings checks a caller workflow as YAML, since a hash only says
// who stamped the file: every job calls an engine workflow pinned to
// rel.Commit with the "# <version>" comment and has no steps of its own,
// uses: appears nowhere else, the file has no anchors or aliases to hide
// one behind, and it is not triggered with the base repository's secrets
// by a pull request (pull_request_target, workflow_run).
func callerFindings(b []byte, rel EngineRelease) []string {
	var finds []string
	bad := func(format string, args ...any) { finds = append(finds, fmt.Sprintf(format, args...)) }
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return []string{"not a YAML mapping"}
	}
	root := doc.Content[0]
	usesRe := regexp.MustCompile(`^` + regexp.QuoteMeta(strings.TrimPrefix(enginePath(), "github.com/")+"/.github/workflows/") +
		`ghyaml-[a-z-]+\.yml@` + rel.Commit + `$`)
	uses := 0
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.AliasNode || n.Anchor != "" {
			bad("line %d: an anchor or alias", n.Line)
			return
		}
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "uses" {
					uses++
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(root)
	// `on` is the string "on" to yaml.v3 (a YAML 1.1 reader would say true).
	if on := mappingValue(root, "on"); on == nil {
		bad("no on:")
	} else {
		var events []string
		switch on.Kind {
		case yaml.ScalarNode:
			events = []string{on.Value}
		case yaml.SequenceNode:
			for _, e := range on.Content {
				events = append(events, e.Value)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(on.Content); i += 2 {
				events = append(events, on.Content[i].Value)
			}
		}
		for _, e := range events {
			if e == "pull_request_target" || e == "workflow_run" {
				bad("triggered by %s", e)
			}
		}
	}
	jobs := mappingValue(root, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode || len(jobs.Content) == 0 {
		return append(finds, "calls no engine workflow")
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		name, job := jobs.Content[i].Value, jobs.Content[i+1]
		if job.Kind != yaml.MappingNode {
			bad("job %s is not a mapping", name)
			continue
		}
		for k := 0; k+1 < len(job.Content); k += 2 {
			if key := job.Content[k].Value; !slices.Contains(callerJobKeys, key) {
				bad("job %s has %s: a caller only calls an engine workflow", name, key)
			}
		}
		u := mappingValue(job, "uses")
		switch {
		case u == nil:
			bad("job %s calls no engine workflow", name)
		case u.Kind != yaml.ScalarNode || !usesRe.MatchString(u.Value) || u.LineComment != "# "+rel.Version:
			bad("job %s: uses: %s %s is not an engine workflow pinned to %s # %s", name, u.Value, u.LineComment, rel.Commit, rel.Version)
		}
	}
	if uses != len(jobs.Content)/2 {
		bad("%d uses: keys for %d jobs: one is not a job's", uses, len(jobs.Content)/2)
	}
	return finds
}
