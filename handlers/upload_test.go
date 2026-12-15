package handlers

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// slowReader hands out its data a chunk at a time with a pause before each,
// like a browser uploading over a slow link.
type slowReader struct {
	r     io.Reader
	chunk int
	pause time.Duration
}

func (s *slowReader) Read(p []byte) (int, error) {
	time.Sleep(s.pause)
	if len(p) > s.chunk {
		p = p[:s.chunk]
	}
	return s.r.Read(p)
}

// uploadForm builds the multipart body the admin page's upload form sends.
func uploadForm(t *testing.T, filename string) (body []byte, contentType string) {
	t.Helper()
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 40, 30))); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("csrf_token", "test-token")
	fw, err := mw.CreateFormFile("image", filename)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(img.Bytes())
	mw.Close()
	return buf.Bytes(), mw.FormDataContentType()
}

// An upload that outlasts the server's read and write timeouts must still be
// read in full and answered: the server's limits suit page requests, not a
// photo arriving over a slow connection.
func TestUploadOutlastsServerTimeouts(t *testing.T) {
	withCSRFToken(t)
	t.Chdir(t.TempDir())
	if err := os.Mkdir("images", 0o755); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(HandleAdminUpload))
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	body, contentType := uploadForm(t, "slow.png")
	// Ten chunks 50 ms apart: about 500 ms, well past both timeouts.
	slow := &slowReader{r: bytes.NewReader(body), chunk: len(body)/10 + 1, pause: 50 * time.Millisecond}
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/admin/upload", slow)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", contentType)

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(got), "alert-success") {
		t.Fatalf("status %d, body %q; want the success banner", resp.StatusCode, got)
	}
	for _, name := range []string{"slow.png", "slow_thumb.jpg"} {
		if _, err := os.Stat(filepath.Join("images", name)); err != nil {
			t.Errorf("%s not saved: %v", name, err)
		}
	}
}

// A file over the cap is refused as too large, not misreported as a bad
// form or a missing CSRF token.
func TestUploadRefusesOversizedFile(t *testing.T) {
	withCSRFToken(t)
	t.Chdir(t.TempDir())

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("csrf_token", "test-token")
	fw, _ := mw.CreateFormFile("image", "huge.png")
	fw.Write(make([]byte, maxUploadSize+1))
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/admin/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	HandleAdminUpload(rec, req)

	if body := rec.Body.String(); !strings.Contains(body, "File too large") {
		t.Fatalf("status %d, body %q; want the too-large banner", rec.Code, body)
	}
}

// postUpload sends the admin upload form through the handler, with extra
// fields added.
func postUpload(t *testing.T, filename string, w, h int, extra map[string]string) string {
	t.Helper()
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("csrf_token", "test-token")
	for k, v := range extra {
		mw.WriteField(k, v)
	}
	fw, err := mw.CreateFormFile("image", filename)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(img.Bytes())
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/admin/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	HandleAdminUpload(rec, req)
	return rec.Body.String()
}

func imageWidth(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width
}

// A name that is taken is not overwritten by a plain upload: the admin is
// offered a button that resends the form with replace=1, and only that
// replaces the photograph and its thumbnail.
func TestUploadReplacesOnlyWhenAsked(t *testing.T) {
	withCSRFToken(t)
	t.Chdir(t.TempDir())
	if err := os.Mkdir("images", 0o755); err != nil {
		t.Fatal(err)
	}

	if body := postUpload(t, "m42.jpg", 40, 30, nil); !strings.Contains(body, "alert-success") {
		t.Fatalf("first upload: %q", body)
	}

	body := postUpload(t, "m42.jpg", 80, 60, nil)
	if !strings.Contains(body, "already exists") || !strings.Contains(body, `hx-include="#upload-form"`) ||
		!strings.Contains(body, `"replace": "1"`) {
		t.Fatalf("second upload should offer a replace button, got %q", body)
	}
	if got := imageWidth(t, filepath.Join("images", "m42.jpg")); got != 40 {
		t.Fatalf("file overwritten without asking: width %d", got)
	}

	body = postUpload(t, "m42.jpg", 80, 60, map[string]string{"replace": "1"})
	if !strings.Contains(body, "alert-success") || !strings.Contains(body, "Replaced m42.jpg") {
		t.Fatalf("replace: %q", body)
	}
	if got := imageWidth(t, filepath.Join("images", "m42.jpg")); got != 80 {
		t.Errorf("replaced file has width %d, want 80", got)
	}
	if _, err := os.Stat(filepath.Join("images", "m42_thumb.jpg")); err != nil {
		t.Errorf("thumbnail missing after replace: %v", err)
	}

	// No temporary files left behind.
	entries, _ := os.ReadDir("images")
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

// The filename comes from the client, so it must not reach the page as markup.
func TestUploadEscapesFilename(t *testing.T) {
	withCSRFToken(t)
	t.Chdir(t.TempDir())
	if err := os.Mkdir("images", 0o755); err != nil {
		t.Fatal(err)
	}
	name := "<b>x.png"
	postUpload(t, name, 4, 3, nil)
	if body := postUpload(t, name, 4, 3, nil); strings.Contains(body, "<b>") {
		t.Errorf("filename not escaped: %q", body)
	}
}
