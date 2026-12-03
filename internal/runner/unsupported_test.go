package runner

import (
	"slices"
	"testing"
)

// The count lines and their `not readable` twins, as internal/export writes
// them (repo.go environmentCounts and secretsAndHooks, org.go unmodeled,
// fetch.go unreadable).
const (
	secretsKnown       = "repos/x: actions secrets: 2 (values are never read; not managed)"
	secretsUnreadable  = "repos/x: actions secrets: not readable with this token (HTTP 403 Forbidden)"
	hooksKnown         = "repos/x: webhooks: 1 (not managed)"
	hooksKnown2        = "repos/x: webhooks: 2 (not managed)"
	hooksUnreadable    = "repos/x: webhooks: not readable with this token (HTTP 404 Not Found)"
	envSecretsKnown    = "repos/x: environment prod: secrets: 1 (values are never read; not managed)"
	envSecretsKnown2   = "repos/x: environment prod: secrets: 3 (values are never read; not managed)"
	envSecretsUnread   = "repos/x: environment prod secrets: not readable with this token (HTTP 403 Forbidden)"
	envVariablesKnown  = "repos/x: environment prod: variables: 4 (not managed)"
	envVariablesUnread = "repos/x: environment prod variables: not readable with this token (HTTP 403 Forbidden)"
)

func TestUnsupportedKey(t *testing.T) {
	for _, c := range []struct {
		line, key  string
		unreadable bool
	}{
		{secretsKnown, "repos/x: actions secrets", false},
		{secretsUnreadable, "repos/x: actions secrets", true},
		{hooksKnown, "repos/x: webhooks", false},
		{hooksUnreadable, "repos/x: webhooks", true},
		{envSecretsKnown, "repos/x: environment prod secrets", false},
		{envSecretsUnread, "repos/x: environment prod secrets", true},
		{envVariablesKnown, "repos/x: environment prod variables", false},
		{envVariablesUnread, "repos/x: environment prod variables", true},
		{"repos/x: environment prod: can_admins_bypass false is not modeled", "repos/x: environment prod", false},
		{"org: org webhooks: 1 (not managed)", "org: org webhooks", false},
		{"org: org webhooks: not readable with this token (HTTP 403 Forbidden)", "org: org webhooks", true},
		{"repos/x: community.private_vulnerability_reporting: not readable (boom)", "repos/x: community.private_vulnerability_reporting", true},
		{"repos/x: community.code_scanning_default_setup: not available without Advanced Security (HTTP 403 Forbidden)", "repos/x: community.code_scanning_default_setup", false},
		{"repos/x: community.code_scanning_default_setup: not readable with this token (HTTP 403 Forbidden)", "repos/x: community.code_scanning_default_setup", true},
		{"repos/x: pages: not managed (adopt via github_repository_pages later)", "repos/x: pages", false},
		{"repos/x: merge.squash_merge_commit_title: not returned for this token (x)", "repos/x: merge.squash_merge_commit_title", false},
	} {
		key, unreadable := UnsupportedKey(c.line)
		if key != c.key || unreadable != c.unreadable {
			t.Errorf("UnsupportedKey(%q) = %q, %v; want %q, %v", c.line, key, unreadable, c.key, c.unreadable)
		}
	}
}

func TestDiffUnsupported_UnreadableIsUnknown(t *testing.T) {
	const (
		secretsKey = "repos/x: actions secrets"
		hooksKey   = "repos/x: webhooks"
		envSecKey  = "repos/x: environment prod secrets"
		envVarKey  = "repos/x: environment prod variables"
	)
	for _, c := range []struct {
		name           string
		base, live     []string
		added, removed []string
		skipped        []string // keys either side could not read
	}{
		{"baseline unreadable, live known", []string{secretsUnreadable}, []string{secretsKnown}, nil, nil, []string{secretsKey}},
		{"baseline known, live unreadable", []string{secretsKnown}, []string{secretsUnreadable}, nil, nil, []string{secretsKey}},
		{"env baseline unreadable, live known", []string{envSecretsUnread}, []string{envSecretsKnown}, nil, nil, []string{envSecKey}},
		{"env baseline known, live unreadable", []string{envVariablesKnown}, []string{envVariablesUnread}, nil, nil, []string{envVarKey}},
		{"baseline unreadable, live has no line", []string{hooksUnreadable}, nil, nil, nil, []string{hooksKey}},
		{"live unreadable, baseline has no line", nil, []string{hooksUnreadable}, nil, nil, []string{hooksKey}},
		// One key, however many sides record it as unreadable.
		{"unreadable both sides, other status", []string{secretsUnreadable},
			[]string{"repos/x: actions secrets: not readable with this token (HTTP 404 Not Found)"}, nil, nil, []string{secretsKey}},
		{"webhook counts differ", []string{hooksKnown}, []string{hooksKnown2}, []string{hooksKnown2}, []string{hooksKnown}, nil},
		{"env secrets counts differ", []string{envSecretsKnown}, []string{envSecretsKnown2}, []string{envSecretsKnown2}, []string{envSecretsKnown}, nil},
		{"known line gone", []string{hooksKnown}, nil, nil, []string{hooksKnown}, nil},
		{"known line new", nil, []string{hooksKnown}, []string{hooksKnown}, nil, nil},
		// An unreadable count hides only its own key: other lines of the
		// same environment still compare.
		{"unreadable env secrets does not hide env variables", []string{envSecretsUnread, envVariablesKnown}, []string{envSecretsKnown},
			nil, []string{envVariablesKnown}, []string{envSecKey}},
		{"skipped keys are sorted", []string{hooksUnreadable, secretsKnown}, []string{hooksKnown, secretsUnreadable},
			nil, nil, []string{secretsKey, hooksKey}},
		{"same", []string{hooksKnown, secretsKnown}, []string{secretsKnown, hooksKnown}, nil, nil, nil},
	} {
		added, removed, skipped := DiffUnsupported(c.base, c.live)
		if !slices.Equal(added, c.added) || !slices.Equal(removed, c.removed) {
			t.Errorf("%s: added %q removed %q; want %q, %q", c.name, added, removed, c.added, c.removed)
		}
		if !slices.Equal(skipped, c.skipped) {
			t.Errorf("%s: skipped %q; want %q", c.name, skipped, c.skipped)
		}
	}
}

func TestMergeUnsupported(t *testing.T) {
	for _, c := range []struct {
		name             string
		base, live, want []string
	}{
		{"known baseline kept when live unreadable", []string{secretsKnown}, []string{secretsUnreadable}, []string{secretsKnown}},
		{"known env baseline kept when live unreadable", []string{envSecretsKnown}, []string{envSecretsUnread}, []string{envSecretsKnown}},
		{"unreadable baseline replaced by live known", []string{secretsUnreadable}, []string{secretsKnown}, []string{secretsKnown}},
		{"unreadable baseline dropped when live has none", []string{hooksUnreadable}, nil, nil},
		{"unreadable live kept when baseline has no known line", nil, []string{hooksUnreadable}, []string{hooksUnreadable}},
		{"unreadable both sides takes live", []string{secretsUnreadable},
			[]string{"repos/x: actions secrets: not readable with this token (HTTP 404 Not Found)"},
			[]string{"repos/x: actions secrets: not readable with this token (HTTP 404 Not Found)"}},
		{"known lines follow live", []string{hooksKnown, envVariablesKnown}, []string{hooksKnown2}, []string{hooksKnown2}},
	} {
		got := MergeUnsupported(c.base, c.live)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q; want %q", c.name, got, c.want)
		}
	}
}

// OrphanedUnsupported is the baseline lines whose stack the config repo no
// longer has (an adopt PR closed unmerged), sorted; an `org:` line is kept
// when the stacks hold org.
func TestOrphanedUnsupported(t *testing.T) {
	const (
		goneB = "repos/gone: webhooks: 1 (not managed)"
		goneA = "repos/gone: actions secrets: 2 (values are never read; not managed)"
		other = "repos/other: webhooks: 3 (not managed)"
		org   = "org: webhooks: 1 (not managed)"
	)
	for _, c := range []struct {
		name         string
		base, stacks []string
		want         []string
	}{
		{"none", []string{hooksKnown, secretsKnown}, []string{"repos/x"}, nil},
		{"orphans among kept lines", []string{hooksKnown, goneB, other, goneA}, []string{"repos/x", "repos/other"}, []string{goneA, goneB}},
		{"org line kept for org stacks", []string{org, hooksKnown}, []string{"org", "repos/x"}, nil},
		{"org line orphaned without org", []string{org, hooksKnown}, []string{"repos/x"}, []string{org}},
		{"every line orphaned without stacks", []string{hooksKnown}, nil, []string{hooksKnown}},
		{"empty base", nil, []string{"repos/x"}, nil},
	} {
		if got := OrphanedUnsupported(c.base, c.stacks); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
