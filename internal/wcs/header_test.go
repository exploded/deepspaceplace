package wcs

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tanFromWCS builds the FITS TAN WCS that describes the same mapping as w,
// numerically, from Deproject and the gnomonic projection -- not from the
// algebra Summary inverts -- so the round trip below is a real check.
//
// FITS pixel (xf, yf) is image point (xf-0.5, H-yf+0.5): FITS counts from 1
// at pixel centres and runs y upward.
func tanFromWCS(w WCS) TAN {
	cx, cy := float64(w.W)/2, float64(w.H)/2
	std := func(x, y float64) (xi, eta float64) {
		ra, dec := w.Deproject(x, y)
		xi, eta, _ = w.standard(ra, dec)
		return xi / 3600, eta / 3600 // degrees
	}
	const d = 0.5
	xr, er := std(cx+d, cy)
	xl, el := std(cx-d, cy)
	xu, eu := std(cx, cy-d) // up in the image is FITS +y
	xd, ed := std(cx, cy+d)
	return TAN{
		CRVal: [2]float64{w.RA0, w.Dec0},
		CRPix: [2]float64{cx + 0.5, float64(w.H) - cy + 0.5},
		CD: [2][2]float64{
			{(xr - xl) / (2 * d), (xu - xd) / (2 * d)},
			{(er - el) / (2 * d), (eu - ed) / (2 * d)},
		},
		W: w.W, H: w.H,
	}
}

func angleDiff(a, b float64) float64 {
	d := math.Mod(a-b, 360)
	if d > 180 {
		d -= 360
	} else if d < -180 {
		d += 360
	}
	return d
}

// TestSummaryInvertsFromAstrometry is the guarantee the paste path rests on: a
// WCS from any solver, summarised, reads back through FromAstrometry as the
// same overlay. The three reference images are the ones TestAgainstSolvedImages
// pins to nova; the rest sweep orientation and both parities.
func TestSummaryInvertsFromAstrometry(t *testing.T) {
	type tc struct {
		ra, dec, scale, orient, parity float64
		w, h                           int
	}
	cases := []tc{
		{85.300, -2.217, 1.141, 89.588, 1, 4007, 2671},    // IC 434
		{79.941, -5.869, 0.671, 182.281, 1, 6205, 4126},   // LDN 1634
		{274.889, -13.821, 1.690, 124.682, 1, 3039, 2014}, // M16
	}
	for _, o := range []float64{-170, -90, -12.5, 0, 33, 90, 179} {
		for _, p := range []float64{1, -1} {
			cases = append(cases, tc{359.9, -62.3, 2.4, o, p, 3840, 2560})
		}
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("o=%g p=%g", c.orient, c.parity), func(t *testing.T) {
			w, ok := FromAstrometry(c.ra, c.dec, c.scale, c.orient, c.parity, c.w, c.h)
			if !ok {
				t.Fatal("FromAstrometry rejected the case")
			}
			s := tanFromWCS(w).Summary()

			if sep := Separation(s.RA, s.Dec, c.ra, c.dec) * 3600; sep > 0.01 {
				t.Errorf("centre off by %.3f arcsec", sep)
			}
			closeTo(t, s.PixScale, c.scale, 1e-6, "pixscale")
			if d := angleDiff(s.Orientation, c.orient); math.Abs(d) > 1e-4 {
				t.Errorf("orientation %.4f, want %.4f", s.Orientation, c.orient)
			}
			if s.Parity != c.parity {
				t.Errorf("parity %g, want %g", s.Parity, c.parity)
			}
			closeTo(t, s.WidthArcsec, float64(c.w)*c.scale, 1e-3, "width")
			closeTo(t, s.HeightArcsec, float64(c.h)*c.scale, 1e-3, "height")
		})
	}
}

// A normal astronomical image, north up and east left, in plain FITS terms:
// RA decreases with x (CD1_1 < 0) and Dec increases with y (CD2_2 > 0).
func TestSummaryNorthUpEastLeft(t *testing.T) {
	s := TAN{
		CRVal: [2]float64{10, 20}, CRPix: [2]float64{500.5, 400.5},
		CD: [2][2]float64{{-1.0 / 3600, 0}, {0, 1.0 / 3600}}, W: 1000, H: 800,
	}.Summary()
	closeTo(t, s.Orientation, 0, 1e-9, "orientation")
	if s.Parity != 1 {
		t.Errorf("parity %g, want +1 (unmirrored)", s.Parity)
	}
	closeTo(t, s.RA, 10, 1e-9, "ra")
	closeTo(t, s.Dec, 20, 1e-9, "dec")
	closeTo(t, s.PixScale, 1, 1e-9, "pixscale")
}

const cruxBlock = `CRUX-SOLVE 1 / M42 SHO.jpg
NAXIS1  =                 6248 / image width, pixels
NAXIS2  =                 4176
CTYPE1  = 'RA---TAN'
CTYPE2  = 'DEC--TAN'
CRVAL1  =         83.822083333 / RA at CRPIX, deg
CRVAL2  =         -5.391111111
CRPIX1  =               3124.5
CRPIX2  =               2088.5
CD1_1   =   -4.44444444444E-04
CD1_2   =                  0.0
CD2_1   =                  0.0
CD2_2   =    4.44444444444E-04
STARS   =                  412 / matched
`

func TestParseHeaderLines(t *testing.T) {
	tan, err := TANFromHeader(ParseHeader(cruxBlock))
	if err != nil {
		t.Fatal(err)
	}
	if tan.W != 6248 || tan.H != 4176 {
		t.Errorf("size %dx%d", tan.W, tan.H)
	}
	closeTo(t, tan.CRVal[0], 83.822083333, 1e-9, "CRVAL1")
	closeTo(t, tan.CD[1][1], 4.44444444444e-4, 1e-15, "CD2_2")
	closeTo(t, tan.Summary().PixScale, 1.6, 1e-6, "pixscale")
}

// A .wcs file is a run of 80-character cards with no line breaks at all.
func TestParseHeaderCards(t *testing.T) {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimSpace(cruxBlock), "\n")[1:] {
		fmt.Fprintf(&b, "%-80s", l)
	}
	fmt.Fprintf(&b, "%-80s", "COMMENT a slash / and an = sign in a comment")
	fmt.Fprintf(&b, "%-80s", "END")

	h := ParseHeader(b.String())
	tan, err := TANFromHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if tan.W != 6248 || h["CTYPE2"] != "DEC--TAN" {
		t.Errorf("parsed %v", h)
	}
}

func TestParseHeaderCDELT(t *testing.T) {
	h := ParseHeader("NAXIS1 = 100\nNAXIS2 = 80\nCRVAL1 = 1\nCRVAL2 = 2\nCRPIX1 = 50.5\nCRPIX2 = 40.5\n" +
		"CDELT1 = -2.7777777778E-4\nCDELT2 = 2.7777777778E-4\nCROTA2 = 30\n")
	tan, err := TANFromHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	s := tan.Summary()
	closeTo(t, s.PixScale, 1, 1e-6, "pixscale")
	if s.Parity != 1 {
		t.Errorf("parity %g", s.Parity)
	}
}

func TestTANFromHeaderRejects(t *testing.T) {
	for name, text := range map[string]string{
		"empty":      "",
		"no CD":      "NAXIS1 = 100\nNAXIS2 = 80\nCRVAL1 = 1\nCRVAL2 = 2\nCRPIX1 = 1\nCRPIX2 = 1\n",
		"bad dec":    strings.Replace(cruxBlock, "-5.391111111", "95", 1),
		"not TAN":    strings.Replace(cruxBlock, "RA---TAN", "RA---SIN", 1),
		"zero scale": strings.NewReplacer("-4.44444444444E-04", "0", "4.44444444444E-04", "0").Replace(cruxBlock),
		"silly size": strings.Replace(cruxBlock, "6248", "3", 1),
		"no NAXIS2":  strings.Replace(cruxBlock, "NAXIS2", "XNAXIS2", 1),
	} {
		if _, err := TANFromHeader(ParseHeader(text)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestCruxAgreesWithNova is the end-to-end check on the paste path's
// conventions. Each fixture is what `crux solve-image` printed for a JPEG in
// the site's collection (the file as served, hinted only by the stored
// position and scale); the expected values are what nova.astrometry.net
// returned for the same picture, as stored in the images table, with the
// scale taken per pixel of the served file. If crux's y flip or the inversion
// of FromAstrometry were wrong, orientation would be off by tens of degrees
// and parity would flip; agreement across orientations all round the circle
// and four camera and telescope combinations rules both out. The tolerances
// leave room for two solvers' linear fits differing on wide, distorted fields
// (the camera lens and Mak-Newt ones differ by a quarter of a degree).
//
// Parity is not stored for these rows (they predate it); every one is a
// normal, unmirrored picture, which is what nova's default of +1 means.
func TestCruxAgreesWithNova(t *testing.T) {
	cases := []struct {
		id                     string
		ra, dec, scale, orient float64
	}{
		{"ic0434", 85.300085, -2.216952, 1.19056, 89.588},
		{"ldn1634", 79.941250, -5.868777, 1.08425, 182.281},
		{"m016", 274.889080, -13.820888, 1.69012, 124.682},
		{"m017", 275.271234, -16.302058, 1.69023, 304.398},
		{"m078", 86.708286, 0.110331, 0.69944, 275.262},
		{"ngc5139", 201.713658, -47.482809, 2.19007, 173.810},
		{"n11", 74.216051, -66.406120, 1.08094, 1.994},
		{"ngc3532", 166.408425, -58.751662, 1.08914, 359.812},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			text, err := os.ReadFile(filepath.Join("testdata", "crux", c.id+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			tan, err := TANFromHeader(ParseHeader(string(text)))
			if err != nil {
				t.Fatal(err)
			}
			s := tan.Summary()
			if sep := Separation(s.RA, s.Dec, c.ra, c.dec) * 3600; sep > 5 {
				t.Errorf("centre %.1f arcsec from nova's", sep)
			}
			if d := math.Abs(s.PixScale/c.scale - 1); d > 0.005 {
				t.Errorf("pixscale %.5f, nova %.5f", s.PixScale, c.scale)
			}
			if d := angleDiff(s.Orientation, c.orient); math.Abs(d) > 0.35 {
				t.Errorf("orientation %.3f, nova %.3f (off by %.3f)", s.Orientation, c.orient, d)
			}
			if s.Parity != 1 {
				t.Errorf("parity %g, want +1 (unmirrored)", s.Parity)
			}
			t.Logf("centre %.2f\", scale %+.3f%%, orientation %+.3f°",
				Separation(s.RA, s.Dec, c.ra, c.dec)*3600, (s.PixScale/c.scale-1)*100, angleDiff(s.Orientation, c.orient))
		})
	}
}
