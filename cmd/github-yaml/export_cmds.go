package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/export"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
	"github.com/TohaUA/github-yaml/internal/migrate"
	"github.com/TohaUA/github-yaml/internal/repofile"
	"github.com/TohaUA/github-yaml/internal/runner"
	"github.com/TohaUA/github-yaml/internal/scaffold"
	"github.com/TohaUA/github-yaml/internal/statestore"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

func writeFiles(dir string, files map[string][]byte, stdout io.Writer) error {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		full := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, files[n], 0o644); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "wrote", n)
	}
	return nil
}

// cmdExport writes live GitHub state as YAML (import IDs are resolved by
// plan, never written). It only reads GitHub (REST GET, read-only GraphQL),
// with the token from GH_TOKEN (the Taskfile passes the operator's `gh auth
// token`) or GITHUB_TOKEN.
//
// Targets: --repo R and --org overwrite their files. A full export (no
// target) refuses to overwrite an existing repos/*.yaml unless --overwrite is
// given (it lists every such file and writes nothing); --missing writes only
// repos that have no file. Every export writes unsupported.txt (sorted
// `<stack>: <entry>`): a full export replaces every repos/ line, --repo,
// --org and --missing only their stacks' lines.
//
// Checks (nothing written): --check renders every committed repos/*.yaml
// (and, for an org, org/*.yaml) plus unsupported.txt and byte-compares them
// with the committed files (`differs: <path>` / `missing: <path>`, exit 1);
// it holds only between an adoption apply and the first edit.
//
// Scope (repos.visibility): a full export and --missing list only the
// repositories in scope (listRepos); an explicit --repo outside it is
// refused. unsupported.txt is wherever runner.UnsupportedPath puts it: in
// scope public, the state repository checkout (.state/<path>/), opened
// first, never the config repo; there every export that writes it commits
// and pushes it to the state repository before it exits
// (runner.PushBaseline), or with --no-push only commits it.
// --no-push (scope public; a no-op elsewhere) commits the baseline in the
// state clone without pushing it (runner.CommitBaseline), for a run that may
// not push the state repository yet; github-yaml state push --baseline-only
// pushes it. It is refused where export writes no baseline (--check,
// --check-unsupported without --update).
// --check-unsupported compares only the unsupported list with unsupported.txt
// (`+ <line>` / `- <line>`, exit 1), a day-2 gate; a baseline line for a
// stack with no file in the config repo is `orphaned: <line>` instead (exit
// 1). With --update it rewrites unsupported.txt instead and touches no other
// file.
//
// Output (--log, runner.LogMode: summary is forced in a public-scope config
// repo when CI=true): full prints every unsupported item and error as it is.
// Summary prints no attribute value: per stack a count of unsupported items,
// for --check-unsupported counts of added and removed lines and of keys not
// compared, each error as one line (exporter.errText: a GitHub API error
// is only its HTTP status), and ghapi's wait and retry lines name a request
// only by method and owner/repository (exporter.clientOpts). `wrote <path>` and
// the empty-repository text (export.EmptyRepository) are the same in both.
func cmdExport(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("export", stderr)
	repo := fl.String("repo", "", "export one repository: repos/R.yaml")
	org := fl.Bool("org", false, "export the organization: org/*.yaml")
	admins := fl.String("protected-admins", "", "with --org: comma-separated admin logins that may never be removed or demoted (default: protected_admins of org/org.yaml)")
	missing := fl.Bool("missing", false, "export only repositories that have no repos/R.yaml")
	overwrite := fl.Bool("overwrite", false, "let a full export overwrite existing repos/*.yaml")
	check := fl.Bool("check", false, "compare a fresh export with the committed files; write nothing")
	checkUns := fl.Bool("check-unsupported", false, "compare the live unsupported list with unsupported.txt; write nothing")
	update := fl.Bool("update", false, "with --check-unsupported: rewrite unsupported.txt instead")
	noPush := fl.Bool("no-push", false, "in scope public, commit the baseline in the state clone without pushing; github-yaml state push --baseline-only pushes it")
	logMode := logFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	usage := func(msg string) int {
		fmt.Fprintln(stderr, "export:", msg)
		return exitError
	}
	switch {
	case *repo != "" && *org:
		return usage("pass --repo R or --org, not both")
	case *update && !*checkUns:
		return usage("--update only applies with --check-unsupported")
	case *noPush && (*check || *checkUns && !*update):
		return usage("--no-push only applies where export writes unsupported.txt")
	case *check && *checkUns:
		return usage("pass --check or --check-unsupported, not both")
	case (*check || *checkUns) && (*repo != "" || *org || *missing || *overwrite || *admins != ""):
		return usage("--check and --check-unsupported cover the whole config; they take no target or write flag")
	case *missing && (*repo != "" || *org):
		return usage("--missing is a full export; it takes no --repo or --org")
	case *overwrite && (*repo != "" || *org || *missing):
		return usage("--overwrite only applies to a full export (--repo and --org always overwrite)")
	}
	logArg, err := logMode()
	if err != nil {
		return usage(err.Error())
	}
	if *repo != "" {
		if err := config.ValidRepoName(*repo); err != nil {
			return usage(err.Error())
		}
	}
	var protected []string
	for _, a := range strings.Split(*admins, ",") {
		if a = strings.TrimSpace(a); a != "" {
			protected = append(protected, a)
		}
	}
	if !*org && len(protected) > 0 {
		return usage("--protected-admins only applies with --org")
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		return usage(err.Error())
	}
	x := exporter{dir: *dir, cfg: cfg, stdout: stdout, stderr: stderr, uns: runner.UnsupportedPath(cfg, nil),
		summary: runner.LogMode(cfg, logArg) == runner.LogSummary, noPush: *noPush}
	if *org && cfg.Kind != "org" {
		return usage(fmt.Sprintf("--org needs an org config repo; %s is kind %s", cfg.Owner, cfg.Kind))
	}
	if *org && len(protected) == 0 {
		committed, ok, err := committedAdmins(*dir)
		if err != nil {
			return usage(x.errText(err))
		}
		if !ok {
			return usage("--org needs --protected-admins a,b (the admins org.yaml protects); there is no org/org.yaml to read them from")
		}
		protected = committed
	}
	client, err := ghapi.NewFromEnv(x.clientOpts()...)
	if err != nil {
		return usage(err.Error())
	}
	export.EngineVersion = engineVersion()
	x.c = client
	if cfg.Scope() == config.ScopePublic {
		// The baseline lives in the state repository checkout, never in a
		// public config repo: open the state clone before anything is read.
		st, err := runner.OpenStore(cfg, client)
		if err != nil {
			return usage(x.errText(err))
		}
		x.uns = runner.UnsupportedPath(cfg, st)
		x.st = st
	}

	switch {
	case *check:
		return x.check()
	case *checkUns && !*update:
		return x.checkUnsupported(false)
	case *checkUns:
		return x.pushBaseline(x.checkUnsupported(true))
	case *org:
		props, err := x.orgProperties(true)
		var rulesets export.Properties
		var oidc export.OIDC
		if err == nil {
			rulesets, err = x.orgMode("rulesets.yaml", true)
		}
		if err == nil {
			oidc, err = x.oidcModes(true)
		}
		if err != nil {
			fmt.Fprintln(stderr, "export:", x.errText(err))
			return x.pushBaseline(exitError)
		}
		files, uns, err := export.OrgWith(client, cfg.Owner, protected, props, rulesets, oidc)
		if err == nil {
			err = writeFiles(*dir, files, stdout)
		}
		if err == nil {
			err = x.mergeUnsupported(map[string][]string{"org": uns}, nil)
		}
		if err != nil {
			fmt.Fprintln(stderr, "export:", x.errText(err))
			return x.pushBaseline(exitError)
		}
		x.printUnsupported("org", uns)
		return x.pushBaseline(0)
	case *repo != "":
		if code := x.inScope(*repo); code != 0 {
			return code
		}
		return x.pushBaseline(x.repos([]string{*repo}, false, true))
	}

	repos, err := listRepos(context.Background(), client, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "export:", x.errText(err))
		return exitError
	}
	slices.Sort(repos)
	var todo, exist []string
	refused := false
	for _, r := range repos {
		// A file differing only in case already names r: r is not missing,
		// and writing repos/<r>.yaml would add a second file for it (or, on a
		// case-insensitive filesystem, quietly skip or replace that one).
		if other, ok, err := caseVariant(*dir, r); err != nil || ok {
			if err == nil {
				err = fmt.Errorf("repos/%s.yaml exists for %s; its name equals %s ignoring case: GitHub spells it %s, so the file must be repos/%s.yaml", other, r, r, r, r)
			}
			fmt.Fprintln(stderr, "export:", x.errText(err))
			refused = true
			continue
		}
		if _, err := os.Stat(filepath.Join(*dir, "repos", r+".yaml")); err == nil {
			exist = append(exist, "repos/"+r+".yaml")
			if *missing {
				continue
			}
		}
		todo = append(todo, r)
	}
	if refused {
		return exitError
	}
	if !*missing && !*overwrite && len(exist) > 0 {
		fmt.Fprintf(stderr, "export: a full export would overwrite %s; pass --overwrite, --missing, or --repo R\n", strings.Join(exist, ", "))
		return exitError
	}
	return x.pushBaseline(x.repos(todo, !*missing, false))
}

// scrubIdentity, in scope public, leaves the name of a non-public repository
// a lookup resolved to (a rename or transfer) out of err: these commands
// read a repo without preflight's scope check, and a public config repo
// never prints a private name. Other scopes get err unchanged.
func scrubIdentity(cfg config.Config, err error) error {
	if cfg.Scope() == config.ScopePublic {
		return imports.HideNonPublic(err)
	}
	return err
}

// pushBaseline, in scope public (x.st set), commits and pushes the baseline
// an export wrote into the state clone (runner.PushBaseline) and returns
// code, or exitError when the push fails (the commit then stays in .state/
// for github-yaml state push). With --no-push it only commits it
// (runner.CommitBaseline), so the next run reopens a clean clone; github-yaml
// state push --baseline-only pushes it later. Outside scope public it
// returns code.
func (x exporter) pushBaseline(code int) int {
	if x.st == nil {
		return code
	}
	save := runner.PushBaseline
	if x.noPush {
		save = runner.CommitBaseline
	}
	if err := save(x.cfg, x.st); err != nil {
		fmt.Fprintln(x.stderr, "export:", x.errText(err))
		return exitError
	}
	return code
}

// committedAdmins reads protected_admins from the committed org/org.yaml;
// ok is false when the file does not exist.
func committedAdmins(dir string) (admins []string, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "org", "org.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var o struct {
		ProtectedAdmins []string `yaml:"protected_admins"`
	}
	if err := yaml.Unmarshal(b, &o); err != nil {
		return nil, false, fmt.Errorf("org/org.yaml: %w", err)
	}
	return o.ProtectedAdmins, true, nil
}

// exporter is one export invocation.
type exporter struct {
	dir            string
	cfg            config.Config
	c              *ghapi.Client
	stdout, stderr io.Writer
	uns            string            // the unsupported baseline (runner.UnsupportedPath)
	st             *statestore.Store // the state clone holding uns (scope public), else nil
	summary        bool              // --log summary (runner.LogMode): counts, no attribute values
	noPush         bool              // --no-push: commit the baseline in the state clone, do not push it
}

// errText is how an export error is printed: as it is in full. In summary
// a GitHub API error is only its status (`GitHub API error (HTTP <n>)`, or
// GraphQL), since its request path and its message, quoted or not, can
// carry an attribute value (an environment name); any other error is
// scrubbed (scrubIdentity) and cut to one line before any quoted text
// (runner.SummaryLine).
func (x exporter) errText(err error) string {
	if !x.summary {
		return err.Error()
	}
	var ae *ghapi.APIError
	if errors.As(err, &ae) {
		return fmt.Sprintf("GitHub API error (HTTP %d)", ae.Status)
	}
	var ge *ghapi.GraphQLError
	if errors.As(err, &ge) {
		return fmt.Sprintf("GitHub GraphQL error (HTTP %d)", ge.Status)
	}
	return runner.SummaryLine(scrubIdentity(x.cfg, err).Error())
}

// clientOpts sends ghapi's wait and retry lines to the command's stderr,
// prefixed as ghapi's default; in summary they name a request only by
// method and owner/repository (ghapi.WithShortPaths), since the rest of a
// path can name an environment.
func (x exporter) clientOpts() []ghapi.Option {
	opts := []ghapi.Option{ghapi.WithLogger(func(format string, args ...any) {
		fmt.Fprint(x.stderr, "github-yaml: "+fmt.Sprintf(format, args...)+"\n")
	})}
	if x.summary {
		opts = append(opts, ghapi.WithShortPaths())
	}
	return opts
}

// inScope refuses, outside scope all, a --repo whose live visibility
// (validate.LiveVisibility) is outside the config's scope. The refusal does not say what GitHub
// reported: in a public config repo that would tell a private repository
// apart from a missing one. A repo GitHub does not have is left to export,
// which reports it as before.
func (x exporter) inScope(repo string) int {
	scope := x.cfg.Scope()
	if scope == config.ScopeAll {
		return 0
	}
	var r struct {
		Visibility string `json:"visibility"`
		Private    *bool  `json:"private"`
	}
	err := x.c.Get(context.Background(), "/repos/"+x.cfg.Owner+"/"+repo, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return 0
	}
	if err != nil {
		fmt.Fprintf(x.stderr, "export: repo %s: %s\n", repo, x.errText(err))
		return exitError
	}
	if validate.InScope(scope, validate.LiveVisibility(r.Visibility, r.Private)) {
		return 0
	}
	fmt.Fprintf(x.stderr, "export: repo %s is not one this config repo manages (repos.visibility)\n", repo)
	return exitError
}

// repos exports each repo to repos/<r>.yaml and merges its unsupported
// lines. full: every repos/ line of a repo not exported here is dropped too
// (a full export replaces the repos part of the baseline). A repo that fails
// keeps its earlier lines, and so does an empty one (export.EmptyRepository),
// which is skipped with a `skipped <r>: …` note and gets no file. named: the
// operator named the repository (--repo, as task adopt-repo does); an empty
// one is then an error (exit 1), so nothing goes on to plan a file that was
// never written.
func (x exporter) repos(names []string, full, named bool) int {
	code := 0
	got := map[string][]string{}
	for _, r := range names {
		// A listed name is checked like a flag before it names a file.
		if err := config.ValidRepoName(r); err != nil {
			fmt.Fprintf(x.stderr, "export: %s\n", x.errText(err))
			code = exitError
			continue
		}
		y, uns, err := x.exportRepo(r)
		if err == nil && slices.Contains(uns, export.EmptyRepository) {
			// Nothing to adopt yet: no file, and its unsupported lines
			// stay as they were.
			if named {
				fmt.Fprintf(x.stderr, "export: %s: %s\n", r, export.EmptyRepository)
				code = exitFindings
				continue
			}
			fmt.Fprintf(x.stdout, "skipped %s: %s\n", r, export.EmptyRepository)
			continue
		}
		if err == nil {
			y, err = retainDependabot(x.dir, r, y)
			if err == nil {
				err = writeFiles(x.dir, map[string][]byte{"repos/" + r + ".yaml": y}, x.stdout)
			}
		}
		if err != nil {
			fmt.Fprintf(x.stderr, "export: %s: %s\n", r, x.errText(scrubIdentity(x.cfg, err)))
			code = exitError
			continue
		}
		got["repos/"+r] = uns
		x.printUnsupported(r, uns)
	}
	var drop func(stack string) bool
	if full {
		listed := map[string]bool{}
		for _, r := range names {
			listed["repos/"+r] = true
		}
		drop = func(stack string) bool { return strings.HasPrefix(stack, "repos/") && !listed[stack] }
	}
	if err := x.mergeUnsupported(got, drop); err != nil {
		fmt.Fprintln(x.stderr, "export:", x.errText(err))
		code = exitError
	}
	return code
}

// optedIn reports whether the config repo has opted in to custom
// properties: org/custom-properties.yaml exists (an org config repo). It is
// the predicate plan uses too (internal/runner resolveImports).
func (x exporter) optedIn() (bool, error) {
	return x.optedInTo("custom-properties.yaml")
}

// optedInTo reports whether the org config repo has org/<file>: the opt-in
// of custom properties (custom-properties.yaml) and of org rulesets
// (rulesets.yaml), as plan decides it (internal/runner resolveImports).
func (x exporter) optedInTo(file string) (bool, error) {
	if x.cfg.Kind != "org" {
		return false, nil
	}
	_, err := os.Stat(filepath.Join(x.dir, "org", file))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, err
}

// exportRepo exports repository r, with its custom property values only
// while the config repo has opted in.
func (x exporter) exportRepo(r string) ([]byte, []string, error) {
	props, err := x.optedIn()
	if err != nil {
		return nil, nil, err
	}
	return export.Repo(x.c, x.cfg.Owner, x.cfg.Kind, r, props)
}

// orgProperties is how an org export treats custom property definitions:
// On while the config repo has opted in; otherwise Off, except for a
// writing export --org (writing) of a config repo that has no org/org.yaml
// yet, the first export of the org (adoption), which writes
// org/custom-properties.yaml when the org has definitions and so opts the
// config repo in, before export --missing writes the repositories' values.
func (x exporter) orgProperties(writing bool) (export.Properties, error) {
	return x.orgMode("custom-properties.yaml", writing)
}

// orgMode is orgProperties for the opt-in file org/<file>: org rulesets
// (rulesets.yaml) follow the same rule, so adoption writes
// org/rulesets.yaml when the org has a branch or tag ruleset.
func (x exporter) orgMode(file string, writing bool) (export.Properties, error) {
	in, err := x.optedInTo(file)
	if err != nil || in {
		return export.PropertiesOn, err
	}
	if writing {
		_, has, err := committedAdmins(x.dir)
		if err != nil {
			return export.PropertiesOff, err
		}
		if !has {
			return export.PropertiesAdopt, nil
		}
	}
	return export.PropertiesOff, nil
}

// oidcModes is how an org export treats each key of org.yaml oidc: On while
// the committed org/org.yaml sets the key (the predicate plan uses,
// internal/runner); otherwise Off, except for a writing export --org of a
// config repo that has no org/org.yaml yet (adoption), which writes the key
// when the org has something to adopt and so opts the config repo in.
func (x exporter) oidcModes(writing bool) (export.OIDC, error) {
	var m export.OIDC
	if x.cfg.Kind != "org" {
		return m, nil
	}
	o, err := repofile.OrgOIDC(x.dir)
	if err != nil {
		return m, err
	}
	off := export.PropertiesOff
	if writing {
		_, has, err := committedAdmins(x.dir)
		if err != nil {
			return m, err
		}
		if !has {
			off = export.PropertiesAdopt
		}
	}
	m.CustomProperties, m.SubjectClaims = off, off
	if o.CustomPropertiesSet {
		m.CustomProperties = export.PropertiesOn
	}
	if o.SubjectClaimsSet {
		m.SubjectClaims = export.PropertiesOn
		m.SubjectClaimsCommitted = o.SubjectClaims
	}
	return m, nil
}

// mergeUnsupported rewrites unsupported.txt: the lines of every stack in got
// are replaced by its new entries, lines whose stack drop reports are
// removed, and the rest is kept. The file is always written, also empty.
func (x exporter) mergeUnsupported(got map[string][]string, drop func(stack string) bool) error {
	old, _, err := runner.ReadUnsupported(x.uns)
	if err != nil {
		return err
	}
	var lines []string
	for _, l := range old {
		st := runner.UnsupportedStack(l)
		if _, replaced := got[st]; replaced || (drop != nil && drop(st)) {
			continue
		}
		lines = append(lines, l)
	}
	for st, uns := range got {
		for _, u := range uns {
			lines = append(lines, st+": "+u)
		}
	}
	return runner.WriteUnsupported(x.uns, lines)
}

// render exports every committed stack in memory: the files by config-dir
// path and the unsupported lines. With yamlToo (--check) the org files are
// rendered with the protected admins of the committed org/org.yaml, which
// must exist (exit 1); without it (--check-unsupported) no admins are passed,
// since the unsupported list does not depend on them. An empty repository
// (export.EmptyRepository) takes its lines from the baseline as they are:
// export skips it and keeps those lines, so the checks must not report them.
func (x exporter) render(yamlToo bool) (files map[string][]byte, lines []string, code int) {
	files = map[string][]byte{}
	repos, err := repoNames(x.dir)
	if err != nil {
		fmt.Fprintln(x.stderr, "export:", x.errText(err))
		return nil, nil, exitError
	}
	var base []string
	baseRead := false
	for _, r := range repos {
		y, uns, err := x.exportRepo(r)
		if err == nil && yamlToo && !slices.Contains(uns, export.EmptyRepository) {
			y, err = retainDependabot(x.dir, r, y)
		}
		if err != nil {
			fmt.Fprintf(x.stderr, "export: %s: %s\n", r, x.errText(scrubIdentity(x.cfg, err)))
			return nil, nil, exitError
		}
		files["repos/"+r+".yaml"] = y
		if slices.Contains(uns, export.EmptyRepository) {
			if !baseRead {
				if base, _, err = runner.ReadUnsupported(x.uns); err != nil {
					fmt.Fprintln(x.stderr, "export:", x.errText(err))
					return nil, nil, exitError
				}
				baseRead = true
			}
			for _, l := range base {
				if runner.UnsupportedStack(l) == "repos/"+r {
					lines = append(lines, l)
				}
			}
			continue
		}
		for _, u := range uns {
			lines = append(lines, "repos/"+r+": "+u)
		}
	}
	if x.cfg.Kind != "org" {
		return files, lines, 0
	}
	var admins []string
	if yamlToo {
		a, ok, err := committedAdmins(x.dir)
		if err != nil {
			fmt.Fprintln(x.stderr, "export:", x.errText(err))
			return nil, nil, exitError
		}
		if !ok {
			fmt.Fprintln(x.stderr, "export: --check needs the committed org/org.yaml (its protected_admins); it does not exist")
			return nil, nil, exitFindings
		}
		admins = a
	}
	props, err := x.orgProperties(false)
	var rulesets export.Properties
	var oidc export.OIDC
	if err == nil {
		rulesets, err = x.orgMode("rulesets.yaml", false)
	}
	if err == nil {
		oidc, err = x.oidcModes(false)
	}
	if err != nil {
		fmt.Fprintln(x.stderr, "export:", x.errText(err))
		return nil, nil, exitError
	}
	of, uns, err := export.OrgWith(x.c, x.cfg.Owner, admins, props, rulesets, oidc)
	if err != nil {
		fmt.Fprintln(x.stderr, "export: org:", x.errText(err))
		return nil, nil, exitError
	}
	for p, b := range of {
		files[p] = b
	}
	for _, u := range uns {
		lines = append(lines, "org: "+u)
	}
	return files, lines, 0
}

// check is export --check.
func (x exporter) check() int {
	files, lines, code := x.render(true)
	if code != 0 {
		return code
	}
	files[runner.UnsupportedFile] = runner.UnsupportedText(lines)
	// Each path is read from the config dir, except the baseline, which is
	// read where it lives (in scope public, the state clone).
	where := func(p string) string {
		if p == runner.UnsupportedFile {
			return x.uns
		}
		return filepath.Join(x.dir, filepath.FromSlash(p))
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	code = 0
	for _, p := range paths {
		b, err := os.ReadFile(where(p))
		switch {
		case errors.Is(err, os.ErrNotExist):
			fmt.Fprintln(x.stdout, "missing:", p)
			code = exitFindings
		case err != nil:
			fmt.Fprintln(x.stderr, "export:", x.errText(err))
			return exitError
		case !bytes.Equal(b, files[p]):
			fmt.Fprintln(x.stdout, "differs:", p)
			code = exitFindings
		}
	}
	return code
}

// checkUnsupported is export --check-unsupported [--update]. A count the
// token cannot read is unknown, not a difference (runner.DiffUnsupported,
// runner.MergeUnsupported), so the CI READ PAT can run it (Q1). The check
// names each such key on stderr (`export: <key>: not readable, not
// compared`); stdout and the exit code are those of the known lines alone.
// In summary the keys and lines are counted, not named (keys hold
// environment names): `export: <n> key(s) not readable, not compared`,
// `added: <n>` and `removed: <n>`, each only when not zero.
//
// A baseline line for a stack the config repo has no file for (committed
// repos/, plus org for kind org) is orphaned (runner.OrphanedUnsupported),
// typically left by an adopt pull request closed unmerged: it is not a
// removed line but its own verdict, `orphaned: <line>` (summary: `orphaned:
// <n>`) and a hint on stderr to run --update, which drops it; exit 1.
func (x exporter) checkUnsupported(update bool) int {
	_, lines, code := x.render(false)
	if code != 0 {
		return code
	}
	base, _, err := runner.ReadUnsupported(x.uns)
	if err != nil {
		fmt.Fprintln(x.stderr, "export:", x.errText(err))
		return exitError
	}
	if update {
		if err := runner.WriteUnsupported(x.uns, runner.MergeUnsupported(base, lines)); err != nil {
			fmt.Fprintln(x.stderr, "export:", x.errText(err))
			return exitError
		}
		fmt.Fprintln(x.stdout, "wrote", runner.UnsupportedFile)
		return 0
	}
	stacks, err := x.stacks()
	if err != nil {
		fmt.Fprintln(x.stderr, "export:", x.errText(err))
		return exitError
	}
	orphaned := runner.OrphanedUnsupported(base, stacks)
	added, removed, skipped := runner.DiffUnsupported(base, lines)
	// An orphaned line is reported as orphaned only: not as removed, and
	// its key (when the baseline marks it not readable) not as not compared.
	removed = slices.DeleteFunc(removed, func(l string) bool { return slices.Contains(orphaned, l) })
	skipped = slices.DeleteFunc(skipped, func(k string) bool { return !slices.Contains(stacks, runner.UnsupportedStack(k)) })
	if x.summary {
		if len(skipped) > 0 {
			fmt.Fprintf(x.stderr, "export: %d key(s) not readable, not compared\n", len(skipped))
		}
		if len(added) > 0 {
			fmt.Fprintf(x.stdout, "added: %d\n", len(added))
		}
		if len(removed) > 0 {
			fmt.Fprintf(x.stdout, "removed: %d\n", len(removed))
		}
	} else {
		// Unknown is not a difference, but it is a blind spot: name it.
		for _, k := range skipped {
			fmt.Fprintf(x.stderr, "export: %s: not readable, not compared\n", k)
		}
		for _, l := range added {
			fmt.Fprintln(x.stdout, "+", l)
		}
		for _, l := range removed {
			fmt.Fprintln(x.stdout, "-", l)
		}
		for _, l := range orphaned {
			fmt.Fprintln(x.stdout, "orphaned:", l)
		}
	}
	if len(orphaned) > 0 {
		if x.summary {
			fmt.Fprintf(x.stdout, "orphaned: %d\n", len(orphaned))
		}
		fmt.Fprintf(x.stderr, "export: %d baseline line(s) for stacks not in this config repo (an adoption not merged?); run export --check-unsupported --update\n", len(orphaned))
	}
	if len(added)+len(removed)+len(orphaned) > 0 {
		return exitFindings
	}
	return 0
}

// stacks is the config repo's stacks as baseline lines name them: repos/<r>
// for each committed repos/<r>.yaml, and org for kind org.
func (x exporter) stacks() ([]string, error) {
	repos, err := repoNames(x.dir)
	if err != nil {
		return nil, err
	}
	var stacks []string
	for _, r := range repos {
		stacks = append(stacks, "repos/"+r)
	}
	if x.cfg.Kind == "org" {
		stacks = append(stacks, "org")
	}
	return stacks, nil
}

// printUnsupported prints a stack's unsupported items: one line each in
// full, their count in summary (`unsupported: <stack>: <n> item(s)`), and
// nothing when there are none.
func (x exporter) printUnsupported(stack string, uns []string) {
	if x.summary {
		if len(uns) > 0 {
			fmt.Fprintf(x.stdout, "unsupported: %s: %d item(s)\n", stack, len(uns))
		}
		return
	}
	for _, u := range uns {
		fmt.Fprintf(x.stdout, "unsupported: %s: %s\n", stack, u)
	}
}

func cmdInit(args []string, stdout, stderr io.Writer) int {
	fl := newFlagSet("init", stderr)
	dir := fl.String("dir", ".", "directory of the new config repository")
	var o scaffold.InitOptions
	fl.StringVar(&o.Owner, "owner", "", "GitHub user or organization login (required)")
	fl.StringVar(&o.Kind, "kind", "", "user | org (required)")
	fl.StringVar(&o.State, "state", "git", "state mode: git | s3")
	fl.StringVar(&o.Visibility, "visibility", "all", "repositories this config repo manages: public | private | all")
	fl.StringVar(&o.Bucket, "bucket", "", "S3 state bucket (required with --state s3)")
	fl.StringVar(&o.Endpoint, "endpoint", "", "S3 endpoint URL (required with --state s3)")
	fl.StringVar(&o.Region, "region", "", "S3 region (required with --state s3)")
	fl.StringVar(&o.KeyPrefix, "key-prefix", "", "state key prefix, e.g. github/<owner> (required with --state s3)")
	fl.StringVar(&o.Module, "module", "", "Go module path of the config repo (default github.com/<owner>/github-config)")
	fl.StringVar(&o.EngineVersion, "engine-version", "", "engine release to pin (default: the running version)")
	fl.StringVar(&o.Runner, "runner", "", "runs-on for the CI workflows, written to ci.runner: a GitHub-hosted label or a runner scale-set name (default ubuntu-latest for --kind user --state git; required to get CI for --kind org --state git, outside --visibility public; never ubuntu-slim; scope public: ubuntu-latest, ubuntu-NN.NN or ubuntu-NN.NN-arm only)")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	var missing []string
	required := []struct{ name, v string }{{"owner", o.Owner}, {"kind", o.Kind}}
	if o.State == "s3" {
		required = append(required, []struct{ name, v string }{
			{"bucket", o.Bucket}, {"endpoint", o.Endpoint}, {"region", o.Region}, {"key-prefix", o.KeyPrefix},
		}...)
	}
	for _, f := range required {
		if f.v == "" {
			missing = append(missing, "--"+f.name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "init: missing %s\n", strings.Join(missing, ", "))
		return exitError
	}
	if o.EngineVersion == "" {
		o.EngineVersion = engineVersion()
	}
	o.ResolveSHA = resolveEngineSHA
	o.Exec = initExec
	if err := scaffold.Init(*dir, o); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	fmt.Fprintf(stdout, "created config repository in %s (engine %s); next: %s\n", *dir, o.EngineVersion, initNext(o.State, o.Visibility))
	for _, n := range scaffold.Notes(o) {
		fmt.Fprintln(stdout, n)
	}
	return 0
}

// initNext is what init leaves to the owner, in order. init runs no git
// command, and state mode git finds the config repository through its origin
// remote (statestore.SelfRepo) unless GITHUB_YAML_STATE_REPO is set, which
// scope public requires (statestore.LocationFromEnv); task adopt is the
// config README's first adoption.
func initNext(state, scope string) string {
	push := "git init and commit it, create the GitHub repository and push it as origin"
	if state == config.StateGit || state == "" {
		if scope == config.ScopePublic {
			push += " (scope public keeps the state in the private repository GITHUB_YAML_STATE_REPO names, not origin)"
		} else {
			push += " (state mode git reads origin)"
		}
	}
	return push + ", fill in op.env, then run task adopt"
}

// staleOverrideNotes names each dependabot/<n>.yaml that upgrade created
// (in changed, not in prior) from dependabot-policy.yaml repositories.<n>
// with no repos/<n>.yaml by exact name: validate fails on it, and the
// upgrade pull request, which edits dependabot-policy.yaml, plans every
// stack.
func staleOverrideNotes(dir string, changed, prior []string) []string {
	var repos []string
	entries, _ := os.ReadDir(filepath.Join(dir, "repos")) // missing: every override is stale
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			repos = append(repos, n)
		}
	}
	var notes []string
	for _, c := range changed {
		n, inDir := strings.CutPrefix(c, dependabot.OverrideDir+"/")
		n, isYAML := strings.CutSuffix(n, ".yaml")
		if !inDir || !isYAML || slices.Contains(prior, n) || slices.Contains(repos, n) {
			continue
		}
		note := fmt.Sprintf("%s: no repos/%s.yaml (moved from dependabot-policy.yaml repositories.%s); delete it, or validate fails", c, n, n)
		for _, r := range repos {
			if strings.EqualFold(r, n) {
				note = fmt.Sprintf("%s: name differs only in case from repos/%s.yaml; rename it to %s/%s.yaml, or validate fails", c, r, dependabot.OverrideDir, r)
				break
			}
		}
		notes = append(notes, note)
	}
	return notes
}

func cmdUpgrade(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("upgrade", stderr)
	from := fl.String("from", "", "engine version the config was written for (default: read from the $schema headers)")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	to := engineVersion()
	switch to {
	case "", "(devel)", "(unknown)":
		fmt.Fprintf(stderr, "upgrade: this engine build has no release version (%q); run the version pinned in go.mod (go tool github-yaml upgrade)\n", to)
		return exitError
	}
	f := *from
	if f == "" {
		var err error
		if f, err = migrate.ConfigVersion(*dir); err != nil {
			fmt.Fprintln(stderr, "upgrade:", err)
			return exitError
		}
		if f == "main" {
			fmt.Fprintln(stderr, "upgrade: the $schema headers name main (written by a development build); pass --from vX.Y.Z")
			return exitError
		}
	}
	// The config as the owner left it: whether ci.runner was set (migrate
	// adds its default below, and after that the two look the same), and
	// every refusal that needs no network, before anything is written.
	before, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "upgrade:", err)
		return exitError
	}
	if err := scaffold.CheckUpgrade(*dir, before, scaffold.UpgradeOptions{Version: to}); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	prior, err := dependabot.OverrideNames(*dir)
	if err != nil && !errors.Is(err, dependabot.ErrNotDir) {
		fmt.Fprintln(stderr, "upgrade:", err)
		return exitError
	}
	changed, err := migrate.Run(*dir, f, to)
	if err != nil {
		fmt.Fprintln(stderr, "upgrade:", err)
		return exitError
	}
	for _, c := range changed {
		fmt.Fprintln(stdout, "updated", c)
	}
	for _, n := range staleOverrideNotes(*dir, changed, prior) {
		fmt.Fprintln(stdout, "note:", n)
	}
	// The managed files (the CI callers and dependabot.yml) of a config
	// repo with callers, re-rendered from the migrated github-yaml.yaml.
	cfg, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "upgrade:", err)
		return exitError
	}
	rep, err := scaffold.Upgrade(*dir, cfg, scaffold.UpgradeOptions{Version: to, ResolveSHA: resolveEngineSHA, RunnerDefaulted: before.CI.Runner == ""})
	for _, w := range rep.Written {
		if !slices.Contains(changed, w) {
			changed = append(changed, w)
			fmt.Fprintln(stdout, "updated", w)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	for _, r := range rep.Removed {
		changed = append(changed, r)
		fmt.Fprintln(stdout, "removed", r)
	}
	for _, n := range rep.Notes {
		fmt.Fprintln(stdout, "note:", n)
	}
	for _, c := range rep.Conflicts {
		fmt.Fprintf(stderr, "conflict: %s: hand-edited; wrote %s.new. A managed file cannot keep a hand edit: replace it (mv %s.new %s) and run upgrade again\n", c, c, c, c)
	}
	for _, c := range rep.Stale {
		fmt.Fprintf(stderr, "conflict: %s: hand-edited, and repos.visibility %s has no such workflow; delete it (upgrade will not remove your edits) and run upgrade again\n", c, cfg.Scope())
	}
	if rep.ReadmePatch != nil {
		if err := os.WriteFile(filepath.Join(*dir, "README.md.patch"), rep.ReadmePatch, 0o644); err != nil {
			fmt.Fprintln(stderr, "upgrade:", err)
			return exitError
		}
		fmt.Fprintln(stdout, "wrote README.md.patch: apply it with git apply README.md.patch (README.md is not managed), then delete it")
	}
	if len(rep.Conflicts) > 0 || len(rep.Stale) > 0 {
		return 1
	}
	if len(changed) == 0 && rep.ReadmePatch == nil {
		fmt.Fprintf(stdout, "config is already at %s\n", to)
	}
	return 0
}
