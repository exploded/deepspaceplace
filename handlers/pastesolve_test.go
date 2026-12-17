package handlers

import (
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"deepspaceplace/internal/database"
)

// pasteBlock is a crux-style solve of a w x h image at 1 arcsec/pixel, north
// up and east left, centred on the Horsehead.
func pasteBlock(w, h int) string {
	return fmt.Sprintf(`CRUX-SOLVE 1 / ic434.jpg
NAXIS1  = %d
NAXIS2  = %d
CTYPE1  = 'RA---TAN'
CTYPE2  = 'DEC--TAN'
CRVAL1  = 85.3
CRVAL2  = -2.217
CRPIX1  = %g
CRPIX2  = %g
CD1_1   = -2.7777777778E-04
CD1_2   = 0
CD2_1   = 0
CD2_2   = 2.7777777778E-04
`, w, h, float64(w)/2+0.5, float64(h)/2+0.5)
}

// withPasteFixture gives the test row a 3840x2560 file on disk.
func withPasteFixture(t *testing.T) string {
	t.Helper()
	id := withTestDB(t)
	withCSRFToken(t)
	dir := t.TempDir()
	writeFixtureImage(t, dir, "lovejoy1.jpg", 3840, 2560)
	old := ImagesDir
	ImagesDir = dir
	t.Cleanup(func() { ImagesDir = old })
	return id
}

func postPaste(t *testing.T, id, text string, token bool) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"id": {id}, "wcs": {text}}
	req := httptest.NewRequest(http.MethodPost, "/admin/pastesolve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token {
		req.Header.Set("X-CSRF-Token", "test-token")
	}
	rec := httptest.NewRecorder()
	HandleAdminPasteSolve(rec, req)
	return rec
}

// The usual case: crux solved the full-size render and the site holds a copy
// the resizer halved. The scale doubles; the sky does not move.
func TestPasteSolveOfDownscaledFile(t *testing.T) {
	id := withPasteFixture(t)

	rec := postPaste(t, id, pasteBlock(7680, 5120), true)
	if !strings.Contains(rec.Body.String(), "bg-success") {
		t.Fatalf("no success badge:\n%s", rec.Body)
	}

	img := readRow(t, id)
	if img.Solved != "y" {
		t.Fatalf("solved = %q", img.Solved)
	}
	near := func(what string, got sql.NullFloat64, want, tol float64) {
		t.Helper()
		if !got.Valid || math.Abs(got.Float64-want) > tol {
			t.Errorf("%s = %v, want %g", what, got, want)
		}
	}
	near("ra", img.Ra, 85.3, 1e-6)
	near("dec", img.Dec, -2.217, 1e-6)
	near("pixscale", img.Pixscale, 2.0, 1e-6)
	near("orientation", img.Orientation, 0, 1e-6)
	near("parity", img.Parity, 1, 0)
	near("width_arcsec", img.WidthArcsec, 7680, 1e-3)
	near("height_arcsec", img.HeightArcsec, 5120, 1e-3)
	near("fieldw", img.Fieldw, 128, 1e-4)

	// The whole point: the stored solve draws an overlay on the served file.
	if st := CheckOverlay(img); !st.OK {
		t.Errorf("overlay unavailable after paste: %+v", st)
	}
}

func TestPasteSolveRefusesADifferentCrop(t *testing.T) {
	id := withPasteFixture(t)

	rec := postPaste(t, id, pasteBlock(6000, 4000), true) // 3:2 vs the file's 3:2 -- fine
	if !strings.Contains(rec.Body.String(), "bg-success") {
		t.Fatalf("a uniform resize was refused:\n%s", rec.Body)
	}

	rec = postPaste(t, id, pasteBlock(6000, 3375), true) // 16:9
	body := rec.Body.String()
	if !strings.Contains(body, "different crop") || !strings.Contains(body, "<textarea") {
		t.Fatalf("crop mismatch not reported in the form:\n%s", body)
	}
	if got := readRow(t, id).Pixscale.Float64; math.Abs(got-6000.0/3840) > 1e-6 {
		t.Errorf("pixscale changed to %g by a refused paste", got)
	}
}

func TestPasteSolveRefusesWhileNovaIsSolving(t *testing.T) {
	id := withPasteFixture(t)
	if err := DB.MarkSolvePending(t.Context(), database.MarkSolvePendingParams{
		ID: id, SolveSubid: sql.NullInt64{Int64: 42, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}

	rec := postPaste(t, id, pasteBlock(3840, 2560), true)
	if !strings.Contains(rec.Body.String(), "still running") {
		t.Fatalf("pending row not refused:\n%s", rec.Body)
	}
	if img := readRow(t, id); img.Solved != "p" || img.Ra.Valid {
		t.Errorf("row changed: solved=%q ra=%v", img.Solved, img.Ra)
	}
}

func TestPasteSolveRejectsGarbageAndKeepsTheText(t *testing.T) {
	id := withPasteFixture(t)

	rec := postPaste(t, id, "RA 05h35m, I think", true)
	body := rec.Body.String()
	if !strings.Contains(body, "Not a usable plate solve") || !strings.Contains(body, "RA 05h35m, I think") {
		t.Fatalf("garbage not reported with the text kept:\n%s", body)
	}
	if readRow(t, id).Solved == "y" {
		t.Error("garbage recorded as a solve")
	}
}

func TestPasteSolveNeedsCSRF(t *testing.T) {
	id := withPasteFixture(t)
	if rec := postPaste(t, id, pasteBlock(3840, 2560), false); rec.Code != http.StatusForbidden {
		t.Fatalf("status %d without a token", rec.Code)
	}
	if readRow(t, id).Solved == "y" {
		t.Error("solve recorded without a token")
	}
}

func TestSettledCellOffersPaste(t *testing.T) {
	id := withPasteFixture(t)
	rec := postPaste(t, id, pasteBlock(3840, 2560), true)
	if !strings.Contains(rec.Body.String(), `hx-get="/admin/pastesolve?id=lovejoy1"`) {
		t.Errorf("settled cell has no Paste button:\n%s", rec.Body)
	}
}
