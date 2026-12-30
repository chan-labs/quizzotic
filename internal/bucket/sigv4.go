// SPDX-License-Identifier: Apache-2.0

package bucket

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	algorithm  = "AWS4-HMAC-SHA256"
	service    = "s3"
	amzFormat  = "20060102T150405Z"
	dateFormat = "20060102"
)

type signer struct {
	accessKeyID, secretAccessKey, region string
}

// sign adds the x-amz-date, x-amz-content-sha256 and Authorization headers to
// req (AWS Signature Version 4, single-chunk). Every header already on req is
// signed, as is the host. It also sets URL.RawPath, so the path sent is the
// path signed.
func (s signer) sign(req *http.Request, payloadHash string, now time.Time) {
	now = now.UTC()
	req.Header.Set("X-Amz-Date", now.Format(amzFormat))
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	headers := map[string]string{"host": host}
	for name, values := range req.Header {
		trimmed := make([]string, len(values))
		for i, v := range values {
			trimmed[i] = strings.Join(strings.Fields(v), " ")
		}
		headers[strings.ToLower(name)] = strings.Join(trimmed, ",")
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	slices.Sort(names)

	path := req.URL.Path
	if path == "" {
		path = "/"
	}
	req.URL.RawPath = uriEncode(path, true)

	var canonical strings.Builder
	canonical.WriteString(req.Method + "\n" + req.URL.RawPath + "\n" + canonicalQuery(req) + "\n")
	for _, name := range names {
		canonical.WriteString(name + ":" + headers[name] + "\n")
	}
	signed := strings.Join(names, ";")
	canonical.WriteString("\n" + signed + "\n" + payloadHash)

	scope := now.Format(dateFormat) + "/" + s.region + "/" + service + "/aws4_request"
	toSign := algorithm + "\n" + now.Format(amzFormat) + "\n" + scope + "\n" + hashHex([]byte(canonical.String()))

	key := []byte("AWS4" + s.secretAccessKey)
	for _, part := range []string{now.Format(dateFormat), s.region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	req.Header.Set("Authorization", algorithm+" Credential="+s.accessKeyID+"/"+scope+
		",SignedHeaders="+signed+",Signature="+hex.EncodeToString(hmacSHA256(key, toSign)))
}

func canonicalQuery(req *http.Request) string {
	var pairs [][2]string
	for name, values := range req.URL.Query() {
		for _, v := range values {
			pairs = append(pairs, [2]string{uriEncode(name, false), uriEncode(v, false)})
		}
	}
	slices.SortFunc(pairs, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p[0] + "=" + p[1]
	}
	return strings.Join(out, "&")
}

// uriEncode percent-encodes every byte except the RFC 3986 unreserved
// characters (and "/" when keepSlash), as Signature Version 4 requires.
func uriEncode(s string, keepSlash bool) string {
	const upper = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '.', c == '_', c == '~', c == '/' && keepSlash:
			b.WriteByte(c)
		default:
			b.Write([]byte{'%', upper[c>>4], upper[c&15]})
		}
	}
	return b.String()
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
