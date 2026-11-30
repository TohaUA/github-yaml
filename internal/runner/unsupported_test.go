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
	for _, c := range []struct {
		name           string
		base, live     []string
		added, removed []string
	}{
		{"baseline unreadable, live known", []string{secretsUnreadable}, []string{secretsKnown}, nil, nil},
		{"baseline known, live unreadable", []string{secretsKnown}, []string{secretsUnreadable}, nil, nil},
		{"env baseline unreadable, live known", []string{envSecretsUnread}, []string{envSecretsKnown}, nil, nil},
		{"env baseline known, live unreadable", []string{envVariablesKnown}, []string{envVariablesUnread}, nil, nil},
		{"baseline unreadable, live has no line", []string{hooksUnreadable}, nil, nil, nil},
		{"live unreadable, baseline has no line", nil, []string{hooksUnreadable}, nil, nil},
		{"unreadable both sides, other status", []string{secretsUnreadable},
			[]string{"repos/x: actions secrets: not readable with this token (HTTP 404 Not Found)"}, nil, nil},
		{"webhook counts differ", []string{hooksKnown}, []string{hooksKnown2}, []string{hooksKnown2}, []string{hooksKnown}},
		{"env secrets counts differ", []string{envSecretsKnown}, []string{envSecretsKnown2}, []string{envSecretsKnown2}, []string{envSecretsKnown}},
		{"known line gone", []string{hooksKnown}, nil, nil, []string{hooksKnown}},
		{"known line new", nil, []string{hooksKnown}, []string{hooksKnown}, nil},
		// An unreadable count hides only its own key: other lines of the
		// same environment still compare.
		{"unreadable env secrets does not hide env variables", []string{envSecretsUnread, envVariablesKnown}, []string{envSecretsKnown},
			nil, []string{envVariablesKnown}},
		{"same", []string{hooksKnown, secretsKnown}, []string{secretsKnown, hooksKnown}, nil, nil},
	} {
		added, removed := DiffUnsupported(c.base, c.live)
		if !slices.Equal(added, c.added) || !slices.Equal(removed, c.removed) {
			t.Errorf("%s: added %q removed %q; want %q, %q", c.name, added, removed, c.added, c.removed)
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
