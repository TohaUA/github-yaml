package runner

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

func newClient(e *env) *ghapi.Client { return ghapi.New(e.gh.srv.URL, "t") }

func fixNow(t *testing.T, s string) {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	old := now
	now = func() time.Time { return ts }
	t.Cleanup(func() { now = old })
}

type s3Fake struct {
	mu   sync.Mutex
	reqs []string // "METHOD path auth"
}

func (s *s3Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("X-Amz-Content-Sha256"))
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func forgetTree(t *testing.T, e *env) (*s3Fake, string, func() []string) {
	s3 := &s3Fake{}
	srv := httptest.NewServer(s3)
	t.Cleanup(srv.Close)
	cfg := tree(t, "org", srv.URL, orgFiles(map[string]string{
		"repos/demo.yaml":   "@repo description: d\n",
		"imports/demo.json": `{"repository":"demo"}`,
	}))
	keys := func() []string {
		var seq []string
		for _, c := range readCalls(t, e.tfLog) {
			switch c.sub() {
			case "init":
				for _, a := range c.args {
					if k, ok := strings.CutPrefix(a, "-backend-config=key="); ok {
						seq = append(seq, "init "+k)
					}
				}
			case "state":
				seq = append(seq, "state "+c.args[2])
			}
		}
		return seq
	}
	return s3, cfg.Dir, keys
}

func TestForgetWritesTombstone(t *testing.T) {
	for name, route := range map[string]func(e *env){
		"404": func(e *env) {},
		"redirect": func(e *env) {
			e.gh.routes["/repos/acme-org/demo"] = `{"name":"demo","full_name":"other-org/demo","owner":{"login":"other-org"}}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			fixNow(t, "2026-11-28T10:00:00Z")
			route(e)
			s3, dir, keys := forgetTree(t, e)
			cfg := loadCfg(t, dir)
			if err := Forget(cfg, "demo", "transferred", "other-org/demo"); err != nil {
				t.Fatal(err)
			}
			seq := keys()
			want := []string{
				"init github/acme-org/repos/demo.tfstate", "state pull",
				"init github/acme-org/forgotten/demo-2026-11-28.tfstate", "state list", "state push",
			}
			if len(seq) < len(want) || !slices.Equal(seq[:len(want)], want) {
				t.Fatalf("sequence %q\nwant prefix %q", seq, want)
			}
			if len(s3.reqs) != 1 || !strings.HasPrefix(s3.reqs[0], "DELETE /tf-state/github/acme-org/repos/demo.tfstate AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261128/main/s3/aws4_request") {
				t.Fatalf("s3 requests %q", s3.reqs)
			}
			tomb := string(mustRead(t, filepath.Join(dir, "forgotten", "demo.yaml")))
			for _, w := range []string{"forgotten_on: \"2026-11-28\"", "reason: transferred", "new_location: other-org/demo", "state_key: github/acme-org/forgotten/demo-2026-11-28.tfstate"} {
				if !strings.Contains(tomb, w) {
					t.Errorf("tombstone lacks %q:\n%s", w, tomb)
				}
			}
			for _, f := range []string{"repos/demo.yaml", "imports/demo.json"} {
				if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
					t.Errorf("%s still there", f)
				}
			}
		})
	}
}

func TestForgetRefusesWhileRepoResolves(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/acme-org/demo"] = `{"name":"demo","full_name":"acme-org/demo","owner":{"login":"ACME-org"}}`
	s3, dir, _ := forgetTree(t, e)
	cfg := loadCfg(t, dir)
	err := Forget(cfg, "demo", "other", "")
	if err == nil || !strings.Contains(err.Error(), "still resolves") {
		t.Fatalf("err %v", err)
	}
	if len(readCalls(t, e.tfLog)) != 0 || len(s3.reqs) != 0 {
		t.Fatal("state touched")
	}
	for _, f := range []string{"repos/demo.yaml", "imports/demo.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s removed", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "forgotten")); !os.IsNotExist(err) {
		t.Error("tombstone written")
	}
}

func TestForgetArgs(t *testing.T) {
	e := setup(t)
	_, dir, _ := forgetTree(t, e)
	cfg := loadCfg(t, dir)
	for _, c := range [][3]string{
		{"demo", "moved", ""},
		{"demo", "transferred", "not-a-full-name"},
		{"missing", "other", ""},
	} {
		if err := Forget(cfg, c[0], c[1], c[2]); err == nil {
			t.Errorf("%q accepted", c)
		}
	}
}

func TestSigV4Vector(t *testing.T) {
	// AWS Signature Version 4 test suite, "get-vanilla".
	ts, _ := time.Parse("20060102T150405Z", "20150830T123600Z")
	auth := signV4("GET", "/", "", map[string]string{
		"host":       "example.amazonaws.com",
		"x-amz-date": "20150830T123600Z",
	}, emptySHA256, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "service", ts)
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if auth != want {
		t.Fatalf("got  %s\nwant %s", auth, want)
	}
}
