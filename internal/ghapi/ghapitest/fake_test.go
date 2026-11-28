package ghapitest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// TestFake_Redirect: a {"$redirect": path} route answers 301 to that path on
// the same server, and the client follows it to the target route, as GitHub
// does for a renamed or transferred repository.
func TestFake_Redirect(t *testing.T) {
	f, c := New(t, map[string]json.RawMessage{
		"/repos/o/A": json.RawMessage(`{"$redirect": "/repos/o/B"}`),
		"/repos/o/B": json.RawMessage(`{"name": "B", "full_name": "o/B"}`),
	})
	var got struct {
		Name string `json:"name"`
	}
	if err := c.Get(context.Background(), "/repos/o/A", &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "B" {
		t.Errorf("GET /repos/o/A decoded name %q, want B's body", got.Name)
	}
	req := f.Requested("/repos/o/")
	if !slices.Equal(req, []string{"GET /repos/o/A", "GET /repos/o/B"}) {
		t.Errorf("Requested = %q, want both paths", req)
	}
}
