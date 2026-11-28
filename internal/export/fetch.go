package export

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// fetcher wraps the read-only client with the helpers export needs. Every
// call is a GET.
type fetcher struct {
	c   *ghapi.Client
	ctx context.Context
}

func seg(s string) string { return url.PathEscape(s) }

// branchSeg escapes a branch name but keeps its slashes, which GitHub
// accepts verbatim in /branches/{branch}.
func branchSeg(s string) string { return strings.ReplaceAll(url.PathEscape(s), "%2F", "/") }

func withPerPage(path string) string {
	if strings.Contains(path, "?") {
		return path + "&per_page=100"
	}
	return path + "?per_page=100"
}

// get decodes one object; numbers stay json.Number.
func (f fetcher) get(path string, out any) error {
	var raw json.RawMessage
	if err := f.c.Get(f.ctx, path, &raw); err != nil {
		return err
	}
	return decode(raw, out)
}

func decode(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(out)
}

// list GETs every page of a JSON-array endpoint.
func list[T any](f fetcher, path string) ([]T, error) {
	return ghapi.GetAll[T](f.ctx, f.c, withPerPage(path))
}

// wrapped GETs every page of an endpoint that returns {total_count, <key>: [...]}.
func wrapped[T any](f fetcher, path, key string) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var raw map[string]json.RawMessage
		if err := f.c.Get(f.ctx, fmt.Sprintf("%s&page=%d", withPerPage(path), page), &raw); err != nil {
			return nil, err
		}
		var total int
		if err := json.Unmarshal(raw["total_count"], &total); err != nil {
			return nil, fmt.Errorf("export: GET %s: total_count: %w", path, err)
		}
		var items []T
		if b, ok := raw[key]; ok {
			if err := decode(b, &items); err != nil {
				return nil, fmt.Errorf("export: GET %s: %s: %w", path, key, err)
			}
		}
		all = append(all, items...)
		if len(items) == 0 || len(all) >= total {
			return all, nil
		}
	}
}

// count returns the total_count of a wrapped list.
func (f fetcher) count(path string) (int, error) {
	var r struct {
		Total int `json:"total_count"`
	}
	err := f.c.Get(f.ctx, withPerPage(path), &r)
	return r.Total, err
}

// status reports whether err is a GitHub API error with that status.
func status(err error, code int) bool {
	var ae *ghapi.APIError
	return errors.As(err, &ae) && ae.Status == code
}

// unreadable formats an optional endpoint the token could not read.
func unreadable(what string, err error) string {
	var ae *ghapi.APIError
	if errors.As(err, &ae) {
		return fmt.Sprintf("%s: not readable with this token (HTTP %d %s)", what, ae.Status, http.StatusText(ae.Status))
	}
	return fmt.Sprintf("%s: not readable (%v)", what, err)
}

// optional maps a 403/404 on an endpoint that may be unavailable to the
// token (or plan) into an unsupported entry instead of failing the export.
func optional(err error) bool {
	return status(err, http.StatusForbidden) || status(err, http.StatusNotFound)
}
