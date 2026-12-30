package scaffold

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The engine updater, ghyaml-updatecli.yml (docs/ci.md#engine-updates): the
// trust boundary between its jobs, each script with the real git and a
// real upgrade of a real scaffold, and the life of its branches and pull
// requests against a disposable origin. No test here holds a credential:
// the only token is a made-up string, and the origin is a bare repository
// in a temp dir.

const (
	updaterRepoName = testOwner + "/github-config"
	updaterBot      = "example-updater"
	updaterEmail    = "4242+" + updaterBot + "[bot]@users.noreply.github.com"
)

// realTool is the path of tool on the PATH the tests started with (the
// fake go of other tests replaces PATH).
func realTool(t *testing.T, tool string) string {
	t.Helper()
	p, err := exec.LookPath(tool)
	if err != nil {
		t.Skipf("%s not on PATH", tool)
	}
	return p
}

// runUpdaterStep runs the step named name of job with env, the fakes and a
// GITHUB_OUTPUT, and returns its output, exit code and outputs.
func runUpdaterStep(t *testing.T, job, name, dir string, env, fakes map[string]string) (string, int, map[string]string) {
	t.Helper()
	s := stepByName(t, engineWorkflow(t, updatecliFile).w, job, name)
	tmp := t.TempDir()
	e := map[string]string{
		"GITHUB_OUTPUT":       filepath.Join(tmp, "output"),
		"GITHUB_STEP_SUMMARY": filepath.Join(tmp, "summary"),
		"RUNNER_TEMP":         tmp,
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_SYSTEM":   os.DevNull,
	}
	for k, v := range env {
		e[k] = v
	}
	if err := os.WriteFile(e["GITHUB_OUTPUT"], nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runStepScript(t, s, dir, e, fakes)
	return out, code, readOutputs(t, e["GITHUB_OUTPUT"])
}

// Generation holds nothing: no secret, no environment, a read-only token.
// The update App's key reaches one step, in the one job of the environment
// engine-update, and that job never runs what generation produced: its
// engine is built before the patch is downloaded, and after the patch is
// applied no step runs go or a file of the checkout.
func TestUpdater_TrustBoundary(t *testing.T) {
	f := engineWorkflow(t, updatecliFile)
	if got := slices.Sorted(maps.Keys(f.w.Jobs)); !slices.Equal(got, []string{"discover", "generate", "publish"}) {
		t.Fatalf("jobs = %v", got)
	}
	for jn, j := range f.w.Jobs {
		wantEnv := ""
		if jn == "publish" {
			wantEnv = "engine-update"
		}
		if j.Environment != wantEnv {
			t.Errorf("job %s environment = %q, want %q", jn, j.Environment, wantEnv)
		}
		for _, s := range j.Steps {
			secrets := stepSecrets(s)
			if jn == "publish" && s.Name == "Update App token" {
				sort.Strings(secrets)
				if !slices.Equal(secrets, []string{"GHYAML_UPDATE_APP_CLIENT_ID", "GHYAML_UPDATE_APP_KEY"}) {
					t.Errorf("Update App token reads %v", secrets)
				}
				continue
			}
			if len(secrets) != 0 {
				t.Errorf("job %s step %q reads secrets %v", jn, s.Name, secrets)
			}
			for k, v := range s.Env {
				token := strings.Contains(v, "steps.app.outputs.token") || strings.Contains(v, "github.token")
				if token && (jn != "publish" || k != "GITHUB_TOKEN") {
					t.Errorf("job %s step %q env %s holds a token", jn, s.Name, k)
				}
			}
			if v, ok := s.With["persist-credentials"]; strings.Contains(s.Uses, "actions/checkout@") && (!ok || v != false) {
				t.Errorf("job %s: checkout persists its credentials", jn)
			}
		}
	}
	gen := f.w.Jobs["generate"]
	if gen.If != "needs.discover.outputs.version != ''" || gen.Needs != "discover" {
		t.Errorf("generate: needs %v if %q", gen.Needs, gen.If)
	}
	for _, s := range gen.Steps {
		if len(s.Env) != 0 && s.Name != "Upgrade" && s.Name != "Pack the upgrade" {
			t.Errorf("generate step %q has env %v", s.Name, s.Env)
		}
		for k, v := range s.Env {
			if strings.Contains(v, "secrets.") || strings.Contains(v, "token") || strings.Contains(k, "TOKEN") {
				t.Errorf("generate step %q env %s = %s", s.Name, k, v)
			}
		}
	}

	// publish needs generate, so a failed or skipped generation (a
	// conflict, an invalid result, an upgrade that is not idempotent,
	// nothing to do) never reaches the job with the credential.
	pub := f.w.Jobs["publish"]
	if needs, _ := pub.Needs.([]any); len(needs) != 2 || needs[0] != "discover" || needs[1] != "generate" || pub.If != "" {
		t.Errorf("publish: needs %v if %q; want [discover generate] and no if (always() would run it after a failed generate)", pub.Needs, pub.If)
	}
	order := []string{"Scheduled or dispatched on main", "Engine version", "Build the pinned engine", "Verify the upgrade",
		"Update App token", "Push the upgrade branch", "Open the pull request", "Close superseded pull requests"}
	prev := -1
	for _, n := range order {
		i := stepIndex(pub, n)
		if i <= prev {
			t.Fatalf("publish: step %q at %d, want after %d", n, i, prev)
		}
		prev = i
	}
	download := slices.IndexFunc(pub.Steps, func(s wfStep) bool { return strings.Contains(s.Uses, "download-artifact") })
	if build := stepIndex(pub, "Build the pinned engine"); download < build || download > stepIndex(pub, "Verify the upgrade") {
		t.Errorf("publish downloads the patch at step %d; want after the pinned engine is built (%d) and before it is verified", download, build)
	}
	if stepIndex(pub, "Update App token")+1 != stepIndex(pub, "Push the upgrade branch") {
		t.Error("the App token is not minted right before the push")
	}
	// From the download on, the only program of the repository's choosing
	// is the engine built before it: no line of a later script starts with
	// an interpreter, a build tool or a path of the checkout.
	runs := regexp.MustCompile(`(?m)^\s*(go|task|make|npm|sh|bash|source|eval|\./\S*|\.)\s`)
	for _, s := range pub.Steps[download:] {
		if s.Uses != "" && !strings.Contains(s.Uses, "create-github-app-token") && !strings.Contains(s.Uses, "download-artifact") {
			t.Errorf("publish step uses %s after the download", s.Uses)
		}
		if m := runs.FindString(s.Run); m != "" {
			t.Errorf("publish step %q runs %q after the patch arrived", s.Name, strings.TrimSpace(m))
		}
	}
	verify := stepByName(t, f.w, "publish", "Verify the upgrade")
	if !strings.Contains(verify.Run, `"$RUNNER_TEMP/github-yaml-pinned" update-check --version "$VERSION" --commit "$COMMIT" --sum "$SUM" --gomod-sum "$GOMOD_SUM"`) {
		t.Error("Verify the upgrade does not run update-check from the pinned engine with the resolved release")
	}
	tok := stepByName(t, f.w, "publish", "Update App token")
	for k, want := range map[string]string{
		"owner": "${{ github.repository_owner }}", "repositories": "${{ github.event.repository.name }}",
		"permission-contents": "write", "permission-pull-requests": "write", "permission-workflows": "write",
	} {
		if tok.With[k] != want {
			t.Errorf("Update App token with.%s = %v, want %s", k, tok.With[k], want)
		}
	}
	for k := range tok.With {
		if strings.HasPrefix(k, "permission-") && !slices.Contains([]string{"permission-contents", "permission-pull-requests", "permission-workflows"}, k) {
			t.Errorf("Update App token asks for %s", k)
		}
	}
	// One release for the whole run: only discover resolves, and the later
	// jobs take its outputs.
	for jn, j := range f.w.Jobs {
		for _, s := range j.Steps {
			resolves := strings.Contains(s.Run, "update-resolve") || strings.Contains(s.Run, "updatecli ")
			if resolves && jn != "discover" {
				t.Errorf("job %s step %q resolves a release again", jn, s.Name)
			}
		}
	}
	for _, n := range []string{"VERSION", "COMMIT", "SUM", "GOMOD_SUM", "BASE"} {
		want := "${{ needs.discover.outputs." + strings.ToLower(n) + " }}"
		if verify.Env[n] != want {
			t.Errorf("Verify the upgrade %s = %q, want %q", n, verify.Env[n], want)
		}
	}
}

// The updater starts only from a schedule or a dispatch on main, in
// discover and again in publish (which can be re-run alone).
func TestUpdater_Trigger(t *testing.T) {
	f := engineWorkflow(t, updatecliFile)
	const name = "Scheduled or dispatched on main"
	if a, b := stepByName(t, f.w, "discover", name), stepByName(t, f.w, "publish", name); a.Run != b.Run || stepIndex(f.w.Jobs["discover"], name) != 0 || stepIndex(f.w.Jobs["publish"], name) != 0 {
		t.Error("the trigger check is not the same first step of discover and publish")
	}
	for _, tc := range []struct {
		event, ref string
		ok         bool
	}{
		{"schedule", "refs/heads/main", true},
		{"workflow_dispatch", "refs/heads/main", true},
		{"workflow_dispatch", "refs/heads/engine-update/v9.9.9", false},
		{"pull_request", "refs/pull/1/merge", false},
		{"push", "refs/heads/main", false},
		{"pull_request_target", "refs/heads/main", false},
	} {
		out, code, _ := runUpdaterStep(t, "discover", name, "", map[string]string{"EVENT": tc.event, "REF": tc.ref}, nil)
		if (code == 0) != tc.ok {
			t.Errorf("%s on %s: exit %d\n%s", tc.event, tc.ref, code, out)
		}
	}
	key := stepByName(t, f.w, "discover", "Update App key only in its environment")
	if key.Env["KEY_OUTSIDE_ENVIRONMENT"] != "${{ secrets.GHYAML_UPDATE_APP_KEY != '' }}" {
		t.Errorf("KEY_OUTSIDE_ENVIRONMENT = %q", key.Env["KEY_OUTSIDE_ENVIRONMENT"])
	}
	for v, ok := range map[string]bool{"true": false, "false": true, "": true} {
		out, code, _ := runUpdaterStep(t, "discover", key.Name, "", map[string]string{"KEY_OUTSIDE_ENVIRONMENT": v}, nil)
		if (code == 0) != ok || (!ok && !strings.Contains(out, "environment engine-update")) {
			t.Errorf("key outside the environment %q: exit %d\n%s", v, code, out)
		}
	}
}

// Updatecli's answer is used only when it is a stable release.
func TestUpdater_LatestStableRelease(t *testing.T) {
	s := stepByName(t, engineWorkflow(t, updatecliFile).w, "discover", "Latest stable release")
	for _, bad := range []string{"scmid: default", "actions:", "token", "githubrelease", "pullrequest"} {
		if strings.Contains(strings.ReplaceAll(s.Run, "scmid: engine", ""), bad) {
			t.Errorf("the discovery manifest has %q", bad)
		}
	}
	for answer, ok := range map[string]bool{
		"v0.9.0": true, "v10.20.30": true,
		"v0.9.0-rc.1": false, "0.9.0": false, "v0.9": false, "": false, "v0.9.0; rm -rf /": false, "v01.2.3": false,
	} {
		fake := `printf '%s\n' "$FAKE_ANSWER" > "$GHYAML_RELEASE_FILE"`
		out, code, outputs := runUpdaterStep(t, "discover", s.Name, "", map[string]string{"FAKE_ANSWER": answer}, map[string]string{"updatecli": fake})
		if (code == 0) != ok || (ok && outputs["latest"] != answer) {
			t.Errorf("answer %q: exit %d, latest %q\n%s", answer, code, outputs["latest"], out)
		}
	}
}

// Canary: the real Updatecli runs the step's manifest. It needs the
// updatecli binary on PATH and the network (it reads the engine
// repository's tags), so it skips without them; it holds no token.
func TestUpdater_UpdatecliCanary(t *testing.T) {
	bin := realTool(t, "updatecli")
	if testing.Short() {
		t.Skip("needs the network")
	}
	fake := `exec ` + bin + ` "$@"`
	// The step's environment is empty but for what a runner has: the proxy
	// and CA settings of this machine, when it has any.
	env := map[string]string{}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE", "GIT_SSL_CAINFO"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := os.Stat(filepath.Join(home, ".gitconfig")); err == nil {
			env["GIT_CONFIG_GLOBAL"] = filepath.Join(home, ".gitconfig")
		}
	}
	out, code, outputs := runUpdaterStep(t, "discover", "Latest stable release", "", env, map[string]string{"updatecli": fake})
	if code != 0 {
		if strings.Contains(out, "dial tcp") || strings.Contains(out, "unable to access") || strings.Contains(out, "Forbidden") {
			t.Skipf("no network:\n%s", out)
		}
		t.Fatalf("exit %d\n%s", code, out)
	}
	if !stableRe.MatchString(outputs["latest"]) {
		t.Errorf("latest = %q, want a stable release\n%s", outputs["latest"], out)
	}
	for _, never := range []string{"Pull Request", "pushed"} {
		if strings.Contains(out, never+" created") {
			t.Errorf("Updatecli did more than discover:\n%s", out)
		}
	}
}

// The release is resolved once, and only when it is newer than go.mod.
func TestUpdater_ResolveTheRelease(t *testing.T) {
	resolved := "version=v0.9.0\ncommit=" + placeholderSHA + "\nsum=" + fakeSum + "\ngomod_sum=" + fakeGoModSum
	goFake := `case "$1" in
list) echo "$FAKE_CURRENT" ;;
tool) [ "$2 $3 $4" = "github-yaml update-resolve --version" ] || exit 9; echo "$5" >> "$FAKE_LOG"; [ -z "$FAKE_FAIL" ] || exit 2; printf '%s\n' "$FAKE_RESOLVED" ;;
*) exit 9 ;;
esac`
	gitFake := `[ "$*" = "rev-parse HEAD" ] && echo ` + strings.Repeat("b", 40)
	for _, tc := range []struct {
		current, latest string
		fail            bool
		code            int
		update          bool
	}{
		{current: "v0.8.0", latest: "v0.9.0", update: true},
		{current: "v0.8.0", latest: "v0.10.0", update: true},
		{current: "v0.9.0-rc.1", latest: "v0.9.0", update: true},
		{current: "v0.9.0", latest: "v0.9.0"},
		{current: "v0.10.0", latest: "v0.9.0"},
		{current: "v0.10.0-rc.1", latest: "v0.9.0"},
		{current: "v0.8.0", latest: "v0.9.0", fail: true, code: 2, update: true},
	} {
		log := filepath.Join(t.TempDir(), "log")
		env := map[string]string{"LATEST": tc.latest, "FAKE_CURRENT": tc.current, "FAKE_LOG": log,
			"FAKE_RESOLVED": strings.Replace(resolved, "v0.9.0", tc.latest, 1)}
		if tc.fail {
			env["FAKE_FAIL"] = "1"
		}
		out, code, outputs := runUpdaterStep(t, "discover", "Resolve the release", "", env, map[string]string{"go": goFake, "git": gitFake})
		if code != tc.code {
			t.Errorf("%s -> %s: exit %d, want %d\n%s", tc.current, tc.latest, code, tc.code, out)
			continue
		}
		asked, _ := os.ReadFile(log)
		if tc.update && !tc.fail {
			want := map[string]string{"version": tc.latest, "commit": placeholderSHA, "sum": fakeSum, "gomod_sum": fakeGoModSum, "base": strings.Repeat("b", 40)}
			for k, v := range want {
				if outputs[k] != v {
					t.Errorf("%s -> %s: output %s = %q, want %q", tc.current, tc.latest, k, outputs[k], v)
				}
			}
			if string(asked) != tc.latest+"\n" {
				t.Errorf("%s -> %s: resolved %q, want once", tc.current, tc.latest, asked)
			}
		} else if len(outputs) != 0 || (!tc.update && len(asked) != 0) {
			t.Errorf("%s -> %s: outputs %v, resolved %q; want nothing to do", tc.current, tc.latest, outputs, asked)
		}
	}
}

// The upgrade stops, and uploads nothing, when the module is not the one
// discover resolved, when upgrade or validate fails (a conflict is exit
// 1), and when a second pass changes the result.
func TestUpdater_UpgradeStep(t *testing.T) {
	realGit := realTool(t, "git")
	goFake := `echo "$*" >> "$FAKE_LOG"
case "$1 $2" in
"get -tool") echo "github.com/TohaUA/github-yaml $FAKE_VERSION $FAKE_SUM" > go.sum; echo "$3" > go.mod ;;
"mod tidy") ;;
"tool github-yaml")
  n=$(grep -c "tool github-yaml $3" "$FAKE_LOG")
  case "$3:$FAKE_MODE" in
  upgrade:conflict) echo "upgrade: left alone" >&2; exit 1 ;;
  validate:invalid) exit 1 ;;
  upgrade:unstable) echo "pass $n" > managed.txt ;;
  upgrade:*) echo managed > managed.txt ;;
  esac ;;
*) exit 9 ;;
esac`
	for mode, wantErr := range map[string]string{
		"": "", "conflict": "upgrade: left alone", "invalid": "", "unstable": "not idempotent", "sum": "not the " + fakeSum, "dirty": "not the clean commit", "moved": "not the clean commit",
	} {
		t.Run("mode "+mode, func(t *testing.T) {
			dir := t.TempDir()
			gitIn(t, dir, "init", "-q", "-b", "main")
			writeFile(t, dir, "go.mod", []byte("module x\n"))
			gitIn(t, dir, "add", "-A")
			gitIn(t, dir, "commit", "-q", "-m", "base")
			base := gitIn(t, dir, "rev-parse", "HEAD")
			log := filepath.Join(t.TempDir(), "log")
			env := map[string]string{"VERSION": "v0.9.0", "SUM": fakeSum, "BASE": base, "FAKE_LOG": log, "FAKE_MODE": mode, "FAKE_VERSION": "v0.9.0", "FAKE_SUM": fakeSum}
			switch mode {
			case "sum":
				env["FAKE_SUM"] = fakeGoModSum
			case "dirty":
				writeFile(t, dir, "stray.txt", []byte("x\n"))
			case "moved":
				env["BASE"] = strings.Repeat("a", 40)
			}
			out, code, _ := runUpdaterStep(t, "generate", "Upgrade", dir, env, map[string]string{"go": goFake, "git": `exec ` + realGit + ` "$@"`})
			calls, _ := os.ReadFile(log)
			if mode == "" {
				want := "get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@v0.9.0\nmod tidy\ntool github-yaml upgrade\ntool github-yaml validate\ntool github-yaml upgrade\ntool github-yaml validate\n"
				if code != 0 || string(calls) != want {
					t.Fatalf("exit %d, go calls:\n%s\n%s", code, calls, out)
				}
				return
			}
			if code == 0 || !strings.Contains(out, wantErr) {
				t.Errorf("exit %d, want a failure with %q\n%s", code, wantErr, out)
			}
			if (mode == "dirty" || mode == "moved") && len(calls) != 0 {
				t.Errorf("go ran on a checkout that is not the base:\n%s", calls)
			}
		})
	}
	pack := stepByName(t, engineWorkflow(t, updatecliFile).w, "generate", "Pack the upgrade")
	if up := stepIndex(engineWorkflow(t, updatecliFile).w.Jobs["generate"], "Upgrade"); stepIndex(engineWorkflow(t, updatecliFile).w.Jobs["generate"], pack.Name) != up+1 {
		t.Error("Pack the upgrade does not follow Upgrade")
	}
	// Nothing staged is nothing to publish.
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "go.mod", []byte("module x\n"))
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	if out, code, _ := runUpdaterStep(t, "generate", pack.Name, dir, map[string]string{"OUT": filepath.Join(t.TempDir(), "o")}, map[string]string{"git": `exec ` + realGit + ` "$@"`}); code == 0 || !strings.Contains(out, "changed nothing") {
		t.Errorf("an empty upgrade was packed: exit %d\n%s", code, out)
	}
}

// pinnedEngine builds the engine CLI of this checkout, the binary publish
// builds from main's go.mod.
func pinnedEngine(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "github-yaml-pinned")
	cmd := exec.Command(realTool(t, "go"), "build", "-o", bin, "../../cmd/github-yaml")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// passthrough are fakes that run the real tools a step needs beyond
// /usr/bin and /bin.
func passthrough(t *testing.T, tools ...string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, tool := range tools {
		m[tool] = `exec ` + realTool(t, tool) + ` "$@"`
	}
	return m
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// The trust boundary end to end, with a real upgrade: generation packs its
// staged change, and publish, in another checkout of the base commit,
// accepts exactly that patch. A patch with another digest, another file in
// the artifact, a patch for another base, and a patch that carries more
// than the upgrade are all refused before any token exists.
func TestUpdater_PackAndVerify(t *testing.T) {
	engine := pinnedEngine(t)
	// macOS keeps sha256sum in /sbin.
	tools := passthrough(t, "git", "go", "sha256sum")
	src := updaterRepo(t, "private")
	base := gitIn(t, src, "rev-parse", "HEAD")
	pack := func(t *testing.T, tamper func(dir string)) (patch, sum string) {
		t.Helper()
		gen := filepath.Join(t.TempDir(), "generate")
		gitIn(t, filepath.Dir(gen), "clone", "-q", src, gen)
		engineUpgrade(t, gen, "v0.1.0", upgradeVersion)
		if tamper != nil {
			tamper(gen)
			gitIn(t, gen, "add", "-A")
		}
		out := filepath.Join(t.TempDir(), "engine-update")
		text, code, outputs := runUpdaterStep(t, "generate", "Pack the upgrade", gen, map[string]string{"OUT": out}, tools)
		if code != 0 {
			t.Fatalf("pack: exit %d\n%s", code, text)
		}
		patch = filepath.Join(out, "upgrade.patch")
		if outputs["patch_sha256"] != sha256File(t, patch) {
			t.Fatalf("patch_sha256 = %s, the file is %s", outputs["patch_sha256"], sha256File(t, patch))
		}
		return patch, outputs["patch_sha256"]
	}
	verifyIn := func(t *testing.T, patch, sum string, edit func(pub, art string, env map[string]string)) (string, int, string) {
		t.Helper()
		pub := filepath.Join(t.TempDir(), "publish")
		gitIn(t, filepath.Dir(pub), "clone", "-q", src, pub)
		tmp := t.TempDir()
		art := filepath.Join(tmp, "engine-update")
		if err := os.Mkdir(art, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(patch)
		writeFile(t, art, "upgrade.patch", b)
		b, _ = os.ReadFile(engine)
		if err := os.WriteFile(filepath.Join(tmp, "github-yaml-pinned"), b, 0o755); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"RUNNER_TEMP": tmp, "DIR": art, "PATCH_SHA256": sum, "BASE": base,
			"VERSION": upgradeVersion, "COMMIT": placeholderSHA, "SUM": fakeSum, "GOMOD_SUM": fakeGoModSum,
			"GOFLAGS": "-mod=mod", "GOCACHE": filepath.Join(t.TempDir(), "gocache")}
		if edit != nil {
			edit(pub, art, env)
		}
		out, code, _ := runUpdaterStep(t, "publish", "Verify the upgrade", pub, env, tools)
		return out, code, pub
	}

	patch, sum := pack(t, nil)
	out, code, pub := verifyIn(t, patch, sum, nil)
	if code != 0 {
		t.Fatalf("the real upgrade was refused: exit %d\n%s", code, out)
	}
	if got := gitIn(t, pub, "diff", "--cached", "--name-only", "HEAD"); !strings.Contains(got, "go.mod") || !strings.Contains(got, updaterCaller) {
		t.Errorf("publish staged:\n%s", got)
	}

	for name, tc := range map[string]struct {
		edit func(pub, art string, env map[string]string)
		want string
	}{
		"another digest":   {func(_, _ string, env map[string]string) { env["PATCH_SHA256"] = strings.Repeat("0", 64) }, "is not the patch generate reported"},
		"no digest":        {func(_, _ string, env map[string]string) { env["PATCH_SHA256"] = "" }, "is not the patch generate reported"},
		"a second file":    {func(_, art string, _ map[string]string) { writeFile(t, art, "run.sh", []byte("#!/bin/sh\n")) }, "the artifact holds ./run.sh"},
		"a moved base":     {func(_, _ string, env map[string]string) { env["BASE"] = strings.Repeat("a", 40) }, "is not the clean commit"},
		"another release":  {func(_, _ string, env map[string]string) { env["VERSION"] = "v0.4.0" }, "requires the engine at [" + upgradeVersion + "], want v0.4.0"},
		"another commit":   {func(_, _ string, env map[string]string) { env["COMMIT"] = strings.Repeat("c", 40) }, "is not an engine workflow pinned to"},
		"a dirty checkout": {func(pub, _ string, _ map[string]string) { writeFile(t, pub, "left.txt", []byte("x\n")) }, "is not the clean commit"},
	} {
		t.Run(name, func(t *testing.T) {
			out, code, pub := verifyIn(t, patch, sum, tc.edit)
			if code == 0 || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want a refusal with %q\n%s", code, tc.want, out)
			}
			if name != "another release" && name != "another commit" {
				if staged := gitIn(t, pub, "diff", "--cached", "--name-only", "HEAD"); staged != "" {
					t.Errorf("the patch was applied before it was refused:\n%s", staged)
				}
			}
		})
	}
	// A generation that adds a workflow of its own, or a script, produces a
	// well-formed patch with a matching digest; update-check refuses it.
	for name, tamper := range map[string]func(dir string){
		"a smuggled workflow": func(dir string) {
			writeFile(t, dir, ".github/workflows/own.yml", []byte("on: pull_request_target\njobs: {}\n"))
		},
		"a smuggled script": func(dir string) { writeFile(t, dir, "Taskfile.yml", []byte("version: '3'\n")) },
		"a caller that runs steps": func(dir string) {
			b := string(readFile(t, dir, ciWorkflow)) + "  extra:\n    runs-on: ubuntu-latest\n    steps:\n      - run: env\n"
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b), upgradeVersion))
		},
	} {
		t.Run(name, func(t *testing.T) {
			patch, sum := pack(t, tamper)
			if out, code, _ := verifyIn(t, patch, sum, nil); code != 1 || !strings.Contains(out, "update-check:") {
				t.Errorf("exit %d, want update-check's refusal (1)\n%s", code, out)
			}
		})
	}
}

// fakeGH is a gh that answers the REST calls of the publish steps from a
// state directory: pulls (one "number state ref" line each), with head
// SHAs read from the origin; it records comments, titles and bodies.
const fakeGH = `echo "$*" >> "$GH_STATE/log"
[ "$1" = api ] || { echo "fake gh: $*" >&2; exit 2; }
shift
method=GET jqf= path= body= title= head= state=
while [ $# -gt 0 ]; do
  case $1 in
  -X) method=$2; shift 2 ;;
  --jq) jqf=$2; shift 2 ;;
  --paginate) shift ;;
  -f | -F)
    case $2 in
    body=@*) body=$(cat "${2#body=@}") ;;
    body=*) body=${2#body=} ;;
    title=*) title=${2#title=} ;;
    head=*) head=${2#head=} ;;
    state=*) state=${2#state=} ;;
    esac
    shift 2 ;;
  *) path=$1; shift ;;
  esac
done
emit() { if [ -n "$jqf" ]; then jq -r "$jqf"; else cat; fi; }
touch "$GH_STATE/pulls"
case "$method $path" in
"GET users/$GH_BOT%5Bbot%5D") echo '{"id":4242}' | emit ;;
"GET repos/$GH_REPO/pulls?"*)
  st=all
  case $path in *state=open*) st=open ;; esac
  ref=
  case $path in *"&head="*) ref=${path##*&head=}; ref=${ref#*:} ;; esac
  while read -r n s r; do
    sha=$(git --git-dir="$GH_ORIGIN" rev-parse -q --verify "refs/heads/$r" 2>/dev/null) || sha=0000000000000000000000000000000000000000
    printf '{"number":%s,"state":"%s","head":{"ref":"%s","sha":"%s","repo":{"full_name":"%s"}}}\n' "$n" "$s" "$r" "$sha" "$GH_REPO"
  done < "$GH_STATE/pulls" | jq -s --arg st "$st" --arg ref "$ref" '[.[] | select(($st == "all" or .state == $st) and ($ref == "" or .head.ref == $ref))]' | emit ;;
"POST repos/$GH_REPO/pulls")
  n=$(($(wc -l < "$GH_STATE/pulls") + 1))
  echo "$n open $head" >> "$GH_STATE/pulls"
  printf '%s\n' "$title" > "$GH_STATE/title.$n"
  printf '%s\n' "$body" > "$GH_STATE/body.$n"
  echo "{\"number\":$n}" | emit ;;
"POST repos/$GH_REPO/issues/"*/comments)
  n=${path%/comments}
  printf '%s\n' "$body" >> "$GH_STATE/comments.${n##*/}"
  echo '{}' | emit ;;
"PATCH repos/$GH_REPO/pulls/"*)
  n=${path##*/}
  # Not sed -i: BSD sed reads its next argument as a backup suffix.
  sed "s/^$n open /$n $state /" "$GH_STATE/pulls" > "$GH_STATE/pulls.new"
  mv "$GH_STATE/pulls.new" "$GH_STATE/pulls"
  echo '{}' | emit ;;
*) echo "fake gh: unexpected $method $path" >&2; exit 2 ;;
esac`

// updaterOrigin is a disposable origin: a bare repository holding a config
// repo that opted in, and the state of the fake gh.
type updaterOrigin struct {
	t             *testing.T
	origin, state string
	fakes         map[string]string
}

func newUpdaterOrigin(t *testing.T) *updaterOrigin {
	t.Helper()
	src := updaterRepo(t, "private")
	o := &updaterOrigin{t: t, origin: filepath.Join(t.TempDir(), "origin.git"), state: t.TempDir()}
	gitIn(t, src, "clone", "-q", "--bare", src, o.origin)
	gitIn(t, o.origin, "config", "uploadpack.allowAnySHA1InWant", "true")
	o.fakes = passthrough(t, "git")
	o.fakes["gh"] = fakeGH
	return o
}

// clone is a fresh clone of the origin's main.
func (o *updaterOrigin) clone() string {
	o.t.Helper()
	dir := filepath.Join(o.t.TempDir(), "work")
	gitIn(o.t, filepath.Dir(dir), "clone", "-q", "file://"+o.origin, dir)
	return dir
}

// tip is the commit of branch on the origin, or "".
func (o *updaterOrigin) tip(branch string) string {
	out, err := exec.Command("git", "--git-dir", o.origin, "rev-parse", "-q", "--verify", "refs/heads/"+branch).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (o *updaterOrigin) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(o.state, name))
	return string(b)
}

// commitMain commits edit to the origin's main, as the owner.
func (o *updaterOrigin) commitMain(msg string, edit func(dir string)) {
	o.t.Helper()
	dir := o.clone()
	edit(dir)
	gitIn(o.t, dir, "add", "-A")
	gitIn(o.t, dir, "commit", "-q", "-m", msg)
	gitIn(o.t, dir, "push", "-q", "origin", "HEAD:main")
}

// publishResult is one run of the three publishing steps.
type publishResult struct {
	state, out string
	code       int
	number     string
}

// publish does what the publish job does after Verify the upgrade for a
// run that resolved version: a checkout of main with the real upgrade
// staged, then Push the upgrade branch and, as their if: says, Open the
// pull request and Close superseded pull requests.
func (o *updaterOrigin) publish(version string) publishResult {
	o.t.Helper()
	t := o.t
	work := o.clone()
	base := gitIn(t, work, "rev-parse", "HEAD")
	engineUpgrade(t, work, "v0.1.0", version)
	patch := gitIn(t, work, "diff", "--cached", "--binary", "--full-index", "--no-renames", "HEAD")
	sum := sha256.Sum256([]byte(patch + "\n"))
	env := map[string]string{
		"GITHUB_TOKEN": "made-up-token", "APP_SLUG": updaterBot, "REPO": updaterRepoName,
		"VERSION": version, "COMMIT": placeholderSHA, "SUM": fakeSum, "BASE": base, "PATCH_SHA256": hex.EncodeToString(sum[:]),
		"GH_STATE": o.state, "GH_ORIGIN": o.origin, "GH_REPO": updaterRepoName, "GH_BOT": updaterBot,
	}
	var r publishResult
	var outputs map[string]string
	r.out, r.code, outputs = runUpdaterStep(t, "publish", "Push the upgrade branch", work, env, o.fakes)
	r.state = outputs["state"]
	if r.code != 0 || r.state == "declined" {
		return r
	}
	if outputs["email"] != updaterEmail || outputs["branch"] != "engine-update/"+version {
		t.Fatalf("push outputs %v", outputs)
	}
	env["BRANCH"], env["STATE"], env["REPLACED"], env["EMAIL"] = outputs["branch"], r.state, outputs["replaced"], outputs["email"]
	out, code, outputs := runUpdaterStep(t, "publish", "Open the pull request", work, env, o.fakes)
	r.out += out
	if code != 0 {
		t.Fatalf("Open the pull request: exit %d\n%s", code, out)
	}
	r.number = outputs["number"]
	env["NUMBER"] = r.number
	out, code, _ = runUpdaterStep(t, "publish", "Close superseded pull requests", work, env, o.fakes)
	r.out += out
	if code != 0 {
		t.Fatalf("Close superseded pull requests: exit %d\n%s", code, out)
	}
	return r
}

// The life of an upgrade pull request, on one origin, in order: first run,
// the same run again, main moving under it, a changed upgrade, a human
// edit, a newer release, a superseded branch somebody pushed to, a closed
// pull request, and a run after the merge.
func TestUpdater_Lifecycle(t *testing.T) {
	o := newUpdaterOrigin(t)
	const v3, v4 = "engine-update/v0.3.0", "engine-update/v0.4.0"
	f := engineWorkflow(t, updatecliFile)
	for _, n := range []string{"Open the pull request", "Close superseded pull requests"} {
		if got := stepByName(t, f.w, "publish", n).If; got != "steps.push.outputs.state != 'declined'" {
			t.Errorf("%s if = %q", n, got)
		}
	}

	// First run: one commit by the updater on main's tip, one pull request.
	r := o.publish("v0.3.0")
	first := o.tip(v3)
	if r.code != 0 || r.state != "created" || r.number != "1" || first == "" {
		t.Fatalf("first run: %+v, tip %q", r, first)
	}
	if got := gitIn(t, o.origin, "show", "-s", "--format=%ce|%ae|%P", first); got != updaterEmail+"|"+updaterEmail+"|"+o.tip("main") {
		t.Errorf("the upgrade commit is %s", got)
	}
	msg := gitIn(t, o.origin, "show", "-s", "--format=%B", first)
	for _, want := range []string{"chore(deps): upgrade github-yaml engine to v0.3.0", "Engine-Update-Version: v0.3.0", "Engine-Update-Commit: " + placeholderSHA,
		"Engine-Update-Sum: " + fakeSum, "Engine-Update-Base: " + o.tip("main"), "Engine-Update-Patch: sha256:"} {
		if !strings.Contains(msg, want) {
			t.Errorf("commit message lacks %q:\n%s", want, msg)
		}
	}
	if files := gitIn(t, o.origin, "diff", "--name-only", "main", first); !strings.Contains(files, "go.mod") || !strings.Contains(files, updaterCaller) || !strings.Contains(files, ciWorkflow) {
		t.Errorf("the branch changes:\n%s", files)
	}
	if got := o.file("title.1"); got != "chore(deps): upgrade github-yaml engine to v0.3.0\n" {
		t.Errorf("title %q", got)
	}
	for _, want := range []string{placeholderSHA, fakeSum, "close and reopen this pull request", "never overwrites commits it did not write"} {
		if !strings.Contains(o.file("body.1"), want) {
			t.Errorf("the pull request body lacks %q:\n%s", want, o.file("body.1"))
		}
	}
	if strings.Contains(r.out, "made-up-token") {
		t.Errorf("the token is in the log:\n%s", r.out)
	}

	// The same run again: nothing is pushed and no second pull request.
	if r = o.publish("v0.3.0"); r.state != "unchanged" || r.number != "1" || o.tip(v3) != first || o.file("pulls") != "1 open "+v3+"\n" {
		t.Fatalf("repeat: %+v, tip %s, pulls %q", r, o.tip(v3), o.file("pulls"))
	}

	// main moves in a file the upgrade does not touch: the same patch, so
	// the reviewed branch is left alone.
	o.commitMain("docs", func(dir string) { writeFile(t, dir, "README.md", []byte("# notes\n")) })
	if r = o.publish("v0.3.0"); r.state != "unchanged" || o.tip(v3) != first || o.file("comments.1") != "" {
		t.Fatalf("main moved elsewhere: %+v, tip %s", r, o.tip(v3))
	}

	// main moves in a file the upgrade touches: the branch is regenerated
	// on the new main, replacing only the updater's own commit, and the
	// pull request is told.
	o.commitMain("a repo", func(dir string) { writeFile(t, dir, "repos/web.yaml", readFile(t, dir, "defaults.yaml")) })
	r = o.publish("v0.3.0")
	second := o.tip(v3)
	if r.state != "refreshed" || second == first || r.number != "1" || o.file("pulls") != "1 open "+v3+"\n" {
		t.Fatalf("changed upgrade: %+v, tip %s", r, second)
	}
	if got := gitIn(t, o.origin, "show", "-s", "--format=%P", second); got != o.tip("main") {
		t.Errorf("the regenerated commit's parent is %s, want main %s", got, o.tip("main"))
	}
	if c := o.file("comments.1"); !strings.Contains(c, "regenerated this branch") || !strings.Contains(c, first) {
		t.Errorf("no comment about the regeneration: %q", c)
	}

	// The owner pushes a fix to the branch: from now on it is theirs. A
	// run that would change it fails and leaves it alone; so does one that
	// would not.
	work := o.clone()
	gitIn(t, work, "fetch", "-q", "origin", v3)
	gitIn(t, work, "checkout", "-q", "-b", "fix", "FETCH_HEAD")
	writeFile(t, work, "repos/web.yaml", append(readFile(t, work, "repos/web.yaml"), "# by hand\n"...))
	gitIn(t, work, "commit", "-q", "-am", "fix by hand")
	gitIn(t, work, "push", "-q", "origin", "fix:"+v3)
	human := o.tip(v3)
	for _, again := range []bool{false, true} {
		if again {
			o.commitMain("another repo", func(dir string) { writeFile(t, dir, "repos/api.yaml", readFile(t, dir, "defaults.yaml")) })
		}
		if r = o.publish("v0.3.0"); r.code != 1 || !strings.Contains(r.out, "has commits the updater did not write") || o.tip(v3) != human {
			t.Fatalf("human edit (main moved %v): %+v, tip %s, want %s", again, r, o.tip(v3), human)
		}
	}
	if strings.Count(o.file("comments.1"), "\n") != 1 {
		t.Errorf("comments after the refusals: %q", o.file("comments.1"))
	}

	// A newer release while that pull request is open: its own branch and
	// pull request. The older one has the owner's commit, so it stays
	// open, with a warning.
	r = o.publish("v0.4.0")
	if r.state != "created" || r.number != "2" || o.tip(v4) == "" || o.tip(v3) != human {
		t.Fatalf("newer release: %+v", r)
	}
	if !strings.Contains(r.out, "::warning::#1 ("+v3+") is superseded by #2 (v0.4.0) but has commits the updater did not write") ||
		o.file("pulls") != "1 open "+v3+"\n2 open "+v4+"\n" {
		t.Errorf("superseded with human commits: pulls %q\n%s", o.file("pulls"), r.out)
	}
	if strings.Contains(o.file("log"), "force") {
		t.Error("gh was asked to force something")
	}
}

// A newer release closes the older pull request and deletes its branch
// when both are still the updater's alone; a release whose pull request
// was closed is not proposed again; and an older release never closes a
// newer one.
func TestUpdater_Supersede(t *testing.T) {
	o := newUpdaterOrigin(t)
	const v3, v4 = "engine-update/v0.3.0", "engine-update/v0.4.0"
	if r := o.publish("v0.3.0"); r.state != "created" {
		t.Fatalf("%+v", r)
	}
	r := o.publish("v0.4.0")
	if r.state != "created" || r.number != "2" {
		t.Fatalf("%+v", r)
	}
	if o.tip(v3) != "" || o.file("pulls") != "1 closed "+v3+"\n2 open "+v4+"\n" || !strings.Contains(o.file("comments.1"), "Superseded by #2, which upgrades to v0.4.0") {
		t.Errorf("after the newer release: tip %q, pulls %q, comment %q", o.tip(v3), o.file("pulls"), o.file("comments.1"))
	}
	// The closed release again (a re-run of an old run): declined, nothing
	// pushed, nothing opened, nothing closed.
	r = o.publish("v0.3.0")
	if r.code != 0 || r.state != "declined" || o.tip(v3) != "" || o.file("pulls") != "1 closed "+v3+"\n2 open "+v4+"\n" {
		t.Errorf("a closed release: %+v, tip %q, pulls %q", r, o.tip(v3), o.file("pulls"))
	}
	if !strings.Contains(r.out, "was closed, so v0.3.0 is not proposed again") {
		t.Errorf("no notice:\n%s", r.out)
	}
	// The owner closes #2 too (declines v0.4.0) and deletes the branch: the
	// next weekly run does not reopen the question.
	if err := os.WriteFile(filepath.Join(o.state, "pulls"), []byte("1 closed "+v3+"\n2 closed "+v4+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, o.origin, "update-ref", "-d", "refs/heads/"+v4)
	if r = o.publish("v0.4.0"); r.state != "declined" || o.tip(v4) != "" {
		t.Errorf("a declined release: %+v, tip %q", r, o.tip(v4))
	}
}

// A branch of the updater's name that the updater did not write (no pull
// request yet) is not adopted either.
func TestUpdater_ForeignBranch(t *testing.T) {
	o := newUpdaterOrigin(t)
	work := o.clone()
	writeFile(t, work, "README.md", []byte("mine\n"))
	gitIn(t, work, "add", "-A")
	gitIn(t, work, "commit", "-q", "-m", "chore(deps): upgrade github-yaml engine to v0.3.0\n\nEngine-Update-Version: v0.3.0")
	gitIn(t, work, "push", "-q", "origin", "HEAD:engine-update/v0.3.0")
	foreign := o.tip("engine-update/v0.3.0")
	if r := o.publish("v0.3.0"); r.code != 1 || o.tip("engine-update/v0.3.0") != foreign || o.file("pulls") != "" {
		t.Errorf("a foreign branch: %+v, pulls %q", r, o.file("pulls"))
	}
}
