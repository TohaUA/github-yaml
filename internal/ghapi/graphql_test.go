package ghapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGraphQLRefusesMutations(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := New(srv.URL, "secret-token")
	for _, q := range []string{
		"mutation { deleteRepository(input:{}) { clientMutationId } }",
		"  \n\tmutation X { a }",
		"# comment\nmutation{a}",
		"subscription { a }",
		"fragment F on Repository { name } mutation { addStar(input:{}) { clientMutationId } }",
		"query Q { viewer { login } }\nmutation M { a }",
	} {
		err := c.GraphQL(context.Background(), q, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "mutation") {
			t.Errorf("%q: err = %v, want a refusal", q, err)
		}
	}
	// Fail closed: a query the guard cannot tokenise is refused too.
	for _, q := range []string{
		// The reviewer's case: `\"""` is an escape inside a block string, so
		// the block ends at the next `"""` and a mutation follows.
		`fragment F on Mutation { addStar(input: {starrableId: "R_x", clientMutationId: """\""""""" }) { clientMutationId } } mutation { ...F }`,
		`query { a(x: """\""" """) } mutation { b }`,
		`query { a(x: "unterminated) } mutation { b }`,
		`query { a(x: """unterminated) } mutation { b }`,
		`query { a(x: "ends in a backslash\`,
		`query { a(x: "a\nb") }` + "\n" + `mutation { b }`,
	} {
		if err := c.GraphQL(context.Background(), q, nil, nil); err == nil {
			t.Errorf("%q: not refused", q)
		}
	}
	if calls != 0 {
		t.Fatalf("a refused query reached the server (%d calls)", calls)
	}
	for _, q := range []string{
		`query { a(x: """ \""" mutation { b } """) { c } }`,
		`query { a(x: "\" mutation { b }") { c } }`,
		`query { a(x: """""") }`,
		"query { mutationCount }", "{ viewer { login } }", "mutationish { a }",
		"query { a(note: \"mutation\") { b } }", "# mutation\nquery { a }",
		"query($mutation: String) { a(x: $mutation) }", "query { mutation { a } }",
	} {
		if isMutation(q) {
			t.Errorf("%q was taken for a mutation", q)
		}
	}
}

func TestGraphQLPostsQueryAndDecodesData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("%s %s auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Variables["owner"] != "acme-org" || !strings.HasPrefix(body.Query, "query") {
			t.Errorf("body %+v", body)
		}
		_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"jdoe"}}}`))
	}))
	defer srv.Close()
	var out struct {
		Viewer struct{ Login string } `json:"viewer"`
	}
	err := New(srv.URL, "secret-token").GraphQL(context.Background(), "query($owner:String!){viewer{login}}", map[string]any{"owner": "acme-org"}, &out)
	if err != nil || out.Viewer.Login != "jdoe" {
		t.Fatalf("err %v out %+v", err, out)
	}
}

func TestGraphQLErrorsNeverContainToken(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{200, `{"data":null,"errors":[{"message":"bad credentials secret-token"}]}`},
		{401, `{"message":"Bad credentials for secret-token"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		err := New(srv.URL, "secret-token").GraphQL(context.Background(), "{ viewer { login } }", nil, nil)
		srv.Close()
		if err == nil {
			t.Fatalf("%d: no error", tc.status)
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Errorf("%d: error leaks the token: %v", tc.status, err)
		}
	}
}
