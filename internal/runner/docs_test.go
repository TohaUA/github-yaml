package runner

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestReasonDocs_CoverEveryReason: ReasonDocs lists every --classify reason,
// in the order ClassifyStack reports them, then unreadable, each with a
// meaning.
func TestReasonDocs_CoverEveryReason(t *testing.T) {
	want := append(slices.Clone(reasonOrder), ReasonUnreadable)
	var got []string
	for _, d := range ReasonDocs() {
		got = append(got, d.Token)
		if strings.TrimSpace(d.Meaning) == "" {
			t.Errorf("reason %q has no meaning", d.Token)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ReasonDocs tokens = %v, want %v", got, want)
	}
	if gaps := reasonDocGaps(want, ReasonDocs()); len(gaps) != 0 {
		t.Fatalf("reasonDocGaps = %v, want none", gaps)
	}
}

// TestReasonDocs_MissingIsReported: the gap check can fail.
func TestReasonDocs_MissingIsReported(t *testing.T) {
	var docs []ReasonDoc
	for _, d := range ReasonDocs() {
		if d.Token != ReasonSelf {
			docs = append(docs, d)
		}
	}
	if got := reasonDocGaps(reasonOrder, docs); !slices.Equal(got, []string{"self"}) {
		t.Fatalf("reasonDocGaps without self = %v, want [self]", got)
	}
}

// TestGateDocs_MatchCheckRequire: every documented gate is one CheckRequire
// knows, and the documented gates are exactly the Require* constants of
// retry.go.
func TestGateDocs_MatchCheckRequire(t *testing.T) {
	var names []string
	for _, g := range GateDocs() {
		names = append(names, g.Name)
		if _, reason := CheckRequire(g.Name, Result{}); strings.HasPrefix(reason, "unknown gate") {
			t.Errorf("gate %q: CheckRequire says %q", g.Name, reason)
		}
		if strings.TrimSpace(g.Passes) == "" || strings.TrimSpace(g.FailsOn) == "" {
			t.Errorf("gate %q: Passes and FailsOn must be set", g.Name)
		}
	}
	if _, reason := CheckRequire("nope", Result{}); !strings.HasPrefix(reason, "unknown gate") {
		t.Fatalf(`CheckRequire("nope") = %q, want an unknown gate`, reason)
	}

	f, err := parser.ParseFile(token.NewFileSet(), "retry.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var consts []string
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Require") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("retry.go: %s is not a string literal", n.Name)
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				consts = append(consts, v)
			}
		}
	}
	if len(consts) == 0 {
		t.Fatal("retry.go: no Require* constants found")
	}
	slices.Sort(consts)
	slices.Sort(names)
	if !slices.Equal(names, consts) {
		t.Fatalf("GateDocs names = %v, Require* constants of retry.go = %v", names, consts)
	}
}

// TestGateDocs_FailsOnQuotesCheckRequire: every part CheckRequire can name
// for a gate appears in that gate's FailsOn, and the creates-repo text says
// it is for plan only, as checkRequireValue enforces.
func TestGateDocs_FailsOnQuotesCheckRequire(t *testing.T) {
	everything := Result{
		CreatesRepo: true,
		Unmanaged:   []string{"rulesets[a]"},
		Offending:   []string{"x.y"},
		Changes:     []string{"a.b (import)", "c.d (delete)", "e.f (update)"},
		APIChanges:  []string{"community.k"},
	}
	parts := map[string]string{}
	for _, req := range []string{RequireAdoptClean, RequireNoChanges, RequireCreatesRepo} {
		res := everything
		if req == RequireCreatesRepo {
			res.CreatesRepo = false
		}
		_, reason := CheckRequire(req, res)
		parts[req] = reason
	}
	digits := strings.NewReplacer("1", "<n>", "2", "<n>", "3", "<n>")
	for _, g := range GateDocs() {
		reason, ok := parts[g.Name]
		if !ok {
			t.Fatalf("gate %q not exercised", g.Name)
		}
		for _, p := range strings.Split(reason, "; ") {
			if want := digits.Replace(p); !strings.Contains(g.FailsOn, "`"+want+"`") {
				t.Errorf("gate %q: FailsOn %q does not quote `%s`", g.Name, g.FailsOn, want)
			}
		}
	}
	if checkRequireValue(RequireCreatesRepo, false) == nil {
		t.Fatal("checkRequireValue accepts creates-repo for plan-all; update GateDocs")
	}
	for _, g := range GateDocs() {
		if g.Name == RequireCreatesRepo && !strings.Contains(g.Passes, "`plan` only") {
			t.Errorf("creates-repo Passes %q does not say `plan` only", g.Passes)
		}
	}
}
