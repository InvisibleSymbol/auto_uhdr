package icc

import (
	"fmt"
	"math"
	"strings"

	"github.com/invis/arw2uhdr/internal/color"
)

// Confidence grades how firmly an [Identification] holds.
//
// The grades exist so a caller can act differently on "measured, matches Display P3
// to five decimal places" and "the description string said P3 but there were no
// colorants to check". A pipeline might proceed silently on Exact, log on Close,
// warn on Named, and refuse or fall back on None.
type Confidence uint8

// Confidence levels, in increasing order of trust.
const (
	// None: nothing identified the space. Space is color.Unknown.
	None Confidence = iota
	// Named: only a text field matched — the profile description, or an EXIF
	// tag with no profile behind it. Nothing was measured.
	Named
	// Close: the measured primaries and curve are near a known space but outside
	// the tight tolerance. A custom monitor profile lands here.
	Close
	// Exact: measured primaries and tone curve both match a known space.
	Exact
)

// String names the confidence level.
func (c Confidence) String() string {
	switch c {
	case Named:
		return "named"
	case Close:
		return "close"
	case Exact:
		return "exact"
	}
	return "none"
}

// Identification is the verdict on what colour space a profile or file describes,
// together with the evidence behind it.
//
// Evidence is deliberately human-readable and deliberately kept even on success:
// when a photograph comes out with the wrong colour, the question is always "what
// did the converter think this file was, and why", and a log line that answers it
// is worth more than a bare enum.
type Identification struct {
	Space      color.Space
	Confidence Confidence
	Evidence   []string

	// ChromaDelta is the largest xy chromaticity distance between the profile's
	// four reconstructed chromaticities and the matched space's, or NaN when no
	// primaries could be measured.
	ChromaDelta float64
	// CurveDelta is the largest difference between the profile's tone curve and
	// the matched space's EOTF over [0,1], or NaN when no curve was measured.
	CurveDelta float64
}

// unknownID is the honest answer, used everywhere a guess would otherwise be
// tempting.
func unknownID(evidence ...string) Identification {
	return Identification{
		Space:       color.Unknown,
		Confidence:  None,
		Evidence:    evidence,
		ChromaDelta: math.NaN(),
		CurveDelta:  math.NaN(),
	}
}

// OK reports whether a usable colour space was identified.
func (id Identification) OK() bool { return id.Space.Valid() }

// String renders the verdict and its evidence on one line.
func (id Identification) String() string {
	if len(id.Evidence) == 0 {
		return fmt.Sprintf("%s (%s)", id.Space, id.Confidence)
	}
	return fmt.Sprintf("%s (%s: %s)", id.Space, id.Confidence, strings.Join(id.Evidence, "; "))
}

// Matching tolerances.
//
// chromaExact is one part in a thousand of an xy coordinate. That is comfortably
// wider than the s15Fixed16 quantisation of the colorant tags (about 1.5e-5) and
// the round trip through D50 adaptation, and comfortably narrower than the gap
// between any two of the spaces this package knows: the closest pair, Display P3
// and Adobe RGB, are 0.0585 apart. There is no ambiguity to resolve here, only
// noise to absorb.
//
// chromaClose is the "custom profile for a real monitor" band. A display calibrated
// to sRGB will not land on the published chromaticities, but a profile 0.02 away
// from sRGB and 0.09 away from everything else is still telling you something.
const (
	chromaExact = 1e-3
	chromaClose = 2e-2
	curveExact  = 2e-3
	curveClose  = 3e-2
	curveSteps  = 64
)

// Identify decides which [color.Space] the profile describes.
//
// The decision is made from measurements first and text second, in that order and
// for that reason: a profile's description is written by whoever made it and is
// routinely stale, copied, or simply "Custom", while its colorants and tone curve
// are the thing a CMM would actually use. So the primaries are reconstructed to the
// device illuminant, compared against every known space's chromaticities, and the
// tone curve is sampled and compared against that space's EOTF. Only if there are
// no colorants to measure — a LUT-based profile, or a truncated one — does the
// description get a vote, and then the result is graded [Named] so the caller knows
// nothing was verified.
//
// A profile that matches nothing returns [color.Unknown]. That is the point: the
// bug this package exists to fix was assuming sRGB when the answer was not known.
func (p *Profile) Identify() Identification {
	if p == nil {
		return unknownID("no profile")
	}
	var ev []string
	if d := p.Description(); d != "" {
		ev = append(ev, fmt.Sprintf("description %q", d))
	}
	ev = append(ev, fmt.Sprintf("ICC v%s %s/%s", p.Header.Version, p.Header.Class, strings.TrimSpace(p.Header.DataSpace)))

	if !p.Header.IsRGBMatrix() {
		ev = append(ev, fmt.Sprintf("data space %q with %q PCS is not an RGB matrix profile; its transform is in lookup tables this package does not evaluate",
			strings.TrimSpace(p.Header.DataSpace), strings.TrimSpace(p.Header.PCS)))
		return withEvidence(p.identifyByName(), ev)
	}

	prim, hasPrim := p.Primaries()
	if !hasPrim {
		ev = append(ev, "no usable rXYZ/gXYZ/bXYZ colorants to measure")
		return withEvidence(p.identifyByName(), ev)
	}

	best, bestDelta := color.Unknown, math.Inf(1)
	for _, s := range color.Spaces() {
		if s == color.LinearSRGB {
			continue // same primaries as sRGB; the curve below tells them apart
		}
		if d := prim.MaxChromaDelta(s.Primaries()); d < bestDelta {
			best, bestDelta = s, d
		}
	}
	ev = append(ev, fmt.Sprintf("primaries R(%.4f,%.4f) G(%.4f,%.4f) B(%.4f,%.4f) W(%.4f,%.4f), %.5f from %s",
		prim.R.X, prim.R.Y, prim.G.X, prim.G.Y, prim.B.X, prim.B.Y, prim.White.X, prim.White.Y, bestDelta, best))

	curveDelta := math.NaN()
	curveMatched := false
	if rc, gc, bc, err := p.TRCs(); err == nil {
		ev = append(ev, "tone curve "+rc.Describe())
		// A matrix profile with per-channel curves that disagree is not one of
		// the spaces we know; note it rather than silently using red's.
		if !curvesAgree(rc, gc, bc) {
			ev = append(ev, "per-channel tone curves differ, so this is not a single-transfer-function space")
		}
		candidate := best
		if d := curveDistance(rc, color.LinearSRGB); d <= curveExact && best == color.SRGB {
			// Linear sRGB is sRGB's primaries with an identity curve.
			candidate = color.LinearSRGB
		}
		curveDelta = curveDistance(rc, candidate)
		curveMatched = curveDelta <= curveExact
		ev = append(ev, fmt.Sprintf("curve is %.5f from %s's EOTF", curveDelta, candidate))
		best = candidate
	} else {
		ev = append(ev, "no readable tone curve: "+err.Error())
	}

	id := Identification{Space: best, ChromaDelta: bestDelta, CurveDelta: curveDelta}
	switch {
	case bestDelta <= chromaExact && curveMatched:
		id.Confidence = Exact
	case bestDelta <= chromaClose && (curveMatched || curveDelta <= curveClose):
		id.Confidence = Close
	case bestDelta <= chromaExact:
		// Right gamut, wrong curve. Naming the space would misdescribe the file,
		// so report the gamut as evidence and the space as unknown.
		ev = append(ev, fmt.Sprintf("gamut matches %s but its tone curve does not; refusing to name a space", best))
		id.Space, id.Confidence = color.Unknown, None
	default:
		ev = append(ev, fmt.Sprintf("closest known space %s is %.5f away in xy, beyond the %.3f tolerance",
			best, bestDelta, chromaClose))
		id.Space, id.Confidence = color.Unknown, None
	}
	return withEvidence(id, ev)
}

func withEvidence(id Identification, ev []string) Identification {
	id.Evidence = append(ev, id.Evidence...)
	return id
}

// curvesAgree reports whether three channel curves are the same function, which is
// what every space this package models requires.
func curvesAgree(a, b, c Curve) bool {
	for i := range 17 {
		x := float64(i) / 16
		va, vb, vc := a.Eval(x), b.Eval(x), c.Eval(x)
		if math.Abs(va-vb) > 1e-4 || math.Abs(va-vc) > 1e-4 {
			return false
		}
	}
	return true
}

// curveDistance is the largest absolute difference between an ICC tone curve and a
// known space's EOTF, sampled uniformly over [0,1].
//
// Sampling is uniform in the *encoded* domain rather than perceptually weighted
// because that is where the curves are defined and where a sampled 'curv' table's
// entries live; a mismatch anywhere in that domain is a mismatch.
func curveDistance(c Curve, s color.Space) float64 {
	worst := 0.0
	for i := range curveSteps + 1 {
		x := float64(i) / curveSteps
		got := c.Eval(x)
		want := float64(s.Decode(float32(x)))
		if d := math.Abs(got - want); d > worst {
			worst = d
		}
	}
	return worst
}

// identifyByName is the last resort: match the profile's description text against
// the spellings [color.ParseSpace] knows, plus the handful of long-form names that
// appear in real profile descriptions. The result is always graded [Named] because
// nothing was measured.
//
// It reports only its own evidence; the caller merges in whatever it had already
// gathered with [withEvidence].
func (p *Profile) identifyByName() Identification {
	desc := p.Description()
	if desc == "" {
		return unknownID("no description to fall back on")
	}
	if s, ok := spaceFromText(desc); ok {
		return Identification{
			Space:       s,
			Confidence:  Named,
			Evidence:    []string{fmt.Sprintf("matched %s by description text alone; no colorants were measured", s)},
			ChromaDelta: math.NaN(),
			CurveDelta:  math.NaN(),
		}
	}
	return unknownID(fmt.Sprintf("description %q matches no known space", desc))
}

// descriptionAliases maps substrings that appear in real profile descriptions to
// the space they name. Order matters: the list is scanned in order, so the more
// specific spellings come first ("adobe rgb" before "rgb" would be a bug, but
// "srgb" must beat "rgb" and "display p3" must beat "p3").
var descriptionAliases = []struct {
	sub   string
	space color.Space
}{
	{"srgb", color.SRGB},
	{"iec61966-2.1", color.SRGB},
	{"iec619662.1", color.SRGB},
	{"adobergb", color.AdobeRGB},
	{"adobe rgb", color.AdobeRGB},
	{"compatiblewithadobergb1998", color.AdobeRGB},
	{"oprgb", color.AdobeRGB},
	{"iec61966-2.5", color.AdobeRGB},
	{"displayp3", color.DisplayP3},
	{"display p3", color.DisplayP3},
	{"apple p3", color.DisplayP3},
	{"p3-d65", color.DisplayP3},
	{"rec2020", color.BT2020},
	{"rec. 2020", color.BT2020},
	{"bt.2020", color.BT2020},
	{"bt2020", color.BT2020},
	{"itu-r bt.2020", color.BT2020},
}

// spaceFromText matches a free-form profile description against known space names.
// It tries the exact parser first — a description of literally "sRGB" should not
// need a substring table — then falls back to substring search.
func spaceFromText(s string) (color.Space, bool) {
	if sp, err := color.ParseSpace(s); err == nil && sp.Valid() {
		return sp, true
	}
	low := strings.ToLower(s)
	for _, a := range descriptionAliases {
		if strings.Contains(low, a.sub) {
			return a.space, true
		}
	}
	// Try again with separators removed, so "Adobe-RGB(1998)" and "AdobeRGB1998"
	// both land.
	squashed := strings.Map(func(r rune) rune {
		if strings.ContainsRune(" -_.():/\t", r) {
			return -1
		}
		return r
	}, low)
	for _, a := range descriptionAliases {
		sub := strings.Map(func(r rune) rune {
			if strings.ContainsRune(" -_.():/\t", r) {
				return -1
			}
			return r
		}, a.sub)
		if sub != "" && strings.Contains(squashed, sub) {
			return a.space, true
		}
	}
	return color.Unknown, false
}

// IdentifyBytes parses an ICC profile and identifies it in one call, returning the
// parsed profile too so a caller can report on it. A parse failure is reported as
// an unknown identification with the error as evidence, rather than swallowed:
// callers that only want the verdict need not handle the error separately.
func IdentifyBytes(b []byte) (Identification, *Profile, error) {
	p, err := Parse(b)
	if err != nil {
		return unknownID("profile did not parse: " + err.Error()), nil, err
	}
	return p.Identify(), p, nil
}
