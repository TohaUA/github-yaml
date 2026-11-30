package scaffold

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The caller pin is the commit the release tag points to, read from the Go
// proxy's Origin and from git ls-remote; a disagreement or no answer at all
// is refused, never guessed (design §8.1).
func TestResolveSHA(t *testing.T) {
	const (
		commit = "0123456789abcdef0123456789abcdef01234567"
		other  = "89abcdef0123456789abcdef0123456789abcdef"
		tagObj = "fedcba9876543210fedcba9876543210fedcba98"
	)
	origin := func(hash string) string {
		return fmt.Sprintf(`{"Path":"github.com/TohaUA/github-yaml","Version":"v0.3.0","Origin":{"VCS":"git","URL":"https://github.com/TohaUA/github-yaml","Hash":%q,"Ref":"refs/tags/v0.3.0"}}`, hash)
	}
	noOrigin := `{"Path":"github.com/TohaUA/github-yaml","Version":"v0.3.0"}`
	annotated := tagObj + "\trefs/tags/v0.3.0\n" + commit + "\trefs/tags/v0.3.0^{}\n"
	lightweight := commit + "\trefs/tags/v0.3.0\n"
	fail := errors.New("exit status 1")
	for _, tc := range []struct {
		name          string
		goOut, gitOut string
		goErr, gitErr error
		want, wantErr string
	}{
		{name: "origin equals ls-remote (annotated, peeled)", goOut: origin(commit), gitOut: annotated, want: commit},
		{name: "origin equals ls-remote (lightweight)", goOut: origin(commit), gitOut: lightweight, want: commit},
		// The peeled line names the commit; the tag line of an annotated
		// tag names the tag object, whatever order ls-remote prints them.
		{name: "peeled line preferred, listed first", goOut: origin(commit), gitOut: commit + "\trefs/tags/v0.3.0^{}\n" + tagObj + "\trefs/tags/v0.3.0\n", want: commit},
		{name: "origin vs tag object only", goOut: origin(commit), gitOut: tagObj + "\trefs/tags/v0.3.0\n", wantErr: "refusing to guess"},
		{name: "mismatch", goOut: origin(other), gitOut: annotated, wantErr: "refusing to guess"},
		{name: "origin null: ls-remote alone", goOut: noOrigin, gitOut: annotated, want: commit},
		{name: "proxy fails: ls-remote alone", goErr: fail, gitOut: lightweight, want: commit},
		{name: "ls-remote fails: origin alone", goOut: origin(commit), gitErr: fail, want: commit},
		{name: "ls-remote has no such tag: origin alone", goOut: origin(commit), gitOut: "", want: commit},
		{name: "neither answers", goErr: fail, gitErr: fail, wantErr: "cannot resolve"},
		// go mod download -json puts its reason on stdout.
		{name: "proxy reason reported", goOut: `{"Error":"github.com/TohaUA/github-yaml@v0.3.0: invalid version: unknown revision v0.3.0"}`, goErr: fail, gitOut: "", wantErr: "unknown revision v0.3.0"},
		{name: "origin null and no tag", goOut: noOrigin, gitOut: "", wantErr: "cannot resolve"},
		{name: "malformed origin hash", goOut: origin("abc"), gitOut: "", wantErr: "cannot resolve"},
		{name: "malformed ls-remote sha", goOut: noOrigin, gitOut: "zzz\trefs/tags/v0.3.0\n", wantErr: "cannot resolve"},
		{name: "unparsable proxy answer", goOut: "not json", gitOut: lightweight, want: commit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			run := func(name string, args ...string) ([]byte, error) {
				calls = append(calls, name+" "+strings.Join(args, " "))
				switch name {
				case "go":
					return []byte(tc.goOut), tc.goErr
				case "git":
					return []byte(tc.gitOut), tc.gitErr
				}
				return nil, fmt.Errorf("unexpected command %s", name)
			}
			got, err := resolveSHA(run, "v0.3.0")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("resolveSHA = %q, %v; want an error containing %q", got, err, tc.wantErr)
				}
				if got != "" {
					t.Errorf("resolveSHA returned %q along with an error", got)
				}
			} else if err != nil || got != tc.want {
				t.Errorf("resolveSHA = %q, %v; want %q", got, err, tc.want)
			}
			want := []string{
				"go mod download -json github.com/TohaUA/github-yaml@v0.3.0",
				"git ls-remote https://github.com/TohaUA/github-yaml refs/tags/v0.3.0 refs/tags/v0.3.0^{}",
			}
			if strings.Join(calls, "\n") != strings.Join(want, "\n") {
				t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	// A version is checked before any command runs: it lands in argv.
	for _, v := range []string{"", "main", "v0.3", "--upload-pack=x", "v0.3.0 x", "v0.3.0^{}"} {
		called := false
		_, err := resolveSHA(func(string, ...string) ([]byte, error) { called = true; return nil, nil }, v)
		if err == nil || called {
			t.Errorf("version %q: err %v, ran a command %v", v, err, called)
		}
	}
	if got, err := resolveSHA(func(name string, _ ...string) ([]byte, error) {
		if name == "go" {
			return []byte(origin(commit)), nil
		}
		return []byte(commit + "\trefs/tags/v0.3.0-rc.1\n"), nil
	}, "v0.3.0-rc.1"); err != nil || got != commit {
		t.Errorf("rc version: %q, %v", got, err)
	}
}
