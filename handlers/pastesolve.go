package handlers

import (
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"

	"deepspaceplace/internal/wcs"
)

// The paste path is the backup for when nova.astrometry.net is down: crux (or
// any solver that writes a FITS WCS -- an ASTAP .wcs file, a PixInsight
// header) solves the image locally, and its WCS cards are pasted into the row's
// solve cell. The result is stored exactly as a nova solve would be, so the
// skymap, the show page and the annotation overlay cannot tell the difference.

// maxPasteBytes bounds the pasted text. A full FITS header is a few kilobytes;
// anything near this is not a header.
const maxPasteBytes = 64 << 10

// pasteAspectTolerance is how far apart the solved image's aspect ratio and
// the file's may be before the two are taken to be different crops. Resizing
// rounds each side to a whole pixel, which moves the ratio by well under 0.1%.
// It is tighter than the overlay's aspectTolerance because this is a check on
// fresh data, not a judgement on hand-typed legacy rows.
const pasteAspectTolerance = 0.01

var pasteFormTmpl = template.Must(template.New("pasteform").Parse(
	`<form hx-post="/admin/pastesolve" hx-target="#solve-{{.ID}}" hx-swap="innerHTML" style="min-width:22rem">` +
		`<input type="hidden" name="id" value="{{.ID}}">` +
		`<textarea name="wcs" rows="6" class="form-control form-control-sm font-monospace mb-1"` +
		` placeholder="Paste the plate solve copied from crux (or a .wcs file's text)" required autofocus>{{.Text}}</textarea>` +
		`{{if .Err}}<div class="text-danger small mb-1">{{.Err}}</div>{{end}}` +
		`<button type="submit" class="btn btn-sm btn-primary" hx-disabled-elt="this">Apply</button> ` +
		`<button type="button" class="btn btn-sm btn-link" hx-get="/admin/solvestatus?id={{.ID}}"` +
		` hx-target="#solve-{{.ID}}" hx-swap="innerHTML">Cancel</button>` +
		`</form>`))

type pasteForm struct {
	ID, Text, Err string
}

func writePasteForm(w http.ResponseWriter, f pasteForm) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pasteFormTmpl.Execute(w, f); err != nil {
		slog.Error("Failed to render paste form", "id", f.ID, "error", err)
	}
}

// HandleAdminPasteSolve serves the paste form into a row's solve cell (GET) and
// records a pasted solve (POST).
func HandleAdminPasteSolve(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "No image ID", http.StatusBadRequest)
			return
		}
		writePasteForm(w, pasteForm{ID: id})
		return
	case http.MethodPost:
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxPasteBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !validateCSRF(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	id := r.FormValue("id")
	text := r.FormValue("wcs")
	fail := func(msg string) { writePasteForm(w, pasteForm{ID: id, Text: text, Err: msg}) }

	img, err := DB.GetImage(r.Context(), id)
	if err != nil {
		writesolveResult(w, id, "danger", "Image not found", nil)
		return
	}
	if img.Solved == "p" && img.SolveSubid.Valid {
		// The watcher would overwrite this the moment nova answers.
		fail("A nova solve is still running for this image. Wait for it to finish, then paste.")
		return
	}

	tan, err := wcs.TANFromHeader(wcs.ParseHeader(text))
	if err != nil {
		fail("Not a usable plate solve: " + err.Error() + ".")
		return
	}
	fileW, fileH, ok := imageDims(img.Filename)
	if !ok {
		fail(fmt.Sprintf("Could not read the size of %s, so the solve cannot be checked against it.", img.Filename))
		return
	}
	cal, err := calibrationForFile(tan, fileW, fileH)
	if err != nil {
		fail(err.Error())
		return
	}

	if err := recordSolve(id, cal); err != nil {
		slog.Error("DB update failed for pasted solve", "id", id, "error", err)
		writeSolveCell(w, solveCellFor(id, solveOutcome{Status: solveError}))
		return
	}
	slog.Info("Plate solve pasted", "id", id, "ra", cal.RA, "dec", cal.DEC,
		"pixscale", cal.PixScale, "orientation", cal.Orientation, "parity", cal.Parity,
		"solved_size", fmt.Sprintf("%dx%d", tan.W, tan.H), "file_size", fmt.Sprintf("%dx%d", fileW, fileH))
	writeSolveCell(w, solveCellFor(id, solveOutcome{Status: solveSuccess, Cal: cal}))
}

// calibrationForFile turns a WCS into the calibration of the file the site
// actually serves.
//
// The solve is usually of a larger file than the one on the site: crux solves
// its full-resolution render, and the admin resizer downsizes uploads to at
// most 3840 pixels. A uniform resize changes only the pixel scale -- the centre,
// rotation, parity and angular size all stay put -- so it is allowed and scaled
// for. A different aspect ratio means a different crop, whose centre and size
// the solve knows nothing about, so that is refused.
func calibrationForFile(tan wcs.TAN, fileW, fileH int) (*calibration, error) {
	solvedAspect := float64(tan.W) / float64(tan.H)
	fileAspect := float64(fileW) / float64(fileH)
	if math.Abs(solvedAspect/fileAspect-1) > pasteAspectTolerance {
		return nil, fmt.Errorf("the solve is of a %dx%d image, but this file is %dx%d: a different crop. Solve the file that was uploaded",
			tan.W, tan.H, fileW, fileH)
	}

	s := tan.Summary()
	scale := s.PixScale * float64(tan.W) / float64(fileW)
	cal := &calibration{
		RA:          s.RA,
		DEC:         s.Dec,
		PixScale:    scale,
		Orientation: s.Orientation,
		Parity:      s.Parity,
		// From the file's own size, so the stored field matches it exactly
		// and the overlay check finds no geometry mismatch.
		WidthAS:  float64(fileW) * scale,
		HeightAS: float64(fileH) * scale,
	}
	cal.derive()
	return cal, nil
}
