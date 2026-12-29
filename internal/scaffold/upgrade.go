package scaffold

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

// legacyTemplates are the v0.2.6 templates of the files upgrade recognises,
// copied byte for byte from the v0.2.6 tag (docs/upgrading.md#v026-to-v030: one-time v0.2.6
// recognition), plus its README for the README patch.
//
//go:embed legacy/v0.2.6/*.tmpl
var legacyTemplates embed.FS

// legacyDir is the directory of legacyTemplates.
const legacyDir = "legacy/v0.2.6/"

// legacyActions is the v0.2.6 Actions map, frozen. Recognition normalises
// every step pin, so these values only have to render.
var legacyActions = map[string]string{
	"checkout":        "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
	"setup-go":        "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0",
	"setup-opentofu":  "opentofu/setup-opentofu@a1320f892987e89d278cc92dc5adc984fb93aca4 # v2.0.2",
	"upload-artifact": "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2",
}

// legacyOptions renders the v0.2.6 templates: InitOptions with the frozen
// step pins.
type legacyOptions struct{ InitOptions }

// Uses is the v0.2.6 pinned `uses:` value of action a.
func (o legacyOptions) Uses(a string) (string, error) {
	u, ok := legacyActions[a]
	if !ok {
		return "", fmt.Errorf("no v0.2.6 pinned action %q", a)
	}
	return u, nil
}

// legacyTemplate maps each managed file v0.2.6 wrote to its v0.2.6
// template. adopt.yml is new in v0.3.0.
var legacyTemplate = map[string]string{
	".github/workflows/github-as-code.yml":   "workflow-github-as-code.yml.tmpl",
	".github/workflows/rotate-state-key.yml": "workflow-rotate-state-key.yml.tmpl",
	".github/dependabot.yml":                 "dependabot.yml.tmpl",
}

// renderLegacy renders the v0.2.6 template name for o.
func renderLegacy(name string, o InitOptions) ([]byte, error) {
	t := template.New("").Option("missingkey=error")
	if strings.HasPrefix(name, workflowPrefix) {
		t = t.Delims("{%", "%}")
	}
	t, err := t.ParseFS(legacyTemplates, legacyDir+name)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.ExecuteTemplate(&b, name, legacyOptions{o}); err != nil {
		return nil, fmt.Errorf("render v0.2.6 %s: %w", name, err)
	}
	return b.Bytes(), nil
}

var (
	// runsOnRe is a runs-on line; group 2 is its value, empty when the value
	// is a block on the lines below.
	runsOnRe = regexp.MustCompile(`(?m)^([ \t]*runs-on:)[ \t]*(.*)$`)
	// stepPinRe is a step pin, `uses: <action>@<40 hex> # <tag>`.
	stepPinRe = regexp.MustCompile(`(?m)(uses: [^@\s]+)@[0-9a-f]{40} # \S+$`)
)

// normaliseV026 replaces what recognition tolerates (docs/upgrading.md#v026-to-v030): every
// runs-on value, and the SHA and tag comment of every step pin.
func normaliseV026(b []byte) []byte {
	b = runsOnRe.ReplaceAll(b, []byte("$1 <R>"))
	return stepPinRe.ReplaceAll(b, []byte("$1@<PIN>"))
}

// recognizeV026 reports whether got is the v0.2.6 render of the workflow
// template tmpl for o's scope, up to the value of its runs-on lines and its
// step pins. Which runner those lines name is runsOnLines' matter.
func recognizeV026(got []byte, tmpl string, o InitOptions) bool {
	want, err := renderLegacy(tmpl, o)
	return err == nil && bytes.Equal(normaliseV026(got), normaliseV026(want))
}

// runsOnLine is one runs-on line of a v0.2.6 workflow.
type runsOnLine struct {
	file  string // slash path in the config repo
	line  int    // 1-based
	value string // the text after `runs-on:`, trimmed
	// label is the runner the line names, or "" when it is not one label
	// ci.runner can hold: a list, a block, an expression, self-hosted.
	label string
}

// String is the line as the messages show it.
func (l runsOnLine) String() string {
	s := fmt.Sprintf("%s:%d: runs-on:", l.file, l.line)
	if l.value != "" {
		s += " " + l.value
	}
	if l.label == "" {
		s += " (not one runner label)"
	}
	return s
}

// runsOnLines lists the runs-on lines of workflow file b. A value is read as
// YAML, so a quoted label and one with a trailing comment are the label.
func runsOnLines(file string, b []byte) []runsOnLine {
	var out []runsOnLine
	for i, l := range strings.Split(string(b), "\n") {
		m := runsOnRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		rl := runsOnLine{file: file, line: i + 1, value: strings.TrimSpace(m[2])}
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(rl.value), &n); err == nil && n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
			if v := n.Content[0]; v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" && config.ValidRunner(v.Value) == nil {
				rl.label = v.Value
			}
		}
		out = append(out, rl)
	}
	return out
}

// UpgradeOptions configures Upgrade.
type UpgradeOptions struct {
	// Version is the engine release the callers pin and the headers name.
	Version string
	// ResolveSHA resolves the commit Version's tag points to; nil means
	// ResolveEngineSHA.
	ResolveSHA func(string) (string, error)
	// RunnerDefaulted says the config had no ci.runner before this upgrade
	// run: the one cfg carries is the default migrate has just written, not
	// the owner's choice, so the v0.2.6 workflows' runs-on replaces it.
	RunnerDefaulted bool
}

// UpgradeReport is what Upgrade did.
type UpgradeReport struct {
	// Written are the files Upgrade wrote (slash paths): managed files and,
	// when the runner moved into ci.runner, github-yaml.yaml.
	Written []string
	// Conflicts are managed files Upgrade left alone because they were
	// edited by hand; each has a <file>.new with the new render.
	Conflicts []string
	// Removed are managed files Upgrade deleted: this scope no longer
	// renders them (adopt.yml after repos.visibility became public) and
	// their render hash was intact.
	Removed []string
	// Stale are managed files this scope no longer renders that were edited
	// by hand: Upgrade left them in place, for the owner to delete.
	Stale []string
	// Runner is the ci.runner the callers carry.
	Runner string
	// Notes are lines for the owner about choices Upgrade made, such as an
	// explicit ci.runner that won over the v0.2.6 workflows' runs-on.
	Notes []string
	// ReadmePatch, when not nil, is a unified diff from the v0.2.6 README to
	// the new one, for a config repo Upgrade converted from v0.2.6.
	ReadmePatch []byte
}

// fileState is how Upgrade found a managed file.
type fileState int

const (
	stateMissing  fileState = iota // not there: written
	stateIntact                    // managed header with a matching hash: rewritten if it differs
	stateLegacy                    // a recognised v0.2.6 render: rewritten
	stateConflict                  // edited by hand: <file>.new
	// statePreCI is a file without the managed header that equals what init
	// wrote for this config repo before it had callers (an org config repo
	// before ci.runner): rewritten, and no README patch.
	statePreCI
)

// callerOptions is what upgrade renders the callers for: the config's
// owner, kind, state mode and scope at version. The callers' runner is
// cfg.Runner() for kind user (ubuntu-latest when ci.runner is absent) and
// ci.runner as written for kind org, where an absent one means no callers.
// ci.unsafe is carried as written (auto renders with.unsafe: auto), and so
// is ci.dependabot_apps.
func callerOptions(cfg config.Config, version string) InitOptions {
	o := InitOptions{
		Owner: cfg.Owner, Kind: cfg.Kind, State: cfg.StateMode(), Visibility: cfg.Scope(),
		EngineVersion: version, Runner: cfg.Runner(), Unsafe: cfg.CI.Unsafe, EngineUpdates: cfg.CI.EngineUpdates,
		DependabotApps: cfg.CI.DependabotApps,
	}
	if cfg.Kind == "org" {
		o.Runner = cfg.CI.Runner
	}
	return o
}

// upgradePlan is what Upgrade decided from the config repo as it is, before
// it writes anything.
type upgradePlan struct {
	opts      InitOptions          // what to render; Runner is the callers' runner
	paths     []string             // the managed files of this scope
	states    map[string]fileState // how each of paths was found
	sawLegacy bool                 // a managed path holds a file without the managed header
	notes     []string
	// remove and stale are managed files this scope does not render that
	// are there with the managed header: hash intact, and edited by hand.
	remove, stale []string
}

// planUpgrade reads the managed files of the config repo at dir and decides
// what Upgrade does with each, and which runner the callers carry. It
// writes nothing, and every refusal Upgrade can decide without the network
// is made here.
func planUpgrade(dir string, cfg config.Config, o UpgradeOptions) (upgradePlan, error) {
	pl := upgradePlan{states: map[string]fileState{}}
	pl.opts = callerOptions(cfg, o.Version)
	opts := pl.opts
	// What init wrote before this config repo had callers (an org config
	// repo before ci.runner); nil when it had callers either way.
	var preCI map[string][]byte
	pre := opts
	pre.Runner = ""
	// Before CI there was no caller to opt in from: init wrote the default
	// Dependabot policy, without the engine ignore, whatever ci.engine_updates
	// says now.
	pre.EngineUpdates = ""
	if !pre.Workflows() {
		var err error
		if preCI, err = render(pre); err != nil {
			return pl, fmt.Errorf("upgrade: %w", err)
		}
	}
	for _, f := range files {
		if !opts.managed(f.path) {
			continue
		}
		if writes(opts, f) {
			pl.paths = append(pl.paths, f.path)
			continue
		}
		// Not rendered in this scope (a notPublic file in scope public;
		// none ships since v0.5.0, when adopt.yml became public). One an
		// earlier render left behind goes; a file without the managed
		// header was never upgrade's.
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.path)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return pl, fmt.Errorf("upgrade: %w", err)
		}
		switch managed, intact := checkHeader(b); {
		case intact:
			pl.remove = append(pl.remove, f.path)
		case managed:
			pl.stale = append(pl.stale, f.path)
		}
	}
	var lines []runsOnLine // every runs-on line of the v0.2.6 workflows
	for _, p := range pl.paths {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if errors.Is(err, os.ErrNotExist) {
			pl.states[p] = stateMissing
			continue
		}
		if err != nil {
			return pl, fmt.Errorf("upgrade: %w", err)
		}
		managed, intact := checkHeader(b)
		want, pre := preCI[p]
		switch {
		case intact:
			pl.states[p] = stateIntact
		case managed:
			pl.states[p] = stateConflict
		case pre && bytes.Equal(b, want):
			pl.states[p] = statePreCI
		default:
			pl.sawLegacy = true
			pl.states[p] = stateConflict
			tmpl, ok := legacyTemplate[p]
			if !ok {
				break
			}
			if strings.HasPrefix(tmpl, workflowPrefix) {
				// A workflow edited beyond runs-on still says where CI ran.
				lines = append(lines, runsOnLines(p, b)...)
				if recognizeV026(b, tmpl, opts) {
					pl.states[p] = stateLegacy
				}
				break
			}
			if want, err := renderLegacy(tmpl, opts); err == nil && bytes.Equal(b, want) {
				pl.states[p] = stateLegacy
			}
		}
	}

	// Where the v0.2.6 workflows ran becomes ci.runner only when the owner
	// has not set one: an explicit ci.runner wins over the workflows it
	// replaces, with a note for each value it does not carry over.
	explicit := cfg.CI.Runner != "" && !o.RunnerDefaulted
	seeded := false
	switch {
	case len(lines) == 0:
	case explicit:
		pl.notes = append(pl.notes, runnerNotes(cfg.CI.Runner, lines)...)
	default:
		// Nothing to choose from but the workflows: they must name one
		// runner. A guess here would end up in every caller (and in the
		// <file>.new of a conflict), moving CI without a word.
		for _, l := range lines {
			if l.label == "" || l.label != lines[0].label {
				return pl, disagreeingRunsOn(lines)
			}
		}
		pl.opts.Runner, seeded = lines[0].label, true
	}
	var legacy []string
	for _, l := range lines {
		if !slices.Contains(legacy, l.file) {
			legacy = append(legacy, l.file)
		}
	}
	legacyFiles := strings.Join(legacy, ", ")

	// The runner the callers will carry must be one validate accepts for
	// this scope, wherever it comes from.
	c := cfg
	c.CI.Runner = pl.opts.Runner
	if probs := validate.CIProblems(c); len(probs) > 0 {
		if seeded {
			return pl, fmt.Errorf("upgrade: the v0.2.6 workflows (%s) run on %s, which cannot become ci.runner: %s; nothing was written. "+
				"Either change every runs-on in them to a GitHub-hosted label, or set ci.runner to one in %s (it then wins over runs-on), and run upgrade again",
				legacyFiles, pl.opts.Runner, probs[0].Message, config.FileName)
		}
		return pl, fmt.Errorf("upgrade: %s: %s; nothing was written. Set ci.runner to a GitHub-hosted label and run upgrade again", config.FileName, probs[0].Message)
	}
	return pl, nil
}

// disagreeingRunsOn is the refusal for v0.2.6 workflows that do not name
// one runner while the config has no ci.runner to use instead.
func disagreeingRunsOn(lines []runsOnLine) error {
	var b strings.Builder
	b.WriteString("upgrade: the v0.2.6 workflows do not run on one runner, so ci.runner cannot be taken from them:\n")
	for _, l := range lines {
		b.WriteString("  " + l.String() + "\n")
	}
	fmt.Fprintf(&b, "nothing was written. Either make every runs-on above the same single runner label, or set ci.runner in %s (it then wins over runs-on), and run upgrade again", config.FileName)
	return errors.New(b.String())
}

// runnerNotes says, for each runs-on value of the v0.2.6 workflows that is
// not the explicit ci.runner, that it is not carried over, and where it was.
func runnerNotes(runner string, lines []runsOnLine) []string {
	var values []string
	where := map[string][]string{}
	for _, l := range lines {
		if l.label == runner {
			continue
		}
		v := l.label
		if v == "" {
			if v = l.value; v == "" {
				v = "(a block)"
			}
		}
		if _, ok := where[v]; !ok {
			values = append(values, v)
		}
		if !slices.Contains(where[v], l.file) {
			where[v] = append(where[v], l.file)
		}
	}
	var notes []string
	for _, v := range values {
		notes = append(notes, fmt.Sprintf("ci.runner %s in %s is used; runs-on %s of the v0.2.6 workflows (%s) is not carried over",
			runner, config.FileName, v, strings.Join(where[v], ", ")))
	}
	return notes
}

// CheckUpgrade makes every refusal Upgrade can decide from the config repo
// at dir alone, and writes nothing: the command runs it before migrate
// rewrites the config files, so a refused upgrade leaves the repo as it
// was. cfg is the config before migrate.
func CheckUpgrade(dir string, cfg config.Config, o UpgradeOptions) error {
	if !callerOptions(cfg, o.Version).Workflows() {
		return nil
	}
	_, err := planUpgrade(dir, cfg, o)
	return err
}

// Upgrade re-renders the managed files of the config repo at dir for
// o.Version (docs/upgrading.md#v026-to-v030). A file whose render hash matches, a recognised
// v0.2.6 render and a missing file are (re)written; anything else is a hand
// edit and gets <file>.new instead, never an overwrite. v0.2.6 workflows
// that ran on one runs-on value move it into ci.runner, unless the owner
// set ci.runner before this upgrade: that value wins, with a note. A
// managed file the scope no longer renders is removed, or left and reported
// when it was edited by hand. A config repo without callers (org without
// ci.runner, any S3) is left alone. An org config repo that sets ci.runner
// gets its caller, and the dependabot.yml init wrote before CI is taken
// over.
func Upgrade(dir string, cfg config.Config, o UpgradeOptions) (UpgradeReport, error) {
	var rep UpgradeReport
	if !callerOptions(cfg, o.Version).Workflows() {
		return rep, nil
	}
	pl, err := planUpgrade(dir, cfg, o)
	if err != nil {
		return rep, err
	}
	opts, paths, states := pl.opts, pl.paths, pl.states
	rep.Runner, rep.Notes = opts.Runner, pl.notes

	// ci.runner is written first, before the pin is resolved: if the
	// resolver fails, the rerun finds the workflows' runner in the config
	// and does not take migrate's default for the owner's choice.
	if opts.Runner != cfg.Runner() {
		if err := setCIRunner(dir, opts.Runner); err != nil {
			return rep, err
		}
		rep.Written = append(rep.Written, config.FileName)
	}

	resolve := o.ResolveSHA
	if resolve == nil {
		resolve = ResolveEngineSHA
	}
	sha, err := resolve(o.Version)
	if err != nil {
		return rep, fmt.Errorf("upgrade: %w", err)
	}
	opts.EngineSHA = sha
	rendered, err := render(opts)
	if err != nil {
		return rep, fmt.Errorf("upgrade: %w", err)
	}

	for _, p := range paths {
		full := filepath.Join(dir, filepath.FromSlash(p))
		want := rendered[p]
		switch states[p] {
		case stateIntact:
			if got, err := os.ReadFile(full); err == nil && bytes.Equal(got, want) {
				continue
			}
			fallthrough
		case stateMissing, stateLegacy, statePreCI:
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return rep, err
			}
			if err := os.WriteFile(full, want, 0o644); err != nil {
				return rep, err
			}
			rep.Written = append(rep.Written, p)
		case stateConflict:
			if err := os.WriteFile(full+".new", want, 0o644); err != nil {
				return rep, err
			}
			rep.Conflicts = append(rep.Conflicts, p)
		}
	}

	for _, p := range pl.remove {
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			return rep, fmt.Errorf("upgrade: %w", err)
		}
		rep.Removed = append(rep.Removed, p)
	}
	rep.Stale = pl.stale
	if opts.Kind == "org" && states[".github/workflows/github-as-code.yml"] == stateMissing {
		rep.Notes = append(rep.Notes, "README.md is not managed and still describes this config repo without CI; see the engine's docs/ci.md for the org CI section")
	}

	if pl.sawLegacy {
		if rep.ReadmePatch, err = readmePatch(dir, opts, rendered["README.md"]); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// readmePatch is the diff from the v0.2.6 README render to want, or nil
// when README.md is absent or already equals want. README.md is not
// managed, so upgrade hands it back as a patch rather than writing it.
func readmePatch(dir string, o InitOptions, want []byte) ([]byte, error) {
	cur, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if errors.Is(err, os.ErrNotExist) || (err == nil && bytes.Equal(cur, want)) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("upgrade: %w", err)
	}
	old, err := renderLegacy("README.md.tmpl", o)
	if err != nil {
		return nil, fmt.Errorf("upgrade: %w", err)
	}
	if bytes.Equal(old, want) {
		return nil, nil
	}
	tmp, err := os.MkdirTemp("", "github-yaml-readme-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	a, b := filepath.Join(tmp, "old"), filepath.Join(tmp, "new")
	if err := os.WriteFile(a, old, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(b, want, 0o644); err != nil {
		return nil, err
	}
	out, err := exec.Command("diff", "-u", "-L", "a/README.md", "-L", "b/README.md", a, b).Output()
	// diff exits 1 when the files differ: that is the answer, not an error.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("upgrade: README patch: diff: %w", err)
	}
	return nil, nil
}

// setCIRunner sets ci.runner in dir's github-yaml.yaml, adding the ci block
// when it is absent or null. It edits the YAML node tree, so comments (the $schema
// header among them) stay.
func setCIRunner(dir, runner string) error {
	path := filepath.Join(dir, config.FileName)
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("upgrade: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("upgrade: %s: %w", config.FileName, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("upgrade: %s: top level is not a mapping", config.FileName)
	}
	str := func(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v} }
	// The runner as init writes it: quoted when a plain scalar would not
	// read back as the label (RunnerYAML).
	label := func() *yaml.Node {
		n := str(runner)
		if quoteRunner(runner) {
			n.Style = yaml.DoubleQuotedStyle
		}
		return n
	}
	root := doc.Content[0]
	ci := mappingValue(root, "ci")
	block := func() *yaml.Node {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
			str("runner"), label(),
			str("watch"), {Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle},
		}}
	}
	switch {
	case ci == nil:
		root.Content = append(root.Content, str("ci"), block())
	case ci.Kind == yaml.ScalarNode && ci.ShortTag() == "!!null":
		// A bare `ci:` is an empty block to config.Load: fill it in place.
		n := block()
		n.HeadComment, n.LineComment, n.FootComment = ci.HeadComment, ci.LineComment, ci.FootComment
		*ci = *n
	case ci.Kind != yaml.MappingNode:
		return fmt.Errorf("upgrade: %s: ci is not a mapping", config.FileName)
	default:
		if r := mappingValue(ci, "runner"); r != nil {
			n := label()
			n.LineComment, n.HeadComment, n.FootComment = r.LineComment, r.HeadComment, r.FootComment
			*r = *n
		} else {
			ci.Content = append(ci.Content, str("runner"), label())
		}
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("upgrade: %s: %w", config.FileName, err)
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, out.Bytes(), 0o644)
}

// mappingValue returns the value node of key in mapping m, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
