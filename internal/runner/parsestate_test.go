package runner

import "testing"

// An s3 backend with no object at the key answers `tofu state pull` with an
// empty state document (no lineage, serial 0, no resources), not with empty
// output: both are "no state". A document with a lineage, or with resources,
// is a state; one without a lineage but with resources is still refused.
func TestParseState_EmptyBackendDocument(t *testing.T) {
	empty := []byte(`{"version":4,"terraform_version":"1.13.11","serial":0,"lineage":"","outputs":{},"resources":[],"check_results":null}`)
	if st, err := parseState(empty); err != nil || st != nil {
		t.Fatalf("empty s3 document: got %v, %v; want nil, nil", st, err)
	}
	if st, err := parseState([]byte("\n")); err != nil || st != nil {
		t.Fatalf("empty output: got %v, %v", st, err)
	}
	real := []byte(`{"version":4,"serial":3,"lineage":"abc","resources":[]}`)
	if st, err := parseState(real); err != nil || st == nil || st.Lineage != "abc" {
		t.Fatalf("real state: got %v, %v", st, err)
	}
	bad := []byte(`{"version":4,"serial":0,"lineage":"","resources":[{"mode":"managed","type":"github_repository","name":"this"}]}`)
	if _, err := parseState(bad); err == nil {
		t.Fatal("resources without a lineage: want an error")
	}
	if _, err := parseState([]byte("not json")); err == nil {
		t.Fatal("garbage: want an error")
	}
}
