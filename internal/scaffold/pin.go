package scaffold

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// WorkflowRef is the uses: value of a caller that calls the engine workflow
// file: the engine's address built from its module path (never typed in a
// template, CONTRIBUTING.md#no-owner-specific-data), pinned to EngineSHA
// with the release tag as a comment (docs/ci.md#architecture).
func (o InitOptions) WorkflowRef(file string) string {
	return strings.TrimPrefix(o.EnginePath(), "github.com/") + "/.github/workflows/" + file + "@" + o.EngineSHA + " # " + o.EngineVersion
}

var (
	// releaseRe is a version resolveSHA accepts; it lands in argv and in a
	// git ref, so nothing else is passed on.
	releaseRe = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)
	shaRe     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ResolveEngineSHA returns the commit the engine's release tag version
// points to (docs/ci.md#architecture). It asks the Go proxy (go mod download
// -json, the Origin hash) from a temporary directory, so it needs no config
// repo, and git ls-remote on the engine repository. It refuses when the two
// disagree or when neither answers; one answer alone is used.
func ResolveEngineSHA(version string) (string, error) {
	dir, err := os.MkdirTemp("", "github-yaml-resolve-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	return resolveSHA(runIn(dir), version)
}

// runIn runs a command in dir, outside any module and workspace, and never
// prompts for credentials.
func runIn(dir string) func(name string, args ...string) ([]byte, error) {
	return func(name string, args ...string) ([]byte, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GIT_TERMINAL_PROMPT=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
}

// resolveSHA is ResolveEngineSHA with the commands run by run.
func resolveSHA(run func(name string, args ...string) ([]byte, error), version string) (string, error) {
	if !releaseRe.MatchString(version) {
		return "", fmt.Errorf("resolve engine commit: version %q is not vX.Y.Z", version)
	}
	mod := strings.TrimSuffix(ToolPackage, "/cmd/github-yaml")
	tag := "refs/tags/" + version

	var origin string
	var originErr error
	out, err := run("go", "mod", "download", "-json", mod+"@"+version)
	var info struct {
		Error  string
		Origin *struct{ Hash string }
	}
	switch {
	case err != nil:
		// go mod download -json reports why on stdout, in Error.
		if json.Unmarshal(out, &info) == nil && info.Error != "" {
			err = fmt.Errorf("go mod download: %s", info.Error)
		}
		originErr = err
	case json.Unmarshal(out, &info) != nil:
		originErr = errors.New("go mod download: unreadable answer")
	case info.Origin == nil:
		originErr = errors.New("go mod download: the proxy gave no Origin")
	case !shaRe.MatchString(info.Origin.Hash):
		originErr = fmt.Errorf("go mod download: Origin hash %q is not a commit SHA", info.Origin.Hash)
	default:
		origin = info.Origin.Hash
	}

	var remote string
	var remoteErr error
	out, err = run("git", "ls-remote", "https://"+mod, tag, tag+"^{}")
	if err != nil {
		remoteErr = err
	} else {
		// An annotated tag lists the tag object under the tag and the commit
		// under tag^{}; a lightweight tag lists only the commit.
		var plain, peeled string
		for _, l := range strings.Split(string(out), "\n") {
			sha, ref, ok := strings.Cut(strings.TrimSpace(l), "\t")
			if !ok || !shaRe.MatchString(sha) {
				continue
			}
			switch ref {
			case tag:
				plain = sha
			case tag + "^{}":
				peeled = sha
			}
		}
		remote = peeled
		if remote == "" {
			remote = plain
		}
		if remote == "" {
			remoteErr = fmt.Errorf("git ls-remote: no tag %s", version)
		}
	}

	switch {
	case origin != "" && remote != "" && origin != remote:
		return "", fmt.Errorf("resolve engine commit for %s: the Go proxy says %s, git ls-remote says %s; refusing to guess", version, origin, remote)
	case origin != "":
		return origin, nil
	case remote != "":
		return remote, nil
	}
	return "", fmt.Errorf("cannot resolve the engine commit for %s: %v; %v", version, originErr, remoteErr)
}
