package scaffold

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// evalExpr evaluates the subset of the GitHub Actions expression language
// the scaffolded workflows use in `if:` and `environment:`: literals
// (single-quoted strings, true, false, null, numbers), context paths
// (a.b.c, looked up in ctx; a missing path is null), !, ==, !=, && and ||
// with GitHub's semantics (&& and || return an operand; == compares strings
// case-insensitively and coerces other mixed types to numbers), and
// parentheses. A surrounding ${{ }} is stripped. Anything else is an error,
// so a workflow that grows a construct this does not know fails the test
// instead of being misread.
func evalExpr(src string, ctx map[string]any) (any, error) {
	s := strings.TrimSpace(src)
	if t, ok := strings.CutPrefix(s, "${{"); ok {
		t, ok = strings.CutSuffix(t, "}}")
		if !ok {
			return nil, fmt.Errorf("unterminated ${{ in %q", src)
		}
		s = t
	}
	p := &exprParser{src: s, ctx: ctx}
	p.next()
	v, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.tok != "" {
		return nil, fmt.Errorf("unexpected %q in %q", p.tok, src)
	}
	return v, nil
}

type exprParser struct {
	src string
	pos int
	tok string
	ctx map[string]any
}

func (p *exprParser) next() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
	if p.pos >= len(p.src) {
		p.tok = ""
		return
	}
	rest := p.src[p.pos:]
	for _, op := range []string{"&&", "||", "==", "!=", "(", ")", "!"} {
		if strings.HasPrefix(rest, op) {
			p.tok = op
			p.pos += len(op)
			return
		}
	}
	if rest[0] == '\'' {
		end := 1
		for end < len(rest) {
			if rest[end] == '\'' {
				if end+1 < len(rest) && rest[end+1] == '\'' {
					end += 2
					continue
				}
				break
			}
			end++
		}
		p.tok = rest[:end+1]
		p.pos += end + 1
		return
	}
	end := 0
	for end < len(rest) && (unicode.IsLetter(rune(rest[end])) || unicode.IsDigit(rune(rest[end])) || strings.ContainsRune("._-[]", rune(rest[end]))) {
		end++
	}
	if end == 0 {
		p.tok = rest[:1]
		p.pos++
		return
	}
	p.tok = rest[:end]
	p.pos += end
}

func (p *exprParser) or() (any, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.tok == "||" {
		p.next()
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		if !truthy(l) {
			l = r
		}
	}
	return l, nil
}

func (p *exprParser) and() (any, error) {
	l, err := p.cmp()
	if err != nil {
		return nil, err
	}
	for p.tok == "&&" {
		p.next()
		r, err := p.cmp()
		if err != nil {
			return nil, err
		}
		if truthy(l) {
			l = r
		}
	}
	return l, nil
}

func (p *exprParser) cmp() (any, error) {
	l, err := p.unary()
	if err != nil {
		return nil, err
	}
	for p.tok == "==" || p.tok == "!=" {
		op := p.tok
		p.next()
		r, err := p.unary()
		if err != nil {
			return nil, err
		}
		eq := looseEqual(l, r)
		l = eq == (op == "==")
	}
	return l, nil
}

func (p *exprParser) unary() (any, error) {
	if p.tok == "!" {
		p.next()
		v, err := p.unary()
		if err != nil {
			return nil, err
		}
		return !truthy(v), nil
	}
	return p.primary()
}

func (p *exprParser) primary() (any, error) {
	t := p.tok
	switch {
	case t == "":
		return nil, fmt.Errorf("unexpected end of %q", p.src)
	case t == "(":
		p.next()
		v, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.tok != ")" {
			return nil, fmt.Errorf("missing ) in %q", p.src)
		}
		p.next()
		return v, nil
	case strings.HasPrefix(t, "'"):
		p.next()
		return strings.ReplaceAll(t[1:len(t)-1], "''", "'"), nil
	case t == "true", t == "false":
		p.next()
		return t == "true", nil
	case t == "null":
		p.next()
		return nil, nil
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil {
		p.next()
		return f, nil
	}
	if !unicode.IsLetter(rune(t[0])) || strings.ContainsAny(t, "[]") {
		return nil, fmt.Errorf("unsupported token %q in %q", t, p.src)
	}
	p.next()
	if p.tok == "(" {
		// A zero-argument status function (always, cancelled, …) is known
		// only when the context gives its value under the key "()".
		fns, _ := p.ctx["()"].(map[string]any)
		v, ok := fns[t]
		if !ok {
			return nil, fmt.Errorf("function calls (%s) are not supported in %q", t, p.src)
		}
		p.next()
		if p.tok != ")" {
			return nil, fmt.Errorf("%s takes no arguments in %q", t, p.src)
		}
		p.next()
		return v, nil
	}
	var cur any = p.ctx
	for _, part := range strings.Split(t, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, nil
		}
		cur = m[part]
	}
	return cur, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0 && !math.IsNaN(x)
	}
	return true
}

func toNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return 0
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return math.NaN()
		}
		return f
	}
	return math.NaN()
}

func looseEqual(a, b any) bool {
	as, aok := a.(string)
	bs, bok := b.(string)
	if aok && bok {
		return strings.EqualFold(as, bs)
	}
	if a == nil && b == nil {
		return true
	}
	ab, aIsB := a.(bool)
	bb, bIsB := b.(bool)
	if aIsB && bIsB {
		return ab == bb
	}
	return toNumber(a) == toNumber(b)
}

func TestEvalExpr(t *testing.T) {
	ctx := map[string]any{"a": map[string]any{"b": "Main", "t": true}}
	for src, want := range map[string]any{
		"a.b == 'main'":                      true,
		"a.missing == true":                  false,
		"a.t == true":                        true,
		"${{ a.b != 'x' && 'yes' || 'no' }}": "yes",
		"${{ a.b == 'x' && 'yes' || 'no' }}": "no",
		"!(a.t) || a.missing":                nil,
		"(a.b == 'Main') && (a.t || false)":  true,
		"'it''s' == 'IT''S'":                 true,
	} {
		got, err := evalExpr(src, ctx)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
	for _, bad := range []string{"always()", "a.b ==", "a.b[0]", "a > b"} {
		if _, err := evalExpr(bad, ctx); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	// Status functions come from the context's "()" key.
	fctx := map[string]any{"a": ctx["a"], "()": map[string]any{"always": true, "cancelled": false}}
	for src, want := range map[string]any{
		"always() && a.t":            true,
		"${{ !cancelled() && a.t }}": true,
		"cancelled() || a.b":         "Main",
	} {
		got, err := evalExpr(src, fctx)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
	for _, bad := range []string{"success()", "always(a.t)"} {
		if _, err := evalExpr(bad, fctx); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
