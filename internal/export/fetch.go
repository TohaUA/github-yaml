package export

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
)

// fetcher wraps the read-only client with the helpers export needs. Every
// call is a GET, or a read-only GraphQL query (ghapi refuses mutations).
type fetcher struct {
	c   *ghapi.Client
	ctx context.Context
}

func seg(s string) string { return url.PathEscape(s) }

func withPerPage(path string) string {
	if strings.Contains(path, "?") {
		return path + "&per_page=100"
	}
	return path + "?per_page=100"
}

// get decodes one object; numbers stay json.Number.
func (f fetcher) get(path string, out any) error {
	return imports.GetJSON(f.ctx, f.c, path, out)
}

// list GETs every page of a JSON-array endpoint.
func list[T any](f fetcher, path string) ([]T, error) {
	return imports.List[T](f.ctx, f.c, path)
}

// wrapped GETs every page of an endpoint that returns {total_count, <key>: [...]}.
func wrapped[T any](f fetcher, path, key string) ([]T, error) {
	return imports.Wrapped[T](f.ctx, f.c, path, key)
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
func status(err error, code int) bool { return imports.IsStatus(err, code) }

// unreadable formats an optional endpoint the token could not read. A 403
// whose body says code scanning is not enabled is a plan limit instead (the
// repository has no Advanced Security, sold now as Code Security), and says
// so; the line then no longer starts with "not readable", so
// export --check-unsupported compares it as a known line.
func unreadable(what string, err error) string {
	var ae *ghapi.APIError
	if errors.As(err, &ae) {
		if ae.Status == http.StatusForbidden && codeScanningNotEnabled(ae.Message) {
			return fmt.Sprintf("%s: not available without Advanced Security (HTTP %d %s)", what, ae.Status, http.StatusText(ae.Status))
		}
		return fmt.Sprintf("%s: not readable with this token (HTTP %d %s)", what, ae.Status, http.StatusText(ae.Status))
	}
	return fmt.Sprintf("%s: not readable (%v)", what, err)
}

// codeScanningNotEnabled reports whether a 403 message is GitHub refusing
// code scanning because the repository does not have it, as observed on
// 2026-12-03: "Code scanning is not enabled for this repository. ..." (a
// user-owned private repository) and "Code Security must be enabled for this
// repository to use code scanning." (an organization without Code Security).
// A token missing the permission answers "Resource not accessible by ...".
func codeScanningNotEnabled(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "code scanning") &&
		(strings.Contains(m, "is not enabled for this repository") || strings.Contains(m, "must be enabled for this repository"))
}

// optional maps a 403/404 on an endpoint that may be unavailable to the
// token (or plan) into an unsupported entry instead of failing the export.
// A rate limit that outlasted the wait cap or the retry budget also unwraps
// to a 403, but says nothing about the token: it fails the export.
func optional(err error) bool {
	if errors.Is(err, ghapi.ErrRateLimited) {
		return false
	}
	return status(err, http.StatusForbidden) || status(err, http.StatusNotFound)
}
