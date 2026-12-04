package dependabot

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
	"gopkg.in/yaml.v3"
)

const primary = ".github/dependabot.yml"
const alternate = ".github/dependabot.yaml"

// Plan contains the reviewed file revision and only additive label writes
// for a repository whose labels are otherwise unmanaged.
type Plan struct {
	Path    string           `json:"path,omitempty"`
	OldSHA  string           `json:"old_sha,omitempty"`
	Content string           `json:"content,omitempty"`
	Labels  map[string]Label `json:"labels,omitempty"`
}

type file struct{ SHA, Content, Encoding string }

func status(err error, code int) bool {
	var api *ghapi.APIError
	return errors.As(err, &api) && api.Status == code
}
func read(ctx context.Context, c *ghapi.Client, base, path, ref string) (file, error) {
	var f file
	endpoint := base + "/contents/" + path
	if ref != "" {
		endpoint += "?ref=" + url.QueryEscape(ref)
	}
	err := c.Get(ctx, endpoint, &f)
	if status(err, 404) {
		return file{}, nil
	}
	if err != nil {
		return file{}, err
	}
	if f.Encoding != "base64" || f.SHA == "" {
		return file{}, fmt.Errorf("cannot read %s", path)
	}
	raw, err := base64.StdEncoding.DecodeString(f.Content)
	f.Content = string(raw)
	return f, err
}

func equivalent(a, b string) bool {
	if a == b {
		return true
	}
	var left, right map[string]any
	return yaml.Unmarshal([]byte(a), &left) == nil && yaml.Unmarshal([]byte(b), &right) == nil && reflect.DeepEqual(left, right)
}

func current(ctx context.Context, c *ghapi.Client, base string) (string, file, error) {
	first, err := read(ctx, c, base, primary, "")
	if err != nil {
		return "", file{}, err
	}
	second, err := read(ctx, c, base, alternate, "")
	if err != nil {
		return "", file{}, err
	}
	if second.SHA != "" {
		if first.SHA != "" {
			return "", file{}, fmt.Errorf("both Dependabot config filenames exist")
		}
		return alternate, second, nil
	}
	return primary, first, nil
}

func Inspect(ctx context.Context, c *ghapi.Client, owner, repo string, want Desired, managed, creating bool) (*Plan, error) {
	if want.Content == "" {
		return nil, nil
	}
	p := &Plan{Path: primary, Content: want.Content}
	base := "/repos/" + owner + "/" + repo
	if !creating {
		if _, err := targetBranch(ctx, c, base); err != nil {
			return nil, err
		}
		var err error
		var f file
		p.Path, f, err = current(ctx, c, base)
		if err != nil {
			return nil, err
		}
		p.OldSHA = f.SHA
		if strings.HasPrefix(f.Content, "# Managed by github-yaml ") && !equivalent(f.Content, want.Content) {
			return nil, fmt.Errorf("%s is managed by the github-yaml scaffold; keep the scaffold policy or remove this selection", p.Path)
		}
		if equivalent(f.Content, want.Content) {
			p.Content = ""
			p.Path = ""
			p.OldSHA = ""
		}
	}
	if !managed && len(want.Labels) > 0 {
		live := map[string]bool{}
		if !creating {
			labels, err := imports.Labels(ctx, c, owner, repo)
			if err != nil {
				return nil, err
			}
			for _, l := range labels {
				live[strings.ToLower(l.Name)] = true
			}
		}
		for name, l := range want.Labels {
			if !live[strings.ToLower(name)] {
				if p.Labels == nil {
					p.Labels = map[string]Label{}
				}
				p.Labels[name] = l
			}
		}
	}
	if p.Content == "" && len(p.Labels) == 0 {
		return nil, nil
	}
	return p, nil
}

var ErrPartial = errors.New("Dependabot reconciliation stopped after a GitHub write")

// Apply provisions missing labels, then proposes the file through a pull
// request. A retry uses the same branch for the same source and destination.
func Apply(ctx context.Context, c *ghapi.Client, owner, repo string, p Plan) (err error) {
	wrote := false
	defer func() {
		if err != nil && wrote {
			err = errors.Join(ErrPartial, err)
		}
	}()
	base := "/repos/" + owner + "/" + repo
	defaultBranch, err := targetBranch(ctx, c, base)
	if err != nil {
		return err
	}
	// Validate the saved file change before performing any additive label writes.
	propose := false
	if p.Content != "" {
		path, live, err := current(ctx, c, base)
		if err != nil {
			return err
		}
		propose = !equivalent(live.Content, p.Content)
		if propose && (path != p.Path || live.SHA != p.OldSHA) {
			return fmt.Errorf("Dependabot file changed since plan; plan again")
		}
	}
	names := make([]string, 0, len(p.Labels))
	for name := range p.Labels {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		label := p.Labels[name]
		err := c.Do(ctx, http.MethodPost, base+"/labels", map[string]string{"name": name, "color": label.Color, "description": label.Description}, nil)
		if err == nil {
			wrote = true
		}
		if status(err, 422) {
			err = c.Get(ctx, base+"/labels/"+url.PathEscape(name), nil)
		}
		if err != nil {
			return err
		}
	}
	if !propose {
		return nil
	}
	path := p.Path
	hash := sha256.Sum256([]byte(defaultBranch + "\x00" + path + "\x00" + p.OldSHA + "\x00" + p.Content))
	branch := fmt.Sprintf("github-yaml/dependabot-%x", hash[:12])
	if branch == defaultBranch {
		return fmt.Errorf("generated branch equals the default branch")
	}
	ref := func(branch string) (string, error) {
		var result struct{ Object struct{ SHA string } }
		err := c.Get(ctx, base+"/git/ref/heads/"+url.PathEscape(branch), &result)
		return result.Object.SHA, err
	}
	baseSHA, err := ref(defaultBranch)
	if err != nil {
		return err
	}
	head, err := ref(branch)
	if status(err, 404) {
		err = c.Do(ctx, "POST", base+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": baseSHA}, nil)
		if err == nil {
			wrote = true
		}
		if err != nil && !status(err, 422) {
			return err
		}
		head, err = ref(branch)
	}
	if err != nil {
		return err
	}
	proposal, err := read(ctx, c, base, path, branch)
	if err != nil {
		return err
	}
	if proposal.Content != p.Content {
		if head != baseSHA {
			// A retry can find the unmodified proposal branch behind a newer base.
			var comparison struct{ Status string }
			if err = c.Get(ctx, base+"/compare/"+url.PathEscape(defaultBranch)+"..."+url.PathEscape(branch), &comparison); err != nil {
				return err
			}
			if comparison.Status != "behind" {
				return fmt.Errorf("proposal branch diverged; inspect %s", branch)
			}
		}
		if proposal.SHA != p.OldSHA {
			return fmt.Errorf("proposal branch diverged; inspect %s", branch)
		}
		body := map[string]string{"branch": branch, "message": "chore: sync Dependabot configuration", "content": base64.StdEncoding.EncodeToString([]byte(p.Content))}
		if proposal.SHA != "" {
			body["sha"] = proposal.SHA
		}
		if err = c.Do(ctx, "PUT", base+"/contents/"+path, body, nil); err != nil {
			return err
		}
		wrote = true
	}
	// Refuse to propose unrelated changes, including changes a contributor
	// added to a retained branch between a failed write and its retry.
	var diff struct {
		Files []struct{ Filename, Status string }
	}
	if err = c.Get(ctx, base+"/compare/"+url.PathEscape(defaultBranch)+"..."+url.PathEscape(branch), &diff); err != nil {
		return err
	}
	if len(diff.Files) != 1 || diff.Files[0].Filename != path || (diff.Files[0].Status != "modified" && diff.Files[0].Status != "added") {
		return fmt.Errorf("unexpected changes on proposal branch %s", branch)
	}
	query := url.Values{"head": {owner + ":" + branch}, "base": {defaultBranch}, "state": {"open"}}
	var pulls []struct{ Number int }
	if err = c.Get(ctx, base+"/pulls?"+query.Encode(), &pulls); err != nil {
		return err
	}
	if len(pulls) > 0 {
		return nil
	}
	err = c.Do(ctx, "POST", base+"/pulls", map[string]string{"head": branch, "base": defaultBranch, "title": "chore: sync Dependabot configuration", "body": "Generated from the repository’s enabled ecosystems and shared github-yaml policy."}, nil)
	if status(err, 422) {
		if readErr := c.Get(ctx, base+"/pulls?"+query.Encode(), &pulls); readErr == nil && len(pulls) > 0 {
			return nil
		}
	}
	return err
}

func targetBranch(ctx context.Context, c *ghapi.Client, base string) (string, error) {
	var r struct {
		Branch         string `json:"default_branch"`
		Archived, Fork bool
	}
	if err := c.Get(ctx, base, &r); err != nil {
		return "", err
	}
	if r.Archived || r.Fork || r.Branch == "" {
		return "", fmt.Errorf("repository has no writable non-fork target")
	}
	return r.Branch, nil
}
