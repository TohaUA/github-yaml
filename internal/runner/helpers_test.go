package runner

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
)

// TestMain lets the test binary stand in for the CLI when TestSingleOpRun
// re-executes it through the fake `op`.
func TestMain(m *testing.M) {
	if os.Getenv("RUNNER_TEST_AS_CLI") == "1" {
		os.Exit(fakeCLI(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeCLI is the plan-all subcommand in miniature: load, EnsureInOp, PlanAll.
func fakeCLI(args []string) int {
	if len(args) != 2 || args[0] != "plan-all" {
		fmt.Fprintln(os.Stderr, "fakeCLI: bad args", args)
		return 2
	}
	cfg, err := config.Load(args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	re, err := EnsureInOp(cfg, false)
	if err != nil || re {
		fmt.Fprintln(os.Stderr, "fakeCLI: nested EnsureInOp:", re, err)
		return 3
	}
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

const hdr = "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/main/schema/%s.schema.json\n"

type env struct {
	tmp     string
	tfLog   string
	backend string // the fake terraform's state store, one file per key
	gh      *ghFake
	clock   *fakeClock
}

// fakeClock is the runner clock setup() installs through now and sleep:
// Sleep records d, advances the fake time by d and returns at once (or
// ctx.Err() when ctx is done). onSleep, when set, runs before recording.
type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	slept   []time.Duration
	onSleep func(d time.Duration)
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook(d)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	c.t = c.t.Add(d)
	return nil
}

// sleeps is the list of recorded sleeps.
func (c *fakeClock) sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.slept...)
}

// Sample states for the fake backend.
const (
	stateWithRepo = `{"version":4,"terraform_version":"1.17.2","serial":3,"lineage":"lin-1","outputs":{},"resources":[{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"demo","repo_id":4242}}]}]}`
	stateNoRepoID = `{"version":4,"terraform_version":"1.17.2","serial":3,"lineage":"lin-1","outputs":{},"resources":[{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"demo"}}]}]}`
	// stateTaintedNoID is a create that GitHub carried out but whose apply
	// failed before Read recorded repo_id (provider v6.13.0 sets the ID to
	// the repository name right after the create call succeeds; repo_id is
	// set only in Read): the instance is tainted, its id is the name, and
	// it holds no repo_id.
	stateTaintedNoID = `{"version":4,"terraform_version":"1.17.2","serial":3,"lineage":"lin-1","outputs":{},"resources":[{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"status":"tainted","attributes":{"id":"demo","name":"demo"}}]}]}`
	stateEmptied     = `{"version":4,"terraform_version":"1.17.2","serial":4,"lineage":"lin-1","outputs":{},"resources":[]}`
	stateDataOnly    = `{"version":4,"terraform_version":"1.17.2","serial":2,"lineage":"lin-2","outputs":{},"resources":[{"mode":"data","type":"github_repository","name":"live","instances":[]}]}`
)

// seed stores a state object at key in the fake backend.
func (e *env) seed(t *testing.T, key, state string) {
	t.Helper()
	if err := os.MkdirAll(e.backend, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.object(key), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) object(key string) string {
	return filepath.Join(e.backend, strings.ReplaceAll(key, "/", "_"))
}

// ghFail is a scripted non-success answer of ghFake.
type ghFail struct {
	Status int
	Body   string
	Header map[string]string
}

// ghFake is a GitHub API stand-in: path (query stripped) -> JSON body.
// A path in fail gets that answer and one in redirect a 301 to its Location,
// both checked before routes. Anything else is 404. With log set, every hit
// is appended to it as `GH <path>`, interleaved with the fake terraform's
// records (see readSeq).
type ghFake struct {
	srv      *httptest.Server
	routes   map[string]string
	header   map[string]string
	fail     map[string]ghFail
	redirect map[string]string
	log      string
	mu       sync.Mutex
	hits     []string
	// handle, when set, answers a request first (it returns true when it
	// did), for method-aware endpoints such as the API step's writes.
	handle func(w http.ResponseWriter, r *http.Request) bool
}

func (g *ghFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	h := g.handle
	g.mu.Unlock()
	if h != nil && h(w, r) {
		g.mu.Lock()
		g.hits = append(g.hits, r.Method+" "+r.URL.Path)
		g.mu.Unlock()
		g.appendLog("GH " + r.URL.Path + "\n")
		return
	}
	g.mu.Lock()
	g.hits = append(g.hits, r.URL.Path)
	f, failed := g.fail[r.URL.Path]
	loc, redirected := g.redirect[r.URL.Path]
	body, ok := g.routes[r.URL.Path]
	g.mu.Unlock()
	g.appendLog("GH " + r.URL.Path + "\n")
	for k, v := range g.header {
		w.Header().Set(k, v)
	}
	if failed {
		for k, v := range f.Header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(f.Status)
		fmt.Fprint(w, f.Body)
		return
	}
	if redirected {
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusMovedPermanently)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, body)
}

// appendLog writes line to the shared log under the same mkdir lock the fake
// terraform takes, so the two writers never interleave inside a record.
func (g *ghFake) appendLog(line string) {
	if g.log == "" {
		return
	}
	lock := g.log + ".lock"
	for os.Mkdir(lock, 0o755) != nil {
		time.Sleep(time.Millisecond)
	}
	defer os.Remove(lock)
	f, err := os.OpenFile(g.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		panic(err)
	}
}

func (g *ghFake) hitsCopy() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.hits...)
}

func setup(t *testing.T) *env {
	t.Helper()
	bin, err := filepath.Abs("testdata/bin")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	e := &env{tmp: tmp, tfLog: filepath.Join(tmp, "tf.log")}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	t.Setenv("FAKE_TF_LOG", e.tfLog)
	for _, k := range []string{"FAKE_TF_VERSION", "FAKE_TF_PLAN_FAIL", "FAKE_TF_CONC_DIR", "FAKE_TF_DIR",
		"FAKE_TF_SHOW_JSON", "FAKE_TF_SHOW_FAIL", "FAKE_TF_APPLY_FAIL", "FAKE_OP_LOG", "FAKE_AFPLAY_LOG",
		"GITHUB_YAML_SOUND", "GITHUB_YAML_IN_OP", "RUNNER_TEST_AS_CLI", "TF_DATA_DIR", "TF_PLUGIN_CACHE_DIR",
		"FAKE_TF_SCRIPT_DIR", "TF_ENCRYPTION", EnvStateKey, EnvStateKeyNext} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	// Everything the child env must strip or keep, set on purpose.
	t.Setenv("GH_TOKEN", "gh-token")
	t.Setenv("GITHUB_TOKEN", "user-token")
	t.Setenv("GITHUB_OWNER", "someone-else")
	t.Setenv("GITHUB_ORGANIZATION", "someone-else")
	t.Setenv("GITHUB_APP_ID", "1")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "2")
	t.Setenv("GITHUB_APP_PEM_FILE", "/dev/null")
	// Terraform-wide overrides the child env must drop.
	t.Setenv("TF_CLI_ARGS", "-no-such-flag")
	t.Setenv("TF_CLI_ARGS_plan", "-no-such-flag")
	t.Setenv("TF_WORKSPACE", "elsewhere")
	// Provider-client and log overrides the child env must drop or replace.
	t.Setenv("GITHUB_LEGACY_CLIENT", "false")
	t.Setenv("TF_LOG_PROVIDER", "TRACE")
	e.backend = filepath.Join(tmp, "backend")
	t.Setenv("FAKE_TF_BACKEND", e.backend)

	e.gh = &ghFake{routes: map[string]string{}, header: map[string]string{},
		fail: map[string]ghFail{}, redirect: map[string]string{}, log: e.tfLog}
	e.gh.srv = httptest.NewServer(e.gh)
	t.Cleanup(e.gh.srv.Close)
	t.Setenv("GITHUB_API_URL", e.gh.srv.URL)

	e.clock = &fakeClock{t: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	oldNow, oldSleep := now, sleep
	now, sleep = e.clock.Now, e.clock.Sleep
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })

	oldStdout, oldStderr := Stdout, Stderr
	Stdout, Stderr = &strings.Builder{}, &strings.Builder{}
	t.Cleanup(func() { Stdout, Stderr = oldStdout, oldStderr })
	return e
}

// tree writes a config repo. kind is user or org; files maps relative paths to
// bodies, and a body starting with "@schema " gets that schema's header.
func tree(t *testing.T, kind string, endpoint string, files map[string]string) config.Config {
	t.Helper()
	dir := t.TempDir()
	owner := "acme-org"
	if kind == "user" {
		owner = "jdoe"
	}
	if endpoint == "" {
		endpoint = "https://s3.example.test"
	}
	files["github-yaml.yaml"] = fmt.Sprintf(hdr, "config") + fmt.Sprintf(`owner: %s
kind: %s
env_file: op.env
backend: {bucket: tf-state, endpoint: "%s", region: main, key_prefix: github/%s}
`, owner, kind, endpoint, owner)
	if _, ok := files["op.env"]; !ok {
		files["op.env"] = "GITHUB_TOKEN=op://Vault/item/field\n"
	}
	for p, c := range files {
		if s, ok := strings.CutPrefix(c, "@"); ok {
			name, body, _ := strings.Cut(s, " ")
			c = fmt.Sprintf(hdr, name) + body
		}
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type call struct {
	args []string
	env  map[string]string
}

func (c call) sub() string {
	for _, a := range c.args {
		if !strings.HasPrefix(a, "-chdir=") {
			return a
		}
	}
	return ""
}

func readCalls(t *testing.T, path string) []call {
	t.Helper()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []call
	var cur *call
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case l == "CALL":
			out = append(out, call{env: map[string]string{}})
			cur = &out[len(out)-1]
		case l == "END":
			cur = nil
		case cur != nil && strings.HasPrefix(l, "ENV "):
			k, v, _ := strings.Cut(strings.TrimPrefix(l, "ENV "), "=")
			cur.env[k] = v
		case cur != nil:
			cur.args = append(cur.args, l)
		}
	}
	return out
}

// script makes call n of terraform subcommand cmd print out and errText (each
// written with a trailing newline when non-empty) and exit rc, through
// FAKE_TF_SCRIPT_DIR. A test that needs a sleep writes <cmd>.<n>.sleep itself.
func script(t *testing.T, e *env, cmd string, n int, out, errText string, rc int) {
	t.Helper()
	dir := filepath.Join(e.tmp, "tfscript")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_SCRIPT_DIR", dir)
	base := filepath.Join(dir, fmt.Sprintf("%s.%d", cmd, n))
	write := func(ext, body string) {
		if body == "" {
			return
		}
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		if err := os.WriteFile(base+ext, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".out", out)
	write(".err", errText)
	if err := os.WriteFile(base+".rc", []byte(fmt.Sprintf("%d\n", rc)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readSeq returns the shared log in file order: `GH <path>` for each ghFake
// hit and, for each terraform call, `TF <sub>` plus ` <TF_DATA_DIR>` when the
// call recorded a non-empty TF_DATA_DIR.
func readSeq(t *testing.T, path string) []string {
	t.Helper()
	var out []string
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var cur *call
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case cur == nil && l == "CALL":
			cur = &call{env: map[string]string{}}
		case cur == nil && strings.HasPrefix(l, "GH "):
			out = append(out, l)
		case cur != nil && l == "END":
			s := "TF " + cur.sub()
			if d := cur.env["TF_DATA_DIR"]; d != "" {
				s += " " + d
			}
			out = append(out, s)
			cur = nil
		case cur != nil && strings.HasPrefix(l, "ENV "):
			k, v, _ := strings.Cut(strings.TrimPrefix(l, "ENV "), "=")
			cur.env[k] = v
		case cur != nil:
			cur.args = append(cur.args, l)
		}
	}
	return out
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func loadCfg(t *testing.T, dir string) config.Config {
	t.Helper()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
