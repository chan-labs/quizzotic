// SPDX-License-Identifier: Apache-2.0

package bucket

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/chan-labs/quizzotic/internal/platform"
)

const (
	// WriteTimeout bounds one whole Put or Delete. Collection of pending
	// uploads relies on writes ending well within an hour.
	WriteTimeout = 2 * time.Minute
	// ResponseTimeout bounds the wait for response headers.
	ResponseTimeout = 30 * time.Second
	// ReadIdleTimeout bounds one wait for more of an object being read. Get
	// has no overall timeout, so a slow reader is never cut off.
	ReadIdleTimeout = 30 * time.Second

	dialTimeout = 10 * time.Second
	// maxErrorBody is how much of an error response is read for its code.
	maxErrorBody = 4 << 10
)

// Options describes one bucket. All fields but Prefix and PathStyle are required.
type Options struct {
	// Endpoint is the service's http or https URL, without a path.
	Endpoint string
	Region   string
	Bucket   string
	// Prefix is put in front of every key, verbatim.
	Prefix string
	// PathStyle addresses the bucket as <endpoint>/<bucket>/<key>; otherwise
	// as <bucket>.<endpoint host>/<key>.
	PathStyle       bool
	AccessKeyID     string
	SecretAccessKey string
}

// Client is the S3-compatible Bucket.
type Client struct {
	signer signer
	// base is the bucket's URL; a key is appended to its path.
	base   url.URL
	prefix string
	http   *http.Client
	now    func() time.Time

	writeTimeout, readIdleTimeout time.Duration
}

var _ Bucket = (*Client)(nil)

// New returns a client for the bucket. It does not contact the service.
func New(o Options) (*Client, error) {
	u, err := url.Parse(o.Endpoint)
	// The endpoint is not echoed: a mistaken one may carry credentials.
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("bucket: endpoint must be an http(s) URL with only a host and port")
	}
	if o.Region == "" || o.Bucket == "" || o.AccessKeyID == "" || o.SecretAccessKey == "" {
		return nil, errors.New("bucket: region, bucket and both access keys are required")
	}
	base := url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	if o.PathStyle {
		base.Path = "/" + o.Bucket + "/"
	} else {
		base.Host = o.Bucket + "." + u.Host
	}

	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = dialTimeout
	t.ResponseHeaderTimeout = ResponseTimeout
	t.DisableCompression = true // the bytes read are the bytes stored

	return &Client{
		signer: signer{accessKeyID: o.AccessKeyID, secretAccessKey: o.SecretAccessKey, region: o.Region},
		base:   base,
		prefix: o.Prefix,
		// A redirect would need a new signature; treat it as a refusal.
		http: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		now:             time.Now,
		writeTimeout:    WriteTimeout,
		readIdleTimeout: ReadIdleTimeout,
	}, nil
}

// String keeps the access keys out of anything that prints a Client.
func (c *Client) String() string { return "bucket.Client(" + c.base.String() + ")" }

// GoString does the same for %#v.
func (c *Client) GoString() string { return c.String() }

// Put implements Bucket.
func (c *Client) Put(ctx context.Context, key string, data []byte, contentType string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	resp, err := c.do(ctx, "put", http.MethodPut, key, data, contentType) //nolint:bodyclose // drain closes it
	if err != nil {
		return err
	}
	drain(resp.Body)
	return nil
}

// Delete implements Bucket.
func (c *Client) Delete(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()
	resp, err := c.do(ctx, "delete", http.MethodDelete, key, nil, "") //nolint:bodyclose // drain closes it
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	drain(resp.Body)
	return nil
}

// Get implements Bucket.
func (c *Client) Get(ctx context.Context, key string) (Object, error) {
	ctx, cancel := context.WithCancel(ctx)
	resp, err := c.do(ctx, "get", http.MethodGet, key, nil, "") //nolint:bodyclose // the caller closes Object.Body
	if err != nil {
		cancel()
		return Object{}, err
	}
	timer := time.AfterFunc(c.readIdleTimeout, cancel)
	timer.Stop()
	return Object{
		Body: &body{rc: resp.Body, timer: timer, idle: c.readIdleTimeout, cancel: cancel},
		Size: resp.ContentLength,
	}, nil
}

// do sends one signed request and returns the response when its status is 2xx.
// The span is named after the operation and carries no URL: the path is the
// object key. It ends when the response headers arrive.
func (c *Client) do(ctx context.Context, op, method, key string, data []byte, contentType string) (_ *http.Response, err error) {
	if err := checkKey(c.prefix + key); err != nil || key == "" {
		return nil, fmt.Errorf("bucket %s: invalid object key", op)
	}
	attrs := []attribute.KeyValue{
		semconv.HTTPRequestMethodKey.String(method),
		semconv.ServerAddress(c.base.Hostname()),
	}
	if p, perr := strconv.Atoi(c.base.Port()); perr == nil {
		attrs = append(attrs, semconv.ServerPort(p))
	}
	ctx, span := platform.StartSpan(ctx, "bucket."+op, attrs...)
	defer func() {
		if err != nil && !errors.Is(err, ErrNotFound) {
			platform.RecordError(span, err)
		}
		span.End()
	}()

	u := c.base
	u.Path += c.prefix + key
	var reqBody io.Reader
	if data != nil {
		reqBody = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reqBody)
	if err != nil {
		return nil, fmt.Errorf("bucket %s: %w: cannot build request", op, ErrUnavailable)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c.signer.sign(req, hashHex(data), c.now())

	resp, err := c.http.Do(req)
	if err != nil {
		// A *url.Error repeats the URL, and so the object key.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("bucket %s: %w: %w", op, ErrUnavailable, err)
	}
	span.SetAttributes(semconv.HTTPResponseStatusCode(resp.StatusCode))
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer drain(resp.Body)
	code := errorCode(resp.Body)
	if resp.StatusCode == http.StatusNotFound && code == "NoSuchKey" {
		return nil, fmt.Errorf("bucket %s: %w", op, ErrNotFound)
	}
	span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
	if code != "" {
		code = " (" + code + ")"
	}
	return nil, fmt.Errorf("bucket %s: %w: status %d%s", op, ErrUnavailable, resp.StatusCode, code)
}

var codePattern = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// errorCode reads the S3 error code. Only the code is kept: a service's error
// message may repeat the access key ID or the signed request.
func errorCode(r io.Reader) string {
	var e struct {
		Code string `xml:"Code"`
	}
	if xml.NewDecoder(io.LimitReader(r, maxErrorBody)).Decode(&e) != nil || !codePattern.MatchString(e.Code) {
		return ""
	}
	return e.Code
}

// checkKey rejects keys a server or proxy might rewrite as a different path.
func checkKey(key string) error {
	if strings.HasPrefix(key, "/") {
		return errors.New("leading slash")
	}
	for seg := range strings.SplitSeq(key, "/") {
		if seg == "." || seg == ".." {
			return errors.New("dot segment")
		}
	}
	return nil
}

func drain(rc io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, maxErrorBody))
	_ = rc.Close()
}

// body is an object's content with a limit on each wait for data.
type body struct {
	rc     io.ReadCloser
	timer  *time.Timer
	idle   time.Duration
	cancel context.CancelFunc
}

func (b *body) Read(p []byte) (int, error) {
	b.timer.Reset(b.idle)
	n, err := b.rc.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF { //nolint:errorlint // io.Reader returns EOF unwrapped
		err = fmt.Errorf("bucket get: %w: %w", ErrUnavailable, err)
	}
	return n, err
}

func (b *body) Close() error {
	b.timer.Stop()
	err := b.rc.Close()
	b.cancel()
	return err
}
