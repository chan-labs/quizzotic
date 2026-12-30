// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/server"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

// stalled asks for path, reads only the response headers and then nothing
// more, over a connection with a small receive buffer.
func (e *imgEnv) stalled(t *testing.T, path string) (*http.Response, net.Conn) {
	t.Helper()
	addr := strings.TrimPrefix(e.srv.URL, "http://")
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Error(err)
		return nil, nil
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.(*net.TCPConn).SetReadBuffer(4 << 10)
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	fmt.Fprintf(conn, "GET /api/v1%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", path, addr, e.human)
	resp, err := http.ReadResponse(bufio.NewReaderSize(conn, 16), nil)
	if err != nil {
		t.Error(err)
		return nil, nil
	}
	return resp, conn
}

func heapAlloc() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// largeStill uploads an animated GIF whose still is too big for the socket
// buffers, and returns the still's path.
func (e *imgEnv) largeStill(t *testing.T) string {
	t.Helper()
	file := testimage.LargeFrameGIF(1900)
	if n := len(file); n < 4_500_000 || n > 5<<20 {
		t.Fatalf("test file is %d bytes", n)
	}
	img := e.upload(t, e.human, file, http.StatusCreated, "Content-Type", "image/gif")
	return "/images/" + img.ID + "/content?still=true"
}

// Stills are held in memory until written, so clients that do not read them
// get a bounded number of them; the rest are told to come back.
func TestRunImagesStalledStillsAreBounded(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	path := e.largeStill(t)
	before := heapAlloc()

	const readers = 40
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		codes = map[int]int{}
	)
	for range readers {
		wg.Go(func() {
			resp, _ := e.stalled(t, path)
			if resp == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			codes[resp.StatusCode]++
			if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") == "" {
				t.Error("503 without Retry-After")
			}
		})
	}
	wg.Wait()
	grew := heapAlloc() - before
	t.Logf("%d stalled readers: statuses %v, heap grew by %d MiB", readers, codes, grew>>20)
	if codes[http.StatusOK] > 2 || codes[http.StatusOK]+codes[http.StatusServiceUnavailable] != readers {
		t.Errorf("statuses = %v; want at most 2 stills for one user and 503 for the rest", codes)
	}
	if grew > 40<<20 {
		t.Errorf("heap grew by %d MiB with stalled readers", grew>>20)
	}
}

// A stalled reader keeps its slot only until the write deadline, or until it
// goes away; no other way of ending a request keeps one at all.
func TestRunImagesStillsRecover(t *testing.T) {
	const writeTimeout = 8 * time.Second // longer than the wait for a slot
	e := newImgEnv(t, imgSetup{opts: server.Options{StillWriteTimeout: writeTimeout}})
	path := e.largeStill(t)
	get := func(want int) reply {
		t.Helper()
		r := e.send(t, "GET", path, e.human, nil, nil)
		if r.code != want {
			t.Fatalf("still = %d, want %d (%.200s)", r.code, want, r.body)
		}
		return r
	}
	stall := func() (conns []net.Conn) {
		t.Helper()
		for range images.StillSlotsPerUser {
			resp, conn := e.stalled(t, path)
			if resp == nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("stalled reader: %v", resp)
			}
			conns = append(conns, conn)
		}
		return conns
	}

	// Readers that go away give their slots back at once.
	for _, c := range stall() {
		_ = c.Close()
	}
	start := time.Now()
	get(http.StatusOK)
	if took := time.Since(start); took >= writeTimeout/2 {
		t.Errorf("still after disconnects took %v", took)
	}

	// Readers that stay and do not read are cut off: their connections stay
	// open here, and the slots come back at the write deadline.
	stalledAt := time.Now()
	stall()
	busy := get(http.StatusServiceUnavailable)
	if busy.header.Get("Retry-After") == "" {
		t.Error("503 without Retry-After")
	}
	other := e.idp.access("quizzotic-cli", "other-sub", with("name", "Other"), with("email", "other@example.com"))
	theirs := e.upload(t, other, testimage.GIF(3), http.StatusCreated, "Content-Type", "image/gif")
	if r := e.send(t, "GET", "/images/"+theirs.ID+"/content?still=true", other, nil, nil); r.code != http.StatusOK {
		t.Errorf("another user's still while one user's slots are taken = %d", r.code)
	}
	time.Sleep(time.Until(stalledAt.Add(writeTimeout + time.Second)))
	full := get(http.StatusOK)

	// HEAD, revalidation and failures hold nothing.
	etag := full.header.Get("ETag")
	id := strings.Split(path, "/")[2]
	for range 2 * images.StillSlotsPerUser {
		if r := e.send(t, "HEAD", path, e.human, nil, nil); r.code != http.StatusOK {
			t.Fatalf("HEAD = %d", r.code)
		}
		if r := e.send(t, "GET", path, e.human, nil, map[string]string{"If-None-Match": etag}); r.code != http.StatusNotModified {
			t.Fatalf("revalidation = %d", r.code)
		}
	}
	e.fake.SetTruncate(true)
	for range 2 * images.StillSlotsPerUser {
		get(http.StatusServiceUnavailable)
	}
	e.fake.SetTruncate(false)
	e.fake.SetDown(true)
	for range 2 * images.StillSlotsPerUser {
		get(http.StatusServiceUnavailable)
	}
	e.fake.SetDown(false)
	get(http.StatusOK)
	e.fake.Remove(e.key(t, id))
	for range 2 * images.StillSlotsPerUser {
		get(http.StatusNotFound)
	}
}

// The write deadline of a still does not outlive its response on a kept-alive
// connection.
func TestRunImagesStillDeadlineIsCleared(t *testing.T) {
	const writeTimeout = 500 * time.Millisecond
	e := newImgEnv(t, imgSetup{opts: server.Options{StillWriteTimeout: writeTimeout}})
	img := e.upload(t, e.human, testimage.GIF(3), http.StatusCreated, "Content-Type", "image/gif")
	var reused bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused },
	})
	client := &http.Client{Transport: &http.Transport{}}
	for i, path := range []string{"/images/" + img.ID + "/content?still=true", "/images/" + img.ID + "/content"} {
		if i > 0 {
			time.Sleep(2 * writeTimeout)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/api/v1"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+e.human)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d = %d, %v", i, resp.StatusCode, err)
		}
	}
	if !reused {
		t.Error("the second request used a new connection, so this checks nothing")
	}
}
