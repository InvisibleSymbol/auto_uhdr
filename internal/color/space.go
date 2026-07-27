package color

import (
	"fmt"
	"strings"
)

// Space names an RGB colour space: a set of [Primaries] plus a [Transfer]
// function. It is a small comparable value, so it can sit in an options struct, be
// compared with ==, round-trip through JSON or a command-line flag, and be passed
// around without allocating.
//
// The zero value is [Unknown], which is deliberately inert: it has no primaries,
// an identity transfer function and identity conversion matrices. Code that reads
// a colour space from a file and gets Unknown back has learned something real —
// that the file did not say — and should decide what to assume, rather than being
// handed a silent sRGB default.
type Space uint8

// The colour spaces this package knows about.
const (
	// Unknown is the zero value: no primaries, identity everything. It means
	// "not determined", never "probably sRGB".
	Unknown Space = iota

	// SRGB is IEC 61966-2-1: BT.709 primaries, D65 white, the piecewise sRGB
	// transfer function. This is what a Sony camera JPEG tagged ColorSpace=1 /
	// InteropIndex=R98 contains.
	SRGB

	// LinearSRGB is sRGB's primaries and white point with no transfer function
	// applied — linear light on BT.709 primaries. It is the pipeline's
	// [WorkingSpace].
	LinearSRGB

	// DisplayP3 is Apple's Display P3: the DCI-P3 primaries on a D65 white
	// point, encoded with the *sRGB* transfer function rather than DCI's
	// gamma 2.6. Mixing those two up is the classic Display P3 bug.
	DisplayP3

	// AdobeRGB is Adobe RGB (1998), a.k.a. opRGB / IEC 61966-2-5: a wider green
	// primary than sRGB, D65 white, and a pure 2.19921875 power law with no
	// linear toe.
	AdobeRGB

	// BT2020 is Rec. ITU-R BT.2020 with its SDR transfer function. See
	// [BT2020Encode] on why this is not PQ or HLG.
	BT2020
)

// WorkingSpace is the space the rest of the pipeline computes in: linear light on
// BT.709/sRGB primaries with a D65 white point. Gain maps, registration and the
// HDR build all assume their inputs are already here.
const WorkingSpace = LinearSRGB

// spaceInfo is the fully derived description of one space. Everything except the
// primaries, the transfer function and the names is computed in init.
type spaceInfo struct {
	name    string   // canonical machine-readable name
	label   string   // human-readable label
	aliases []string // normalised spellings ParseSpace also accepts
	prim    Primaries
	tf      Transfer

	rgbToXYZ    Matrix3
	xyzToRGB    Matrix3
	toWorking   Matrix3
	fromWorking Matrix3
	luma        [3]float64
}

// Chromaticities as published. sRGB/BT.709 from IEC 61966-2-1 and ITU-R BT.709-6;
// Display P3 from SMPTE RP 431-2 primaries with Apple's D65 white; Adobe RGB from
// the Adobe RGB (1998) Color Image Encoding specification; BT.2020 from ITU-R
// BT.2020-2 Table 3.
var (
	// PrimariesBT709 are the sRGB / BT.709 primaries on D65.
	PrimariesBT709 = Primaries{
		R:     Chromaticity{0.640, 0.330},
		G:     Chromaticity{0.300, 0.600},
		B:     Chromaticity{0.150, 0.060},
		White: D65,
	}
	// PrimariesP3 are the DCI-P3 primaries on a D65 white point.
	PrimariesP3 = Primaries{
		R:     Chromaticity{0.680, 0.320},
		G:     Chromaticity{0.265, 0.690},
		B:     Chromaticity{0.150, 0.060},
		White: D65,
	}
	// PrimariesAdobeRGB are the Adobe RGB (1998) primaries on D65. Only the green
	// primary differs from BT.709 — which is precisely why treating Adobe RGB as
	// sRGB pushes an error into the channel that dominates luminance.
	PrimariesAdobeRGB = Primaries{
		R:     Chromaticity{0.640, 0.330},
		G:     Chromaticity{0.210, 0.710},
		B:     Chromaticity{0.150, 0.060},
		White: D65,
	}
	// PrimariesBT2020 are the ITU-R BT.2020 primaries on D65.
	PrimariesBT2020 = Primaries{
		R:     Chromaticity{0.708, 0.292},
		G:     Chromaticity{0.170, 0.797},
		B:     Chromaticity{0.131, 0.046},
		White: D65,
	}
)

// spaces is indexed by Space. Entries are completed by init.
var spaces = [...]spaceInfo{
	Unknown: {
		name:  "unknown",
		label: "unknown",
		tf:    transferLinear,
	},
	SRGB: {
		name:    "srgb",
		label:   "sRGB",
		aliases: []string{"bt709", "rec709", "709", "iec6196621", "srgbiec6196621"},
		prim:    PrimariesBT709,
		tf:      transferSRGB,
	},
	LinearSRGB: {
		name:    "linear-srgb",
		label:   "linear sRGB (BT.709 primaries, no transfer function)",
		aliases: []string{"linear", "linearsrgb", "linearbt709", "linearrec709", "scenelinear"},
		prim:    PrimariesBT709,
		tf:      transferLinear,
	},
	DisplayP3: {
		name:    "display-p3",
		label:   "Display P3",
		aliases: []string{"displayp3", "p3", "p3d65", "applep3", "p3display"},
		prim:    PrimariesP3,
		tf:      transferSRGB,
	},
	AdobeRGB: {
		name:    "adobe-rgb",
		label:   "Adobe RGB (1998)",
		aliases: []string{"adobergb", "adobergb1998", "a98", "a98rgb", "oprgb", "iec6196625"},
		prim:    PrimariesAdobeRGB,
		tf:      transferAdobeRGB,
	},
	BT2020: {
		name:    "bt2020",
		label:   "BT.2020",
		aliases: []string{"rec2020", "2020", "iturbt2020", "bt2020ncl"},
		prim:    PrimariesBT2020,
		tf:      transferBT2020,
	},
}

// byName resolves a normalised spelling to a Space.
var byName = map[string]Space{}

func init() {
	work := spaces[WorkingSpace].prim.XYZToRGB()
	workInv := spaces[WorkingSpace].prim.RGBToXYZ()
	for s := range spaces {
		in := &spaces[s]
		if Space(s) == Unknown {
			in.rgbToXYZ, in.xyzToRGB = Identity3, Identity3
			in.toWorking, in.fromWorking = Identity3, Identity3
			byName[in.name] = Unknown
			byName[""] = Unknown
			continue
		}
		in.rgbToXYZ = in.prim.RGBToXYZ()
		in.xyzToRGB = in.prim.XYZToRGB()
		in.luma = in.prim.LumaWeights()
		// Adapt only if the white points genuinely differ; every space here is
		// D65, so this is the identity in practice and exactly the identity when
		// the primaries also match.
		adapt := Adapt(in.prim.WhiteXYZ(), spaces[WorkingSpace].prim.WhiteXYZ())
		in.toWorking = work.Mul(adapt.Mul(in.rgbToXYZ))
		back := Adapt(spaces[WorkingSpace].prim.WhiteXYZ(), in.prim.WhiteXYZ())
		in.fromWorking = in.xyzToRGB.Mul(back.Mul(workInv))
		if in.prim == spaces[WorkingSpace].prim {
			// Identical primaries and white: the conversion is exactly the
			// identity, and saying so beats leaving 1e-16 rounding in a matrix
			// that then gets multiplied over every pixel of every image.
			in.toWorking, in.fromWorking = Identity3, Identity3
		}
		byName[normalizeName(in.name)] = Space(s)
		for _, a := range in.aliases {
			byName[a] = Space(s)
		}
	}
}

// normalizeName folds a colour-space spelling to its lookup key: lower case with
// separators and punctuation removed, so "Display P3", "display-p3" and "BT.2020"
// all land where you would expect.
func normalizeName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case ' ', '-', '_', '.', '(', ')', '/', ':', '\t':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// info returns the description of s, falling back to Unknown's inert entry for an
// out-of-range value so a corrupt Space read from a config file cannot panic.
func (s Space) info() *spaceInfo {
	if int(s) >= len(spaces) {
		return &spaces[Unknown]
	}
	return &spaces[s]
}

// Valid reports whether s is a known colour space (i.e. not [Unknown] and not an
// out-of-range value).
func (s Space) Valid() bool { return s != Unknown && int(s) < len(spaces) }

// String returns the canonical machine-readable name, e.g. "display-p3".
func (s Space) String() string { return s.info().name }

// Label returns the human-readable name, e.g. "Adobe RGB (1998)".
func (s Space) Label() string { return s.info().label }

// Primaries returns the space's chromaticities. For [Unknown] it is the zero
// Primaries.
func (s Space) Primaries() Primaries { return s.info().prim }

// Transfer returns the space's OETF/EOTF pair. For [Unknown] and [LinearSRGB] it
// is the identity pair.
func (s Space) Transfer() Transfer { return s.info().tf }

// Encode applies the space's OETF to one channel value (linear -> encoded).
func (s Space) Encode(v float32) float32 { return s.info().tf.Encode(v) }

// Decode applies the space's EOTF to one channel value (encoded -> linear).
func (s Space) Decode(v float32) float32 { return s.info().tf.Decode(v) }

// RGBToXYZ returns the matrix from this space's linear RGB to CIE XYZ under its own
// white point.
func (s Space) RGBToXYZ() Matrix3 { return s.info().rgbToXYZ }

// XYZToRGB returns the inverse of [Space.RGBToXYZ].
func (s Space) XYZToRGB() Matrix3 { return s.info().xyzToRGB }

// ToWorking returns the 3x3 matrix from this space's linear RGB to the linear
// [WorkingSpace] (BT.709 primaries, D65). It is exactly the identity for spaces
// that already share those primaries, and is derived from the primaries — via XYZ,
// with Bradford adaptation if the white points differ — for the rest.
func (s Space) ToWorking() Matrix3 { return s.info().toWorking }

// FromWorking returns the inverse of [Space.ToWorking].
func (s Space) FromWorking() Matrix3 { return s.info().fromWorking }

// LumaWeights returns the relative-luminance coefficients for linear RGB in this
// space's own primaries. Callers computing a luma should use these instead of
// hardcoding BT.709's 0.2126/0.7152/0.0722, which are only correct for [SRGB] and
// [LinearSRGB].
//
// For [Unknown] the weights are the zero array; a caller that has not established
// a colour space has no basis for a luminance formula, and a zero result is a
// visible failure rather than a plausible-looking wrong number.
func (s Space) LumaWeights() [3]float64 { return s.info().luma }

// Luma returns the relative luminance of a linear RGB triple expressed in this
// space's primaries.
func (s Space) Luma(r, g, b float64) float64 {
	w := s.info().luma
	return w[0]*r + w[1]*g + w[2]*b
}

// LinearMatrix returns the 3x3 matrix converting linear RGB in src to linear RGB in
// dst, composing through XYZ with Bradford adaptation when the white points differ.
// It is the identity when the two spaces share primaries and white point.
func LinearMatrix(src, dst Space) Matrix3 {
	if src == dst || src.Primaries() == dst.Primaries() {
		return Identity3
	}
	if !src.Valid() || !dst.Valid() {
		return Identity3
	}
	adapt := Adapt(src.Primaries().WhiteXYZ(), dst.Primaries().WhiteXYZ())
	return dst.XYZToRGB().Mul(adapt.Mul(src.RGBToXYZ()))
}

// Spaces returns every known colour space, excluding [Unknown], in declaration
// order. It is what a command-line flag or a help message should enumerate.
func Spaces() []Space {
	out := make([]Space, 0, len(spaces)-1)
	for s := range spaces {
		if Space(s) != Unknown {
			out = append(out, Space(s))
		}
	}
	return out
}

// ErrUnknownSpace is returned by [ParseSpace] for a name it does not recognise.
var ErrUnknownSpace = fmt.Errorf("color: unrecognised colour space")

// ParseSpace resolves a colour-space name. Matching ignores case, spaces, hyphens,
// underscores, dots and parentheses, and accepts the common aliases, so "Display
// P3", "displayp3", "p3" and "P3-D65" all resolve to [DisplayP3]. The empty string
// and "unknown" resolve to [Unknown] without an error, because "the caller did not
// say" is a legitimate answer.
func ParseSpace(name string) (Space, error) {
	if s, ok := byName[normalizeName(name)]; ok {
		return s, nil
	}
	return Unknown, fmt.Errorf("%w: %q", ErrUnknownSpace, name)
}

// MarshalText implements encoding.TextMarshaler so a Space survives a JSON options
// file as its canonical name rather than an opaque integer.
func (s Space) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler; see [ParseSpace].
func (s *Space) UnmarshalText(b []byte) error {
	got, err := ParseSpace(string(b))
	if err != nil {
		return err
	}
	*s = got
	return nil
}
