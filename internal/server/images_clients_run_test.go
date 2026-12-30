// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/chan-labs/quizzotic/internal/cli"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

// pngWithText returns file with a tEXt chunk, metadata the upload strips,
// inserted after the header chunk.
func pngWithText(file []byte, text string) []byte {
	const headerEnd = 8 + 25 // signature, IHDR
	data := append([]byte("tEXtComment\x00"), text...)
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(data)-4))
	chunk = append(chunk, data...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(data))
	return append(append(append([]byte(nil), file[:headerEnd]...), chunk...), file[headerEnd:]...)
}

func (e *imgEnv) cli(t *testing.T, token string, stdin io.Reader, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Run(t.Context(), append(args, "--server", e.srv.URL), cli.Env{
		Stdin: stdin, Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string {
			if k == "QUIZZOTIC_TOKEN" {
				return token
			}
			return ""
		},
	})
	return code, out.String(), errOut.String()
}

func cliImage(t *testing.T, code int, out, errOut string) imageBody {
	t.Helper()
	var img imageBody
	if err := json.Unmarshal([]byte(out), &img); code != 0 || err != nil || img.ID == "" {
		t.Fatalf("images create: exit %d, %s %s (%v)", code, out, errOut, err)
	}
	return img
}

// The CLI uploads a file and downloads it unchanged apart from the stripped
// metadata, from a path or stdin, to a path or stdout.
func TestRunImagesCLIRoundTrip(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	clean := testimage.PNG(1100, 1100, 7) // over the 1 MiB JSON body limit
	file := pngWithText(clean, "taken at home")
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "curve.png"), filepath.Join(dir, "back.png")
	if err := os.WriteFile(src, file, 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := e.cli(t, e.human, nil, "images", "create", "--file", src)
	img := cliImage(t, code, out, errOut)
	if img.MediaType != "image/png" || img.Bytes != int64(len(clean)) {
		t.Fatalf("image = %+v, want %d bytes", img, len(clean))
	}
	code, out, errOut = e.cli(t, e.human, nil, "images", "content", img.ID, "--out", dst)
	if code != 0 || out != "" {
		t.Fatalf("content --out: exit %d, %d bytes on stdout, %s", code, len(out), errOut)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, clean) {
		t.Fatalf("downloaded %d bytes (%v), want the %d without metadata", len(got), err, len(clean))
	}
	// Not a terminal: stdout takes the file, with or without --out -.
	for _, extra := range [][]string{nil, {"--out", "-"}} {
		code, out, errOut = e.cli(t, e.human, nil, append([]string{"images", "content", img.ID}, extra...)...)
		if code != 0 || out != string(clean) {
			t.Errorf("content to stdout %v: exit %d, %d bytes, %s", extra, code, len(out), errOut)
		}
	}
	// stdin, and the agent's token: the same owner and file, so the same image.
	code, out, errOut = e.cli(t, e.agent, bytes.NewReader(file), "images", "create", "--file", "-")
	if again := cliImage(t, code, out, errOut); again.ID != img.ID {
		t.Errorf("upload from stdin = %s, want %s", again.ID, img.ID)
	}

	// A failed download leaves an existing file alone and nothing beside it.
	code, _, errOut = e.cli(t, e.idp.access("quizzotic-cli", "other-sub"), nil, "images", "content", img.ID, "--out", dst)
	if code != 1 || !strings.Contains(errOut, "404") {
		t.Errorf("another user's image: exit %d, %s", code, errOut)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, clean) {
		t.Errorf("a failed download changed the file (%d bytes)", len(got))
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("files left behind: %v", entries)
	}
}

func TestRunImagesCLIRefusals(t *testing.T) {
	e := newImgEnv(t, imgSetup{tweak: func(c *config.Images) { c.MaxBytes = 1000 }})
	big := testimage.PNG(600, 600, 3) // over the limit and the socket buffers
	path := filepath.Join(t.TempDir(), "big.png")
	if err := os.WriteFile(path, big, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{"file": {"--file", path}, "stdin": {"--file", "-"}} {
		code, _, errOut := e.cli(t, e.human, bytes.NewReader(big), append([]string{"images", "create"}, args...)...)
		if code != 1 || !strings.Contains(errOut, "413") || !strings.Contains(errOut, "1000 bytes") {
			t.Errorf("%s over the limit: exit %d, %q", name, code, errOut)
		}
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no body":      {nil, "--file, --data or --set"},
		"two bodies":   {[]string{"--file", path, "--set", "data=AA=="}, "cannot be combined"},
		"missing file": {[]string{"--file", path + ".none"}, "no such file"},
		"directory":    {[]string{"--file", t.TempDir()}, "is a directory"},
	} {
		code, _, errOut := e.cli(t, e.human, nil, append([]string{"images", "create"}, c.args...)...)
		if code != 2 || !strings.Contains(errOut, c.want) {
			t.Errorf("%s: exit %d, %q, want %q", name, code, errOut, c.want)
		}
	}
	if n := e.stored(t); n != 0 {
		t.Errorf("stored %d images", n)
	}
}

// An agent uploads a small PNG over stdio and over the server's /mcp.
func TestRunImagesMCP(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	for name, cs := range map[string]*sdk.ClientSession{
		"stdio": mcpSession(t, e.probEnv, e.agent),
		"http":  mcpHTTPSession(t, e.probEnv, e.agent),
	} {
		file := testimage.PNG(16, 16, uint64(len(name)))
		res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{
			Name:      "images_create",
			Arguments: map[string]any{"data": base64.StdEncoding.EncodeToString(file)},
		})
		if err != nil || res.IsError {
			t.Fatalf("%s: images_create: %v %s", name, err, resultText(t, res))
		}
		var img imageBody
		if err := json.Unmarshal([]byte(resultText(t, res)), &img); err != nil || img.MediaType != "image/png" || img.Width != 16 {
			t.Fatalf("%s: result = %s (%v)", name, resultText(t, res), err)
		}
		got := e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil)
		if got.code != http.StatusOK || !bytes.Equal(got.body, file) {
			t.Errorf("%s: the owner reads %d, %d bytes", name, got.code, len(got.body))
		}
		// Image content is not a tool.
		for _, tool := range toolNames(t, cs) {
			if tool == "images_content" {
				t.Errorf("%s exposes %s", name, tool)
			}
		}
		res, err = cs.CallTool(t.Context(), &sdk.CallToolParams{
			Name: "images_create", Arguments: map[string]any{"data": "not base64"}})
		if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "422") {
			t.Errorf("%s: bad data: %v %s", name, err, resultText(t, res))
		}
	}
}

// quizzotic review shows an uploaded image as its alt text and a URL that
// serves the file.
func TestRunImagesReviewShowsAltAndURL(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	file := testimage.PNG(8, 8, 11)
	img := e.upload(t, e.human, file, http.StatusCreated)
	ref := "![A falling\x1b\x07 curve](image:" + img.ID + ")"
	r := e.req(t, "POST", "/problems", e.human, map[string]any{
		"type": "open", "status": "live", "prompt": "What is drawn? " + ref,
		"explanation": "Again: " + ref, "payload": map[string]any{"reference_answer": "See " + ref},
	}, nil)
	if r.code != http.StatusCreated {
		t.Fatalf("create problem = %d %s", r.code, r.body)
	}
	var out bytes.Buffer
	code, errOut := runReview(t, e.probEnv, e.human, strings.NewReader("a curve\n3\n"), &out)
	if code != 0 {
		t.Fatalf("review: exit %d, %s\n%s", code, errOut, out.String())
	}
	url := e.srv.URL + "/api/v1/images/" + img.ID + "/content"
	want := "[image: A falling\ufffd\ufffd curve] " + url
	for _, line := range []string{"What is drawn? " + want, "Reference: See " + want, "Explanation: Again: " + want} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("output lacks %q:\n%q", line, out.String())
		}
	}
	got := e.send(t, "GET", strings.TrimPrefix(url, e.srv.URL+"/api/v1"), e.human, nil, nil)
	if got.code != http.StatusOK || !bytes.Equal(got.body, file) {
		t.Errorf("the shown URL answers %d, %d bytes", got.code, len(got.body))
	}
}
