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

func TestStalePlanDoesNotCreateLabels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected write %s %s", r.Method, r.URL)
			return
		}
		switch r.URL.Path {
		case "/repos/jdoe/demo":
			json.NewEncoder(w).Encode(map[string]string{"default_branch": "main"})
		case "/repos/jdoe/demo/contents/" + primary:
			json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte("version: 2\nupdates: []\n")), "sha": "changed"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	p := Plan{Content: "version: 2\nupdates: [{directory: /}]\n", Path: primary, OldSHA: "original", Labels: map[string]Label{"deps": {Color: "0366d6"}}}
	err := Apply(t.Context(), ghapi.New(server.URL, "test"), "jdoe", "demo", p)
	if err == nil || !strings.Contains(err.Error(), "changed since plan") {
		t.Fatalf("expected stale plan refusal, got %v", err)
	}
}
