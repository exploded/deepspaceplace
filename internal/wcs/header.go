package wcs

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Header is a parsed set of FITS header cards, keyed by upper-case keyword.
type Header map[string]string

// ParseHeader reads FITS header cards from pasted text.
//
// It is deliberately forgiving about layout, because the text arrives through a
// clipboard: one "KEY = value / comment" card per line, as crux prints them, or
// the unbroken run of 80-character cards that a .wcs file (ASTAP,
// astrometry.net) holds, or a mixture. Lines that are not "KEY = value" cards --
// a title line, COMMENT, HISTORY, END -- are skipped.
func ParseHeader(text string) Header {
	h := Header{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		// A .wcs file has no newlines at all: it is one long line of cards.
		for len(line) > 80 && strings.Contains(line[80:], "=") {
			h.addCard(line[:80])
			line = line[80:]
		}
		h.addCard(line)
	}
	return h
}

func (h Header) addCard(card string) {
	key, rest, ok := strings.Cut(card, "=")
	if !ok {
		return
	}
	key = strings.ToUpper(strings.TrimSpace(key))
	if key == "" || strings.ContainsAny(key, " \t'") {
		return
	}
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "'") {
		// A quoted string; '' inside is an escaped quote, and a slash inside
		// the quotes is part of the value, not a comment.
		end := 1
		for end < len(rest) {
			if rest[end] == '\'' {
				if end+1 < len(rest) && rest[end+1] == '\'' {
					end += 2
					continue
				}
				break
			}
			end++
		}
		h[key] = strings.TrimSpace(strings.ReplaceAll(rest[1:min(end, len(rest))], "''", "'"))
		return
	}
	if v, _, found := strings.Cut(rest, "/"); found {
		rest = v
	}
	h[key] = strings.TrimSpace(rest)
}

func (h Header) float(keys ...string) (float64, bool) {
	for _, k := range keys {
		if s, ok := h[k]; ok {
			// FITS allows a D exponent (1.0D-03).
			v, err := strconv.ParseFloat(strings.NewReplacer("D", "E", "d", "e").Replace(s), 64)
			if err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
				return v, true
			}
		}
	}
	return 0, false
}

// TAN is a gnomonic FITS world coordinate system: CD maps pixel offsets from
// CRPix to intermediate world coordinates in degrees, axis 1 east, axis 2
// north. Pixels follow the FITS convention: 1-based, pixel (1,1) is the
// bottom-left one, and y increases upward.
type TAN struct {
	CRVal [2]float64 // RA, Dec at the reference pixel, degrees
	CRPix [2]float64
	CD    [2][2]float64
	W, H  int // NAXIS1, NAXIS2
}

// TANFromHeader extracts a TAN WCS from header cards. It takes the CD matrix,
// or failing that the older CDELT/CROTA2 form, and the image size from NAXISn
// or astrometry.net's IMAGEW/IMAGEH. SIP distortion terms, where present, are
// ignored: the summary this feeds has no room for them, and they are well under
// a pixel across a normal amateur field.
func TANFromHeader(h Header) (TAN, error) {
	var t TAN
	for _, k := range []string{"CTYPE1", "CTYPE2"} {
		if v, ok := h[k]; ok && !strings.Contains(strings.ToUpper(v), "TAN") {
			return t, fmt.Errorf("%s is %q: only a TAN (gnomonic) projection is supported", k, v)
		}
	}

	var missing []string
	need := func(dst *float64, keys ...string) {
		if v, ok := h.float(keys...); ok {
			*dst = v
		} else {
			missing = append(missing, keys[0])
		}
	}
	var w, hgt float64
	need(&w, "NAXIS1", "IMAGEW")
	need(&hgt, "NAXIS2", "IMAGEH")
	need(&t.CRVal[0], "CRVAL1")
	need(&t.CRVal[1], "CRVAL2")
	need(&t.CRPix[0], "CRPIX1")
	need(&t.CRPix[1], "CRPIX2")

	cd11, ok11 := h.float("CD1_1")
	cd12, _ := h.float("CD1_2") // an absent off-diagonal term is zero, per the FITS standard
	cd21, _ := h.float("CD2_1")
	cd22, ok22 := h.float("CD2_2")
	switch {
	case ok11 && ok22:
		t.CD = [2][2]float64{{cd11, cd12}, {cd21, cd22}}
	default:
		d1, ok1 := h.float("CDELT1")
		d2, ok2 := h.float("CDELT2")
		if !ok1 || !ok2 {
			missing = append(missing, "CD1_1..CD2_2 (or CDELT1/CDELT2)")
			break
		}
		rot, _ := h.float("CROTA2")
		s, c := math.Sincos(rot * math.Pi / 180)
		t.CD = [2][2]float64{{d1 * c, -d2 * s}, {d1 * s, d2 * c}}
	}
	if len(missing) > 0 {
		return t, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}

	if w < 16 || hgt < 16 || w > 100000 || hgt > 100000 || w != math.Trunc(w) || hgt != math.Trunc(hgt) {
		return t, fmt.Errorf("image size %gx%g is not plausible", w, hgt)
	}
	t.W, t.H = int(w), int(hgt)
	if t.CRVal[1] < -90 || t.CRVal[1] > 90 {
		return t, fmt.Errorf("CRVAL2 %g is not a declination", t.CRVal[1])
	}
	t.CRVal[0] = normalizeRA(t.CRVal[0])
	det := t.CD[0][0]*t.CD[1][1] - t.CD[0][1]*t.CD[1][0]
	if scale := math.Sqrt(math.Abs(det)) * 3600; !(scale > 0.01 && scale < 3600) {
		return t, errors.New("the CD matrix does not describe a plausible pixel scale")
	}
	return t, nil
}

// Summary is a solve in the terms Astrometry.net's calibration endpoint
// reports it, which is what the images table stores and FromAstrometry reads.
type Summary struct {
	RA, Dec      float64 // field centre, degrees
	PixScale     float64 // arcsec per pixel
	Orientation  float64 // Astrometry.net convention; see FromAstrometry
	Parity       float64 // Astrometry.net convention: +1 unmirrored, -1 mirrored
	WidthArcsec  float64
	HeightArcsec float64
}

// Summary converts the WCS to Astrometry.net's summary values.
//
// It is written as the exact inverse of FromAstrometry and Project, not from
// Astrometry.net's own formulae: Project is what the overlay actually draws
// with, and TestAgainstSolvedImages pins it to real nova solves, so inverting
// it is what guarantees a pasted solve and a nova solve of the same file
// produce the same overlay.
//
// In image terms, FITS y runs up, so the CD matrix's second column is the sky
// direction of the image's "up" and its first column that of "right". Project
// puts "up" at position angle θ east of north -- (sin θ, cos θ) in (east,
// north) -- and "right" at parity·(cos θ, −sin θ). FromAstrometry stores θ as
// −orientation and parity with its sign reversed.
func (t TAN) Summary() Summary {
	upE, upN := t.CD[0][1], t.CD[1][1]
	rightE, rightN := t.CD[0][0], t.CD[1][0]

	theta := math.Atan2(upE, upN)
	sinT, cosT := math.Sincos(theta)
	parity := float64(Normal)
	if rightE*cosT-rightN*sinT > 0 {
		parity = float64(Mirrored)
	}

	det := t.CD[0][0]*t.CD[1][1] - t.CD[0][1]*t.CD[1][0]
	scale := math.Sqrt(math.Abs(det)) * 3600

	// The centre of the frame, in FITS pixel coordinates: pixel i spans
	// i-0.5..i+0.5, so the frame spans 0.5..N+0.5.
	ra, dec := t.PixelToSky(float64(t.W)/2+0.5, float64(t.H)/2+0.5)

	orient := -theta * 180 / math.Pi
	if orient <= -180 {
		orient += 360
	} else if orient > 180 {
		orient -= 360
	}
	return Summary{
		RA:           ra,
		Dec:          dec,
		PixScale:     scale,
		Orientation:  orient,
		Parity:       -parity,
		WidthArcsec:  float64(t.W) * scale,
		HeightArcsec: float64(t.H) * scale,
	}
}

// PixelToSky maps FITS pixel coordinates to RA and Dec in degrees.
func (t TAN) PixelToSky(x, y float64) (ra, dec float64) {
	dx, dy := x-t.CRPix[0], y-t.CRPix[1]
	xi := (t.CD[0][0]*dx + t.CD[0][1]*dy) * math.Pi / 180
	eta := (t.CD[1][0]*dx + t.CD[1][1]*dy) * math.Pi / 180
	return deprojectTAN(t.CRVal[0], t.CRVal[1], xi, eta)
}

// deprojectTAN inverts the gnomonic projection about (ra0, dec0) for standard
// coordinates xi (east) and eta (north) in radians.
func deprojectTAN(ra0, dec0, xi, eta float64) (ra, dec float64) {
	rho := math.Hypot(xi, eta)
	if rho < 1e-15 {
		return normalizeRA(ra0), dec0
	}
	sinD0, cosD0 := math.Sincos(dec0 * math.Pi / 180)
	c := math.Atan(rho)
	sinC, cosC := math.Sincos(c)

	dec = math.Asin(cosC*sinD0 + eta*sinC*cosD0/rho)
	ra = ra0*math.Pi/180 + math.Atan2(xi*sinC, rho*cosD0*cosC-eta*sinD0*sinC)
	return normalizeRA(ra * 180 / math.Pi), dec * 180 / math.Pi
}
