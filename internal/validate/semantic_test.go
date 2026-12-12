package validate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
)

// writeDir writes files (path -> content) into a temp dir.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// GitHub repository names are case-insensitive: two repos/ files whose names
// are equal ignoring case name one repository (possible on a case-sensitive
// filesystem only).
func TestCaseCollisions(t *testing.T) {
	got := CaseCollisions([]string{"Web", "a", "b", "web", "WEB", "c"})
	want := [][2]string{{"Web", "web"}, {"Web", "WEB"}}
	if !slices.Equal(got, want) {
		t.Fatalf("CaseCollisions = %q, want %q", got, want)
	}
	if got := CaseCollisions([]string{"a", "b"}); len(got) != 0 {
		t.Fatalf("CaseCollisions = %q, want none", got)
	}
}

func TestSemantic_RepoFileNamesEqualIgnoringCase(t *testing.T) {
	probe := t.TempDir()
	if err := os.WriteFile(filepath.Join(probe, "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(probe, "A")); err == nil {
		t.Skip("case-insensitive filesystem: repos/Web.yaml and repos/web.yaml cannot both exist (TestCaseCollisions covers the rule)")
	}
	dir := writeDir(t, withCfg(map[string]string{
		"repos/Web.yaml": header("repo") + "description: a\n",
		"repos/web.yaml": header("repo") + "description: b\n",
	}))
	var hits []Problem
	for _, p := range Semantic(dir, Options{}) {
		if p.File == "repos/web.yaml" && strings.Contains(p.Message, "repos/Web.yaml") {
			hits = append(hits, p)
		}
	}
	if len(hits) != 1 || hits[0].Warning {
		t.Fatalf("problems %v, want one error on repos/web.yaml naming repos/Web.yaml", Semantic(dir, Options{}))
	}
}

// An effective visibility outside the scope is an error naming the file;
// defaults.yaml counts (b inherits public), an archived repo ignores it and
// falls back to the module default, private (c), and scope all (or none
// given) allows every visibility.
func TestSemantic_VisibilityOutsideScope(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml": header("repo") + "visibility: public\n",
		"repos/a.yaml":  header("repo") + "visibility: private\n",
		"repos/b.yaml":  header("repo") + "description: b\n",
		"repos/c.yaml":  header("repo") + "archived: true\n",
	}))
	files := func(probs []Problem) []string {
		var out []string
		for _, p := range probs {
			if p.Warning {
				t.Errorf("warning %+v, want an error", p)
			}
			if p.Path != "/visibility" {
				t.Errorf("path %q, want /visibility", p.Path)
			}
			out = append(out, p.File)
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		scope string
		want  []string
	}{
		{"public", []string{"repos/a.yaml", "repos/c.yaml"}},
		{"private", []string{"repos/b.yaml"}},
		{"all", nil},
		{"", nil},
	} {
		got := files(Semantic(dir, Options{Scope: tc.scope}))
		if !slices.Equal(got, tc.want) {
			t.Errorf("scope %q: problems in %q, want %q", tc.scope, got, tc.want)
		}
	}
	p := Semantic(dir, Options{Scope: "private"})
	if len(p) != 1 || p[0].Message != "effective visibility public is outside this config repo's scope (repos.visibility: private)" {
		t.Fatalf("message %+v", p)
	}
	// TreeOptions runs Semantic with its scope.
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2", Scope: "private"})
	if err != nil {
		t.Fatal(err)
	}
	if got := files(probs); !slices.Equal(got, []string{"repos/b.yaml"}) {
		t.Fatalf("TreeOptions problems %+v", probs)
	}
}

// GitHub treats label names case-insensitively, so two effective labels that
// differ only in case are an error: within one file, and across defaults.yaml
// and a repo file (the repo must null the defaults spelling). A repo that
// nulls it is fine. An archived repo file that sets labels is a warning:
// the root ignores them.
func TestSemantic_LabelNamesCaseInsensitiveUnique(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml":       header("repo") + "labels: {bug: {color: d73a4a}}\n",
		"repos/ok.yaml":       header("repo") + "labels: {Bug: {color: d73a4a}, bug: null}\n",
		"repos/clash.yaml":    header("repo") + "labels: {BUG: {color: d73a4a}}\n",
		"repos/own.yaml":      header("repo") + "labels: {bug: null, Docs: {color: \"000000\"}, docs: {color: \"000000\"}}\n",
		"repos/frozen.yaml":   header("repo") + "archived: true\nlabels: {x: {color: \"000000\"}}\n",
		"repos/frozen0.yaml":  header("repo") + "archived: true\nlabels: null\n",
		"repos/inherits.yaml": header("repo") + "description: x\n",
	}))
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range probs {
		got = append(got, p.String())
	}
	want := []string{
		"repos/clash.yaml:/labels: label names BUG and bug differ only in case (GitHub treats label names case-insensitively); set the other spelling to null",
		"repos/frozen.yaml:/labels: labels are ignored for an archived repository",
		"repos/own.yaml:/labels: label names Docs and docs differ only in case (GitHub treats label names case-insensitively); set the other spelling to null",
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	for _, p := range probs {
		if p.Warning != (p.File == "repos/frozen.yaml") {
			t.Errorf("%s: Warning = %v", p, p.Warning)
		}
	}
}

// An archived repository's secret scanning settings are not managed (issue
// #47): GitHub turns push protection off on archive and refuses changes to
// an archived repository, so a set value would plan the same update on every
// run. An archived repo file that sets either key is a warning per key.
func TestSemantic_ArchivedSecretScanningIgnored(t *testing.T) {
	const msg = "ignored: an archived repository's secret scanning settings are not managed"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"archived", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {secret_scanning: enabled, secret_scanning_push_protection: enabled}\n",
		}, []string{
			"repos/a.yaml:/security/secret_scanning: " + msg,
			"repos/a.yaml:/security/secret_scanning_push_protection: " + msg,
		}},
		{"archived push protection only", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {secret_scanning_push_protection: disabled}\n",
		}, []string{"repos/a.yaml:/security/secret_scanning_push_protection: " + msg}},
		{"archived null values", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {secret_scanning: null, secret_scanning_push_protection: null}\n",
		}, nil},
		{"not archived", map[string]string{
			"repos/a.yaml": header("repo") + "security: {secret_scanning: enabled, secret_scanning_push_protection: enabled}\n",
		}, nil},
		{"defaults only", map[string]string{
			"defaults.yaml": header("repo") + "security: {secret_scanning: enabled}\n",
			"repos/a.yaml":  header("repo") + "archived: true\n",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := problemStrings(t, writeDir(t, withCfg(tc.files)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
			for _, p := range probs {
				if !p.Warning {
					t.Errorf("%s: an error, want a warning", p)
				}
			}
		})
	}
}

// An archived repository has no github_repository_vulnerability_alerts (the
// provider refuses to create one and its Read errors on one whose alerts are
// off), so an archived repo file that sets security.vulnerability_alerts is a
// warning. The same file without archived is fine, and so is a defaults.yaml
// value, which an archived repository ignores.
func TestSemantic_ArchivedAlertsIgnored(t *testing.T) {
	const msg = "ignored: an archived repository's Dependabot alerts are not managed"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"archived", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {vulnerability_alerts: true}\n",
		}, []string{"repos/a.yaml:/security/vulnerability_alerts: " + msg}},
		{"archived false value", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {vulnerability_alerts: false}\n",
		}, []string{"repos/a.yaml:/security/vulnerability_alerts: " + msg}},
		{"not archived", map[string]string{
			"repos/a.yaml": header("repo") + "security: {vulnerability_alerts: true}\n",
		}, nil},
		{"archived without the key", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {}\n",
		}, nil},
		{"defaults only", map[string]string{
			"defaults.yaml": header("repo") + "security: {vulnerability_alerts: true}\n",
			"repos/a.yaml":  header("repo") + "archived: true\n",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := problemStrings(t, writeDir(t, withCfg(tc.files)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
			for _, p := range probs {
				if !p.Warning {
					t.Errorf("%s: an error, want a warning", p)
				}
			}
		})
	}
}

func problemStrings(t *testing.T, dir string) ([]string, []Problem) {
	t.Helper()
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range probs {
		got = append(got, p.String())
	}
	slices.Sort(got)
	return got, probs
}

// community.interaction_limit is reserved: the schema knows the key, and
// validate rejects it with "not supported yet" (design "Decisions after
// builder check" 6), wherever the effective value comes from. A null value
// is unmanaged and passes.
func TestSemantic_InteractionLimitReserved(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"repos/own.yaml":  header("repo") + "visibility: public\ncommunity: {interaction_limit: none}\n",
		"repos/null.yaml": header("repo") + "visibility: public\ncommunity: {interaction_limit: null, private_vulnerability_reporting: true}\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{"repos/own.yaml:/community/interaction_limit: community.interaction_limit is not supported yet (reserved)"}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	if probs[0].Warning {
		t.Fatal("a warning, want an error")
	}
}

// fork_pr_approval and pull_request_creation govern public repositories'
// outside contributors, and private vulnerability reporting answers 404 on a
// private repository: an effective value on a private repository is an
// error, also when it comes from defaults.yaml; a null opt-out passes, and
// code_scanning_default_setup is not limited. An archived repo file that
// sets community gets a warning.
func TestSemantic_PublicOnlyKeysOnPrivateRepo(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml":      header("repo") + "community: {pull_request_creation: collaborators_only, private_vulnerability_reporting: true}\n",
		"repos/pub.yaml":     header("repo") + "visibility: public\ncommunity: {fork_pr_approval: all_external_contributors, private_vulnerability_reporting: false}\n",
		"repos/priv.yaml":    header("repo") + "visibility: private\ncommunity: {fork_pr_approval: first_time_contributors, code_scanning_default_setup: configured, private_vulnerability_reporting: false}\n",
		"repos/optout.yaml":  header("repo") + "community: {pull_request_creation: null, private_vulnerability_reporting: null}\n",
		"repos/frozen.yaml":  header("repo") + "archived: true\ncommunity: {private_vulnerability_reporting: true}\n",
		"repos/inherit.yaml": header("repo") + "description: x\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{
		"repos/frozen.yaml:/community: community is ignored for an archived repository",
		"repos/inherit.yaml:/community/private_vulnerability_reporting: community.private_vulnerability_reporting applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
		"repos/inherit.yaml:/community/pull_request_creation: community.pull_request_creation applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
		"repos/priv.yaml:/community/fork_pr_approval: community.fork_pr_approval applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
		"repos/priv.yaml:/community/private_vulnerability_reporting: community.private_vulnerability_reporting applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
		"repos/priv.yaml:/community/pull_request_creation: community.pull_request_creation applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	for _, p := range probs {
		// v0.2.x warned on private_vulnerability_reporting on a non-public
		// repo; since v0.3.0 it is an error like the other public-only keys.
		wantWarning := p.File == "repos/frozen.yaml"
		if p.Warning != wantWarning {
			t.Errorf("%s: Warning = %v", p, p.Warning)
		}
	}
}

// fork and template are both create-only sources of a new repository's
// content: setting both is an error, wherever the effective value comes
// from (a null opt-out passes). A fork without owner or repo is a schema
// error.
func TestSemantic_ForkWithTemplate(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml":   header("repo") + "visibility: public\n",
		"repos/both.yaml": header("repo") + "fork: {owner: example-user, repo: widget}\ntemplate: {owner: example-user, repo: starter}\n",
		"repos/fork.yaml": header("repo") + "fork: {owner: example-user, repo: widget, sync: mirror}\ntemplate: null\n",
		"repos/tmpl.yaml": header("repo") + "template: {owner: example-user, repo: starter}\nfork: null\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{"repos/both.yaml:/fork: fork and template are both create-only sources of a repository's content; set only one"}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	if probs[0].Warning {
		t.Fatal("a warning, want an error")
	}

	// The schema requires owner and repo, and knows only mirror, pr and off.
	for name, body := range map[string]string{
		"no-repo":  "visibility: public\nfork: {owner: example-user}\n",
		"no-owner": "visibility: public\nfork: {repo: widget}\n",
		"bad-sync": "visibility: public\nfork: {owner: example-user, repo: widget, sync: weekly}\n",
		"extra":    "visibility: public\nfork: {owner: example-user, repo: widget, branch: main}\n",
	} {
		d := writeDir(t, withCfg(map[string]string{"repos/" + name + ".yaml": header("repo") + body}))
		probs, err := TreeOptions(d, githubyaml.FS, Options{RunningVersion: "v0.0.2"})
		if err != nil {
			t.Fatal(err)
		}
		if len(probs) == 0 {
			t.Errorf("%s: no problem for an invalid fork", name)
		}
	}
}

// A fork of a public repository is public: fork with an effective private
// visibility (also the module default, and also through defaults.yaml) is an
// error. An archived repo file that sets fork gets a warning: fork is
// create-only and an archived repository is frozen.
func TestSemantic_ForkPrivate(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"repos/pub.yaml":     header("repo") + "visibility: public\nfork: {owner: example-user, repo: widget}\n",
		"repos/priv.yaml":    header("repo") + "visibility: private\nfork: {owner: example-user, repo: widget}\n",
		"repos/default.yaml": header("repo") + "fork: {owner: example-user, repo: widget, sync: pr}\n",
		"repos/frozen.yaml":  header("repo") + "archived: true\nvisibility: public\nfork: {owner: example-user, repo: widget}\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{
		"repos/default.yaml:/fork: a fork of a public repository is public; this repository's effective visibility is private",
		"repos/frozen.yaml:/fork: fork is create-only and has no effect on an archived repository",
		"repos/priv.yaml:/fork: a fork of a public repository is public; this repository's effective visibility is private",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	for _, p := range probs {
		if p.Warning != (p.File == "repos/frozen.yaml") {
			t.Errorf("%s: Warning = %v", p, p.Warning)
		}
	}
}

// archived, fork and template belong to one repository: load.tf and
// repofile read archived from the repo file only, so archived: true in
// defaults.yaml archived every repository while defaults.yaml still applied,
// and a defaults fork or template would make every new repository a copy of
// one source. A non-null value in defaults.yaml is an error (archived: false
// and null change nothing and pass).
func TestSemantic_RepoOnlyKeysInDefaults(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml": header("repo") + "visibility: public\narchived: true\nfork: {owner: example-user, repo: widget}\ntemplate: {owner: example-user, repo: starter}\n",
		"repos/a.yaml":  header("repo") + "description: a\nfork: null\ntemplate: null\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{
		"defaults.yaml:/archived: archived is per repository and not allowed in defaults.yaml; set it in repos/<repo>.yaml",
		"defaults.yaml:/fork: fork is per repository and not allowed in defaults.yaml; set it in repos/<repo>.yaml",
		"defaults.yaml:/template: template is per repository and not allowed in defaults.yaml; set it in repos/<repo>.yaml",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	for _, p := range probs {
		if p.Warning {
			t.Errorf("%s: a warning, want an error", p)
		}
	}

	ok := writeDir(t, withCfg(map[string]string{
		"defaults.yaml": header("repo") + "archived: false\nfork: null\ntemplate: null\n",
		"repos/a.yaml":  header("repo") + "description: a\n",
	}))
	if got, _ := problemStrings(t, ok); len(got) != 0 {
		t.Fatalf("unexpected: %q", got)
	}
}

// GitHub turns Dependabot security updates off when a repository is
// archived, and the engine does not manage them on one (issue #41), so an
// archived repo file that sets security.dependabot_security_updates is a
// warning, next to the alerts one. The same file without archived is fine,
// and so is a defaults.yaml value, which an archived repository ignores.
func TestSemantic_ArchivedSecurityUpdatesIgnored(t *testing.T) {
	const msg = "ignored: an archived repository's Dependabot security updates are not managed"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"archived", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {dependabot_security_updates: true}\n",
		}, []string{"repos/a.yaml:/security/dependabot_security_updates: " + msg}},
		{"archived false value", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {dependabot_security_updates: false}\n",
		}, []string{"repos/a.yaml:/security/dependabot_security_updates: " + msg}},
		{"archived with both keys", map[string]string{
			"repos/a.yaml": header("repo") + "archived: true\nsecurity: {vulnerability_alerts: true, dependabot_security_updates: true}\n",
		}, []string{
			"repos/a.yaml:/security/dependabot_security_updates: " + msg,
			"repos/a.yaml:/security/vulnerability_alerts: ignored: an archived repository's Dependabot alerts are not managed",
		}},
		{"not archived", map[string]string{
			"repos/a.yaml": header("repo") + "security: {dependabot_security_updates: true}\n",
		}, nil},
		{"defaults only", map[string]string{
			"defaults.yaml": header("repo") + "security: {dependabot_security_updates: true}\n",
			"repos/a.yaml":  header("repo") + "archived: true\n",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := problemStrings(t, writeDir(t, withCfg(tc.files)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
			for _, p := range probs {
				if !p.Warning {
					t.Errorf("%s: an error, want a warning", p)
				}
			}
		})
	}
}

// When org/teams.yaml exists it is authoritative, so a repo's effective
// access.teams key it does not list is an error (under org-first apply the
// repo apply would fail on the missing team). Slugs compare ignoring case;
// without teams.yaml teams are unmanaged and nothing is checked. An archived
// repo ignores defaults.yaml, so it does not inherit a defaults team.
func TestSemantic_AccessTeamsNotInTeamsYAML(t *testing.T) {
	const msg = "team not in org/teams.yaml (teams are authoritative; add it there or remove it here)"
	teams := header("teams") + "platform:\n  name: Platform\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"team listed", map[string]string{
			"org/teams.yaml": teams,
			"repos/a.yaml":   header("repo") + "access: {teams: {platform: push}}\n",
		}, nil},
		{"team missing from teams.yaml", map[string]string{
			"org/teams.yaml": teams,
			"repos/a.yaml":   header("repo") + "access: {teams: {platform: push, ghost: pull}}\n",
		}, []string{"repos/a.yaml:/access/teams/ghost: access.teams.ghost: " + msg}},
		{"teams.yaml empty manages no teams", map[string]string{
			"org/teams.yaml": header("teams") + "{}\n",
			"repos/a.yaml":   header("repo") + "access: {teams: {ghost: pull}}\n",
		}, []string{"repos/a.yaml:/access/teams/ghost: access.teams.ghost: " + msg}},
		{"teams.yaml absent", map[string]string{
			"repos/a.yaml": header("repo") + "access: {teams: {ghost: pull}}\n",
		}, nil},
		{"case differs only", map[string]string{
			"org/teams.yaml": teams,
			"repos/a.yaml":   header("repo") + "access: {teams: {Platform: push}}\n",
		}, nil},
		{"team only in defaults.yaml", map[string]string{
			"org/teams.yaml": teams,
			"defaults.yaml":  header("repo") + "access: {teams: {ghost: pull}}\n",
			"repos/a.yaml":   header("repo") + "description: a\n",
			"repos/b.yaml":   header("repo") + "description: b\n",
			"repos/c.yaml":   header("repo") + "archived: true\n",
		}, []string{
			"repos/a.yaml:/access/teams/ghost: access.teams.ghost: " + msg,
			"repos/b.yaml:/access/teams/ghost: access.teams.ghost: " + msg,
		}},
		{"archived repo", map[string]string{
			"org/teams.yaml": teams,
			"defaults.yaml":  header("repo") + "access: {teams: {ghost: pull}}\n",
			"repos/c.yaml":   header("repo") + "archived: true\n",
		}, nil},
		{"archived repo, team in its own file", map[string]string{
			"org/teams.yaml": teams,
			"repos/c.yaml":   header("repo") + "archived: true\naccess: {teams: {ghost: pull}}\n",
		}, []string{"repos/c.yaml:/access/teams/ghost: access.teams.ghost: " + msg}},
		{"repo null drops a defaults team", map[string]string{
			"org/teams.yaml": teams,
			"defaults.yaml":  header("repo") + "access: {teams: {ghost: pull}}\n",
			"repos/a.yaml":   header("repo") + "access: {teams: {ghost: null}}\n",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := problemStrings(t, writeDir(t, withCfg(tc.files)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
			for _, p := range probs {
				if p.Warning {
					t.Errorf("%s: a warning, want an error", p)
				}
			}
		})
	}
}

// custom_properties values are checked against org/custom-properties.yaml
// on the effective config: a select value outside allowed_values, a scalar
// for multi_select and an empty value are errors at the key's path. A
// defaults.yaml value nulled by the repo file is gone; a list of one for a
// single-value property is refused (the YAML must say what it means).
func TestSemantic_CustomPropertyValues(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"allowed": {map[string]string{
			"defaults.yaml":  header("repo") + "custom_properties: {tier: internal, team: platform}\n",
			"repos/ok.yaml":  header("repo") + "custom_properties: {tier: prod, langs: [go, dart], public_ok: false, docs: \"https://example.test\", team: null}\n",
			"repos/inh.yaml": header("repo") + "description: x\n",
		}, nil},
		"select value not allowed": {map[string]string{
			"repos/a.yaml": header("repo") + "custom_properties: {tier: dev}\n",
		}, []string{"repos/a.yaml:/custom_properties/tier: custom_properties.tier: dev is not one of prod, internal"}},
		"multi value not allowed": {map[string]string{
			"repos/a.yaml": header("repo") + "custom_properties: {langs: [go, rust]}\n",
		}, []string{"repos/a.yaml:/custom_properties/langs: custom_properties.langs: rust is not one of go, dart"}},
		"inherited value not allowed": {map[string]string{
			"defaults.yaml": header("repo") + "custom_properties: {tier: dev}\n",
			"repos/a.yaml":  header("repo") + "description: x\n",
			"repos/b.yaml":  header("repo") + "custom_properties: {tier: null}\n",
		}, []string{"repos/a.yaml:/custom_properties/tier: custom_properties.tier: dev is not one of prod, internal"}},
		"multi_select scalar": {map[string]string{
			"repos/a.yaml": header("repo") + "custom_properties: {langs: go}\n",
		}, []string{"repos/a.yaml:/custom_properties/langs: custom_properties.langs: multi_select takes a list"}},
		"single list of one": {map[string]string{
			"repos/a.yaml": header("repo") + "custom_properties: {tier: [prod]}\n",
		}, []string{"repos/a.yaml:/custom_properties/tier: custom_properties takes one value for a property that is not multi_select."}},
	} {
		t.Run(name, func(t *testing.T) {
			files := withCfg(tc.files)
			files["org/custom-properties.yaml"] = cpDefs
			got, _ := problemStrings(t, writeDir(t, files))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
		})
	}
}

// An empty value is refused by the schema (GitHub requires non-empty
// values; provider v6.13.0 validates StringIsNotEmpty).
func TestCustomPropertyEmptyValueRefused(t *testing.T) {
	for _, body := range []string{"custom_properties: {team: \"\"}\n", "custom_properties: {langs: []}\n", "custom_properties: {langs: [go, \"\"]}\n"} {
		files := repo(body)
		files["org/custom-properties.yaml"] = cpDefs
		probs := tree(t, files)
		if len(probs) == 0 || !strings.HasPrefix(probs[0].Path, "/custom_properties/") || probs[0].Warning {
			t.Errorf("%q: problems %+v, want an error under /custom_properties", body, probs)
		}
	}
}

// Custom properties are org-only: for a kind user config repo,
// custom_properties in defaults.yaml (with or without a repo file) and
// org/custom-properties.yaml are errors.
func TestSemantic_CustomPropertiesUserOwner(t *testing.T) {
	dir := writeDir(t, map[string]string{
		"github-yaml.yaml":           cfgKind("user"),
		"defaults.yaml":              header("repo") + "custom_properties: {team: platform}\n",
		"org/custom-properties.yaml": header("custom-properties") + "team: {value_type: string}\n",
	})
	got, _ := problemStrings(t, dir)
	want := []string{
		"defaults.yaml:/custom_properties: custom_properties is only allowed for org owners.",
		"org/custom-properties.yaml:: custom properties are only allowed for org owners",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
}

// org/rulesets.yaml (orgs only): repositories takes exactly one of
// properties or names, and a property condition names only properties
// org/custom-properties.yaml defines, spelled exactly as the file spells
// them (GitHub matches a condition's property name exactly: verified against
// the GitHub REST API on 2026-12-05, a condition naming "PROJECT" for a
// property defined as "project" returned 422 "Invalid property 'PROJECT'
// with source 'custom'"), with values a select or true_false property
// allows. Each problem is at the key's path.
func TestSemantic_OrgRulesets(t *testing.T) {
	ok := "  repositories: {properties: {include: [{name: tier, values: [prod]}]}}\n"
	sel := func(include, exclude string) string {
		s := "main:\n  repositories: {properties: {include: [" + include + "]"
		if exclude != "" {
			s += ", exclude: [" + exclude + "]"
		}
		return s + "}}\n"
	}
	const at = "org/rulesets.yaml:/main/repositories/properties/"
	for name, tc := range map[string]struct {
		body   string
		noDefs bool
		kind   string
		want   []string
	}{
		"property selection":          {body: "main:\n" + ok},
		"name selection":              {body: "main:\n  repositories: {names: {include: [\"~ALL\"]}}\n"},
		"string and url any value":    {body: sel(`{name: team, values: [anything]}, {name: docs, values: ["https://example.test"]}`, "")},
		"multi_select and true_false": {body: sel(`{name: langs, values: [go]}, {name: public_ok, values: ["true"]}`, "")},
		// A list in the order GitHub keeps: not sorted, and not refused.
		"any order": {body: sel("{name: tier, values: [internal, prod]}, {name: langs, values: [go]}", "{name: team, values: [b, a]}")},
		"both selectors": {body: "main:\n  repositories: {properties: {include: [{name: tier, values: [prod]}]}, names: {include: [a]}}\n",
			want: []string{"org/rulesets.yaml:/main/repositories: repositories takes exactly one of properties or names"}},
		"neither selector": {body: "main:\n  repositories: {}\n",
			want: []string{"org/rulesets.yaml:/main/repositories: repositories takes exactly one of properties or names"}},
		"property in another case": {body: sel("{name: TIER, values: [prod]}", "{name: Team, values: [x]}"),
			want: []string{
				at + "exclude/0/name: Team differs only in case from team; spell it as in org/custom-properties.yaml",
				at + "include/0/name: TIER differs only in case from tier; spell it as in org/custom-properties.yaml",
			}},
		"undefined property": {body: sel("{name: owner, values: [jdoe]}", ""),
			want: []string{at + "include/0/name: owner is not defined in org/custom-properties.yaml"}},
		"undefined property in exclude": {body: sel("{name: tier, values: [prod]}", "{name: owner, values: [jdoe]}"),
			want: []string{at + "exclude/0/name: owner is not defined in org/custom-properties.yaml"}},
		"value outside allowed_values": {body: sel("{name: tier, values: [prod, dev]}, {name: langs, values: [rust]}", ""),
			want: []string{
				at + "include/0/values: dev is not one of prod, internal",
				at + "include/1/values: rust is not one of go, dart",
			}},
		"true_false value": {body: sel(`{name: public_ok, values: ["yes"]}`, ""),
			want: []string{at + "include/0/values: yes is not one of true, false"}},
		"duplicate property": {body: sel("{name: tier, values: [prod]}, {name: langs, values: [go]}, {name: tier, values: [internal]}", "{name: team, values: [a]}, {name: team, values: [b]}"),
			want: []string{
				at + "exclude/1/name: team is listed more than once in exclude",
				at + "include/2/name: tier is listed more than once in include",
			}},
		"no custom-properties.yaml": {body: "main:\n" + ok, noDefs: true,
			want: []string{"org/rulesets.yaml:/main/repositories/properties: a property condition needs org/custom-properties.yaml, which defines the properties it names"}},
		"no custom-properties.yaml, name selection": {body: "main:\n  repositories: {names: {include: [a]}}\n", noDefs: true},
		"required_checks without checks": {body: "main:\n" + ok + "  rules: {required_checks: {strict: true}}\n",
			want: []string{"org/rulesets.yaml:/main/rules/required_checks: rules.required_checks needs at least one entry in checks"}},
		"kind user": {body: "main:\n" + ok, kind: "user",
			want: []string{"org/rulesets.yaml:: org rulesets are only allowed for org owners"}},
	} {
		t.Run(name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "org"
			}
			files := map[string]string{
				"github-yaml.yaml":  cfgKind(kind),
				"org/rulesets.yaml": header("org-rulesets") + tc.body,
			}
			if !tc.noDefs && kind == "org" {
				files["org/custom-properties.yaml"] = cpDefs
			}
			got, _ := problemStrings(t, writeDir(t, files))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
		})
	}
}

// org.yaml oidc: every custom_properties name is defined in
// org/custom-properties.yaml, spelled exactly as it spells it (a missing
// file is refused), and listed once; a subject claim key is listed once,
// and a repo_property_<name> key names a property oidc.custom_properties
// includes (GitHub puts only included properties in the token). Orgs only.
func TestSemantic_OIDC(t *testing.T) {
	const at = "org/org.yaml:/oidc/"
	for name, tc := range map[string]struct {
		body   string
		noDefs bool
		kind   string
		want   []string
	}{
		"valid":                             {body: "oidc:\n  custom_properties: [tier, team]\n  subject_claims: [repo, repo_property_tier, context]\n"},
		"subject without custom_properties": {body: "oidc:\n  subject_claims: [repo, context]\n", noDefs: true},
		"empty inclusion list":              {body: "oidc:\n  custom_properties: []\n"},
		"undefined property": {body: "oidc:\n  custom_properties: [tier, owner]\n",
			want: []string{at + "custom_properties/1: owner is not defined in org/custom-properties.yaml"}},
		"property in another case": {body: "oidc:\n  custom_properties: [Tier]\n",
			want: []string{at + "custom_properties/0: Tier differs only in case from tier; spell it as in org/custom-properties.yaml"}},
		"duplicate property": {body: "oidc:\n  custom_properties: [tier, team, tier]\n",
			want: []string{at + "custom_properties/2: tier is listed more than once"}},
		"no custom-properties.yaml": {body: "oidc:\n  custom_properties: [tier]\n", noDefs: true,
			want: []string{at + "custom_properties: oidc.custom_properties needs org/custom-properties.yaml, which defines the properties it names"}},
		"duplicate claim key": {body: "oidc:\n  subject_claims: [repo, context, repo]\n",
			want: []string{at + "subject_claims/2: repo is listed more than once"}},
		"repo_property not included": {body: "oidc:\n  custom_properties: [team]\n  subject_claims: [repo, repo_property_tier]\n",
			want: []string{at + "subject_claims/1: repo_property_tier names tier, which oidc.custom_properties does not include; properties included at the enterprise level are not supported in subject_claims yet"}},
		"repo_property without custom_properties": {body: "oidc:\n  subject_claims: [repo_property_tier]\n",
			want: []string{at + "subject_claims/0: repo_property_tier names tier, which oidc.custom_properties does not include; properties included at the enterprise level are not supported in subject_claims yet"}},
		"kind user": {body: "oidc:\n  subject_claims: [repo]\n", kind: "user", noDefs: true,
			want: []string{"org/org.yaml:/oidc: oidc is only allowed for org owners"}},
	} {
		t.Run(name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "org"
			}
			files := map[string]string{
				"github-yaml.yaml": cfgKind(kind),
				"org/org.yaml":     header("org") + tc.body,
			}
			if !tc.noDefs {
				files["org/custom-properties.yaml"] = cpDefs
			}
			got, _ := problemStrings(t, writeDir(t, files))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
		})
	}
}

// semanticErrors returns the non-warning problems of Semantic.
func semanticErrors(dir string) []Problem {
	var out []Problem
	for _, p := range Semantic(dir, Options{}) {
		if !p.Warning {
			out = append(out, p)
		}
	}
	return out
}

// dependabot/<n>.yaml needs repos/<n>.yaml; without it the override is an
// orphan, also when there is no repos/ directory at all.
func TestSemantic_DependabotOrphan(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"other repo": {"repos/demo.yaml": header("repo"), "dependabot/ghost.yaml": header("dependabot-repo")},
		"no repos/":  {"dependabot/ghost.yaml": header("dependabot-repo")},
	} {
		t.Run(name, func(t *testing.T) {
			p := only(t, semanticErrors(writeDir(t, withCfg(files))))
			want := "no repos/ghost.yaml: a Dependabot override needs its repository file; delete it, or add repos/ghost.yaml"
			if p.File != "dependabot/ghost.yaml" || p.Message != want {
				t.Fatalf("problem %+v", p)
			}
		})
	}
}

// The override name matches repos/<n>.yaml exactly: dependabot/Demo.yaml
// does not apply to repos/demo.yaml on any disk. The two names sit in
// different directories, so this runs on a case-insensitive disk too.
func TestSemantic_DependabotOverrideCaseMismatch(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"repos/demo.yaml":      header("repo"),
		"dependabot/Demo.yaml": header("dependabot-repo"),
	}))
	p := only(t, semanticErrors(dir))
	if p.File != "dependabot/Demo.yaml" || !strings.Contains(p.Message, "repos/demo.yaml") || !strings.Contains(p.Message, "only in case") {
		t.Fatalf("problem %+v", p)
	}
}

// A repository configured in both places is one error, on the override file,
// whether or not it selects an ecosystem.
func TestSemantic_DependabotBothPlaces(t *testing.T) {
	policy := header("dependabot-policy") + "ecosystems:\n  gomod:\n    - directory: /\n      schedule: {interval: weekly}\n" +
		"repositories:\n  demo:\n    labels: {}\n"
	for name, body := range map[string]string{
		"selects nothing": "description: demo\n",
		"selects gomod":   "dependabot: {ecosystems: [gomod]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeDir(t, withCfg(map[string]string{
				"dependabot-policy.yaml": policy,
				"repos/demo.yaml":        header("repo") + body,
				"dependabot/demo.yaml":   header("dependabot-repo") + "labels: {}\n",
			}))
			p := only(t, semanticErrors(dir))
			want := "dependabot/demo.yaml and dependabot-policy.yaml repositories.demo both configure demo; keep one (github-yaml upgrade moves repositories entries into dependabot/)"
			if p.File != "dependabot/demo.yaml" || p.Message != want {
				t.Fatalf("problem %+v, want %q on dependabot/demo.yaml", p, want)
			}
		})
	}
}

// A non-empty repositories is deprecated: a warning on the key. An empty one
// is not.
func TestSemantic_DependabotRepositoriesDeprecated(t *testing.T) {
	find := func(repositories string) []Problem {
		dir := writeDir(t, withCfg(map[string]string{
			"dependabot-policy.yaml": header("dependabot-policy") + repositories,
			"repos/demo.yaml":        header("repo"),
		}))
		var out []Problem
		for _, p := range Semantic(dir, Options{}) {
			if p.File == "dependabot-policy.yaml" {
				out = append(out, p)
			}
		}
		return out
	}
	p := only(t, find("repositories:\n  demo:\n    labels: {}\n"))
	want := "repositories is deprecated since v0.8.0 and will be removed in a later release; move each entry to dependabot/<repo>.yaml, or run github-yaml upgrade"
	if p.Path != "/repositories" || !p.Warning || p.Message != want {
		t.Fatalf("problem %+v, want warning %q on /repositories", p, want)
	}
	if got := find("repositories: {}\n"); len(got) != 0 {
		t.Fatalf("repositories: {} gives %+v, want none", got)
	}
}

// dependabot/.yaml names no repository: an error, never an orphan with an
// empty name.
func TestSemantic_DependabotFileWithoutName(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"repos/demo.yaml":  header("repo"),
		"dependabot/.yaml": header("dependabot-repo"),
	}))
	p := only(t, semanticErrors(dir))
	if p.File != "dependabot/.yaml" || strings.Contains(p.Message, "repos/.yaml") {
		t.Fatalf("problem %+v", p)
	}
}
