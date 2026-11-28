package runner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// deleteObject deletes bucket/key on the S3 endpoint (path style), signed
// with AWS Signature Version 4 from AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY
// and optional AWS_SESSION_TOKEN — the variables the S3 backend reads.
// Terraform has no command that deletes a state object, hence this one
// direct call.
func deleteObject(endpoint, region, bucket, key string) error {
	ak, sk := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
	if ak == "" || sk == "" {
		return fmt.Errorf("s3: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY must be set to delete %s", key)
	}
	base, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil {
		return fmt.Errorf("s3: endpoint: %w", err)
	}
	path := base.Path + "/" + uriEncode(bucket) + "/" + uriEncode(key)
	u := *base
	u.RawPath, u.Path = path, base.Path+"/"+bucket+"/"+key
	req, err := http.NewRequest(http.MethodDelete, u.String(), nil)
	if err != nil {
		return fmt.Errorf("s3: %w", err)
	}
	t := now().UTC()
	hdr := map[string]string{
		"host":                 u.Host,
		"x-amz-content-sha256": emptySHA256,
		"x-amz-date":           t.Format("20060102T150405Z"),
	}
	if tok := os.Getenv("AWS_SESSION_TOKEN"); tok != "" {
		hdr["x-amz-security-token"] = tok
	}
	for k, v := range hdr {
		if k != "host" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Authorization", signV4(http.MethodDelete, path, "", hdr, emptySHA256, ak, sk, region, "s3", t))
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("s3: DELETE %s: %w", key, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("s3: DELETE %s: %s %s", key, resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

// uriEncode is SigV4's UriEncode with '/' kept (S3 object keys).
func uriEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-._~/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// signV4 returns the Authorization header value for a request whose
// canonical URI is path (already encoded), canonical query is query, and
// signed headers are headers (lower-case names, host included).
func signV4(method, path, query string, headers map[string]string, payloadHash, ak, sk, region, service string, t time.Time) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + strings.TrimSpace(headers[k]) + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{method, path, query, ch.String(), signed, payloadHash}, "\n")

	date := t.UTC().Format("20060102")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + t.UTC().Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(sum[:])

	mac := func(key []byte, msg string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(msg))
		return h.Sum(nil)
	}
	k := mac([]byte("AWS4"+sk), date)
	k = mac(k, region)
	k = mac(k, service)
	k = mac(k, "aws4_request")
	sig := hex.EncodeToString(mac(k, toSign))
	return "AWS4-HMAC-SHA256 Credential=" + ak + "/" + scope + ", SignedHeaders=" + signed + ", Signature=" + sig
}
