// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	maxObject = 32 << 20
	clockSkew = 15 * time.Minute
)

// Server is the stand-in bucket.
type Server struct {
	Dir, Bucket, Region          string
	AccessKeyID, SecretAccessKey string
	// Now is the clock; nil means time.Now (tests set it).
	Now func() time.Time
}

// ServeHTTP handles path-style PUT, GET and DELETE of one object.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxObject))
	if err != nil {
		fail(w, http.StatusBadRequest, "EntityTooLarge")
		return
	}
	if code := s.verify(r, body); code != "" {
		// An unsigned request is dev.sh asking whether this is up yet.
		if r.Header.Get("Authorization") != "" {
			slog.Warn("dev bucket refused a request", "method", r.Method, "code", code)
		}
		fail(w, http.StatusForbidden, code)
		return
	}
	name, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if name != s.Bucket {
		fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	if key == "" || r.URL.RawQuery != "" {
		fail(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	// The file name is a hash of the key, so no key can leave the directory.
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(s.Dir, hex.EncodeToString(sum[:])) // safe for G304 and G703 below
	switch r.Method {
	case http.MethodPut:
		err = write(path+".type", []byte(r.Header.Get("Content-Type")))
		if err == nil {
			err = write(path, body)
		}
	case http.MethodGet:
		var data, contentType []byte
		if data, err = os.ReadFile(path); err == nil { //nolint:gosec // the name is a hash of the key, or our own temp file
			contentType, err = os.ReadFile(path + ".type") //nolint:gosec // the name is a hash of the key, or our own temp file
		}
		if errors.Is(err, fs.ErrNotExist) {
			fail(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		if err == nil {
			w.Header().Set("Content-Type", string(contentType))
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
			return
		}
	case http.MethodDelete:
		for _, p := range []string{path, path + ".type"} {
			if rmErr := os.Remove(p); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) { //nolint:gosec // the name is a hash of the key, or our own temp file
				err = rmErr
			}
		}
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	default:
		fail(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
		return
	}
	if err != nil {
		slog.Error("dev bucket", "error", err)
		fail(w, http.StatusInternalServerError, "InternalError")
	}
}

func write(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".put-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path) //nolint:gosec // the name is a hash of the key, or our own temp file
	}
	if err != nil {
		_ = os.Remove(f.Name()) //nolint:gosec // the name is a hash of the key, or our own temp file
	}
	return err
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_ = xml.NewEncoder(w).Encode(struct {
		XMLName xml.Name `xml:"Error"`
		Code    string
	}{Code: code})
}

// verify checks the request's Signature Version 4 header authentication and
// returns the S3 error code, or "" when it is good. It is deliberately written
// apart from internal/bucket's signer. It is strict: the path and query must
// arrive already in canonical form.
func (s *Server) verify(r *http.Request, body []byte) string {
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
	if !ok {
		return "AccessDenied"
	}
	fields := map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		fields[k] = v
	}
	cred := strings.Split(fields["Credential"], "/")
	if len(cred) != 5 || cred[0] != s.AccessKeyID {
		return "InvalidAccessKeyId"
	}
	date := r.Header.Get("X-Amz-Date")
	at, err := time.Parse("20060102T150405Z", date)
	if err != nil || cred[1] != date[:8] || cred[2] != s.Region || cred[3] != "s3" || cred[4] != "aws4_request" {
		return "AuthorizationHeaderMalformed"
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	if d := now().Sub(at); d > clockSkew || d < -clockSkew {
		return "RequestTimeTooSkewed"
	}
	sum := sha256.Sum256(body)
	payload := r.Header.Get("X-Amz-Content-Sha256")
	if payload != hex.EncodeToString(sum[:]) {
		return "XAmzContentSHA256Mismatch"
	}

	signed := strings.Split(fields["SignedHeaders"], ";")
	// Host and every x-amz-* header must be covered by the signature.
	required := []string{"host"}
	for name := range r.Header {
		if l := strings.ToLower(name); strings.HasPrefix(l, "x-amz-") {
			required = append(required, l)
		}
	}
	for _, name := range required {
		if !slices.Contains(signed, name) {
			return "AccessDenied"
		}
	}
	var headers strings.Builder
	for _, name := range signed {
		value := r.Host
		if name != "host" {
			value = strings.Join(r.Header.Values(name), ",")
		}
		headers.WriteString(name + ":" + strings.Join(strings.Fields(value), " ") + "\n")
	}

	path, query, _ := strings.Cut(r.RequestURI, "?")
	var params []string
	if query != "" {
		for _, p := range strings.Split(query, "&") {
			if !strings.Contains(p, "=") {
				p += "="
			}
			params = append(params, p)
		}
		slices.Sort(params)
	}
	if !canonicalPath(path) {
		return "SignatureDoesNotMatch"
	}
	canonical := strings.Join([]string{r.Method, path, strings.Join(params, "&"), headers.String(), fields["SignedHeaders"], payload}, "\n")
	csum := sha256.Sum256([]byte(canonical))
	scope := strings.Join(cred[1:], "/")
	toSign := "AWS4-HMAC-SHA256\n" + date + "\n" + scope + "\n" + hex.EncodeToString(csum[:])

	key := []byte("AWS4" + s.SecretAccessKey)
	for _, part := range append(cred[1:], toSign) {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(part))
		key = m.Sum(nil)
	}
	got, err := hex.DecodeString(fields["Signature"])
	if err != nil || !hmac.Equal(got, key) {
		return "SignatureDoesNotMatch"
	}
	return ""
}

// canonicalPath reports whether every byte of path is unreserved, "/" or an
// upper-case percent escape of a byte that needs one.
func canonicalPath(path string) bool {
	decoded, err := url.PathUnescape(path)
	if err != nil {
		return false
	}
	var want strings.Builder
	for _, c := range []byte(decoded) {
		if c == '/' || c == '-' || c == '.' || c == '_' || c == '~' ||
			('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
			want.WriteByte(c)
			continue
		}
		want.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
	}
	return want.String() == path
}
