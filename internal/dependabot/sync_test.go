package dependabot

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

func TestProposeAndRetry(t *testing.T) {
	const content = "version: 2\nupdates: []\n"
	var branch, proposed string
	var pulls, commits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/jdoe/demo")
		reply := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch {
		case path == "":
			reply(map[string]string{"default_branch": "main"})
		case r.Method == "GET" && strings.HasPrefix(path, "/contents/"):
			if r.URL.Query().Get("ref") != "" && proposed != "" {
				reply(map[string]string{"encoding": "base64", "sha": "new", "content": proposed})
			} else {
				http.NotFound(w, r)
			}
		case path == "/git/refs" && r.Method == "POST":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			branch = strings.TrimPrefix(b["ref"], "refs/heads/")
			if !strings.HasPrefix(branch, "github-yaml/dependabot-") || b["sha"] != "base" {
				t.Errorf("invalid ref %v", b)
			}
			reply(map[string]string{})
		case path == "/git/ref/heads/main" || branch != "" && path == "/git/ref/heads/"+branch:
			sha := "base"
			if path != "/git/ref/heads/main" && proposed != "" {
				sha = "updated"
			}
			reply(map[string]any{"object": map[string]string{"sha": sha}})
		case strings.HasPrefix(path, "/git/ref/heads/"):
			http.NotFound(w, r)
		case path == "/contents/"+primary && r.Method == "PUT":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if b["branch"] != branch || branch == "main" {
				t.Errorf("wrote to %s", b["branch"])
			}
			proposed = b["content"]
			commits++
			reply(map[string]string{})
		case strings.HasPrefix(path, "/compare/main..."):
			reply(map[string]any{"files": []map[string]string{{"filename": primary, "status": "added"}}})
		case path == "/pulls" && r.Method == "GET":
			if pulls == 0 {
				reply([]any{})
			} else {
				reply([]map[string]int{{"number": 1}})
			}
		case path == "/pulls" && r.Method == "POST":
			pulls++
			reply(map[string]int{"number": 1})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := ghapi.New(srv.URL, "test")
	p, err := Inspect(t.Context(), client, "jdoe", "demo", Desired{Content: content}, true, false)
	if err != nil || p == nil {
		t.Fatal(p, err)
	}
	for i := 0; i < 2; i++ {
		if err = Apply(t.Context(), client, "jdoe", "demo", *p); err != nil {
			t.Fatal(err)
		}
	}
	if commits != 1 || pulls != 1 || proposed != base64.StdEncoding.EncodeToString([]byte(content)) {
		t.Fatal(commits, pulls, proposed)
	}
}
