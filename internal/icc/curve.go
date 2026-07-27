package icc

import (
	"encoding/binary"
	"fmt"
	"math"
)

// CurveKind distinguishes the shapes an ICC tone reproduction curve can take.
type CurveKind uint8

// The curve encodings this package understands. 'curv' with zero entries is the
// identity, with one entry a gamma, with more a sampled table; 'para' is a
// parametric function selected by a type number.
const (
	CurveNone CurveKind = iota
	CurveIdentity
	CurveGamma
	CurveTable
	CurveParametric
)

// String names the kind, for evidence strings and test output.
func (k CurveKind) String() string {
	switch k {
	case CurveIdentity:
		return "identity"
	case CurveGamma:
		return "gamma"
	case CurveTable:
		return "table"
	case CurveParametric:
		return "parametric"
	}
	return "none"
}

// Curve is a parsed tone reproduction curve. It maps a device value to a linear
// PCS value — the decode direction — which is the direction ICC defines for the
// rTRC/gTRC/bTRC tags of a matrix profile.
//
// The fields that carry data depend on Kind, but [Curve.Eval] reads whichever
// applies, so callers normally only need Kind for reporting.
type Curve struct {
	Kind CurveKind

	// Gamma is the exponent when Kind is CurveGamma. ICC v2 stores it as
	// u8Fixed8, so the familiar 2.2 arrives as 2.19921875 — the same value Adobe
	// RGB specifies, which is not a coincidence: both are 563/256.
	Gamma float64

	// Table holds the sampled curve when Kind is CurveTable, already normalised
	// to [0,1] from the file's uint16 samples. Input is implicitly evenly spaced
	// over [0,1].
	Table []float64

	// ParamType and Params describe a 'para' curve: type 0 is X^g, type 1 adds a
	// gain and offset, types 2 and 3 add a linear segment near black (type 3 is
	// the sRGB curve), type 4 adds a final offset.
	ParamType uint16
	Params    []float64
}

// parseCurve decodes a 'curv' or 'para' tag body.
func parseCurve(b []byte) (Curve, error) {
	if len(b) < 8 {
		return Curve{}, fmt.Errorf("%w: curve tag is %d bytes, need at least 8", ErrMalformed, len(b))
	}
	switch string(b[0:4]) {
	case "curv":
		return parseCurv(b)
	case "para":
		return parsePara(b)
	}
	return Curve{}, fmt.Errorf("%w: unsupported curve type %q", ErrMalformed, string(b[0:4]))
}

func parseCurv(b []byte) (Curve, error) {
	if len(b) < 12 {
		return Curve{}, fmt.Errorf("%w: 'curv' tag is %d bytes, need at least 12", ErrMalformed, len(b))
	}
	n := binary.BigEndian.Uint32(b[8:12])
	switch n {
	case 0:
		// Zero entries is the specification's spelling of "identity".
		return Curve{Kind: CurveIdentity, Gamma: 1}, nil
	case 1:
		if len(b) < 14 {
			return Curve{}, fmt.Errorf("%w: 'curv' declares 1 entry but holds no room for it", ErrMalformed)
		}
		// A single entry is a u8Fixed8 gamma, not a sample.
		g := float64(binary.BigEndian.Uint16(b[12:14])) / 256
		if g <= 0 {
			return Curve{}, fmt.Errorf("%w: 'curv' gamma is %v", ErrMalformed, g)
		}
		return Curve{Kind: CurveGamma, Gamma: g}, nil
	}
	need := uint64(12) + uint64(n)*2
	if need > uint64(len(b)) {
		return Curve{}, fmt.Errorf("%w: 'curv' declares %d entries needing %d bytes, tag is %d",
			ErrMalformed, n, need, len(b))
	}
	tab := make([]float64, n)
	for i := range tab {
		tab[i] = float64(binary.BigEndian.Uint16(b[12+i*2:])) / 65535
	}
	return Curve{Kind: CurveTable, Table: tab}, nil
}

// paramCounts is how many s15Fixed16 parameters each 'para' function type carries.
var paramCounts = map[uint16]int{0: 1, 1: 3, 2: 4, 3: 5, 4: 7}

func parsePara(b []byte) (Curve, error) {
	if len(b) < 12 {
		return Curve{}, fmt.Errorf("%w: 'para' tag is %d bytes, need at least 12", ErrMalformed, len(b))
	}
	typ := binary.BigEndian.Uint16(b[8:10])
	n, ok := paramCounts[typ]
	if !ok {
		return Curve{}, fmt.Errorf("%w: 'para' function type %d is not defined", ErrMalformed, typ)
	}
	need := 12 + n*4
	if need > len(b) {
		return Curve{}, fmt.Errorf("%w: 'para' type %d needs %d bytes, tag is %d", ErrMalformed, typ, need, len(b))
	}
	ps := make([]float64, n)
	for i := range ps {
		ps[i] = s15Fixed16(binary.BigEndian.Uint32(b[12+i*4:]))
	}
	return Curve{Kind: CurveParametric, ParamType: typ, Params: ps}, nil
}

// Eval maps a device value to linear light. Inputs outside [0,1] are evaluated by
// extending the curve's own behaviour rather than clamping: a table is extrapolated
// from its end segments and a power law is extended oddly, matching the extended
// range convention the color package uses. Callers comparing a profile against a
// known space only ever sample [0,1], but nothing here forces them to.
func (c Curve) Eval(x float64) float64 {
	switch c.Kind {
	case CurveIdentity:
		return x
	case CurveGamma:
		return oddPow(x, c.Gamma)
	case CurveTable:
		return c.evalTable(x)
	case CurveParametric:
		return c.evalPara(x)
	}
	return x
}

func oddPow(x, g float64) float64 {
	if x < 0 {
		return -math.Pow(-x, g)
	}
	return math.Pow(x, g)
}

func (c Curve) evalTable(x float64) float64 {
	n := len(c.Table)
	switch n {
	case 0:
		return x
	case 1:
		return c.Table[0]
	}
	t := x * float64(n-1)
	i := int(math.Floor(t))
	// Clamp the *index* into the last usable segment, then let the interpolation
	// weight run past [0,1]. That extrapolates along the end segment instead of
	// flattening, so an out-of-range input keeps its ordering.
	if i < 0 {
		i = 0
	}
	if i > n-2 {
		i = n - 2
	}
	f := t - float64(i)
	return c.Table[i] + f*(c.Table[i+1]-c.Table[i])
}

// evalPara implements the five parametricCurveType functions from ICC.1:2010
// table 65. Type 3 is the sRGB curve; type 0 is a bare power law.
func (c Curve) evalPara(x float64) float64 {
	p := c.Params
	switch c.ParamType {
	case 0:
		if len(p) < 1 {
			return x
		}
		return oddPow(x, p[0])
	case 1: // Y = (aX+b)^g for X >= -b/a, else 0
		if len(p) < 3 {
			return x
		}
		g, a, b := p[0], p[1], p[2]
		if a == 0 {
			return 0
		}
		if x >= -b/a {
			return oddPow(a*x+b, g)
		}
		return 0
	case 2: // Y = (aX+b)^g + c for X >= -b/a, else c
		if len(p) < 4 {
			return x
		}
		g, a, b, cc := p[0], p[1], p[2], p[3]
		if a == 0 {
			return cc
		}
		if x >= -b/a {
			return oddPow(a*x+b, g) + cc
		}
		return cc
	case 3: // Y = (aX+b)^g for X >= d, Y = cX for X < d  -- the sRGB shape
		if len(p) < 5 {
			return x
		}
		g, a, b, cc, d := p[0], p[1], p[2], p[3], p[4]
		if x >= d {
			return oddPow(a*x+b, g)
		}
		return cc * x
	case 4: // Y = (aX+b)^g + e for X >= d, Y = cX + f for X < d
		if len(p) < 7 {
			return x
		}
		g, a, b, cc, d, e, f := p[0], p[1], p[2], p[3], p[4], p[5], p[6]
		if x >= d {
			return oddPow(a*x+b, g) + e
		}
		return cc*x + f
	}
	return x
}

// Describe renders the curve in one short phrase for evidence strings.
func (c Curve) Describe() string {
	switch c.Kind {
	case CurveIdentity:
		return "identity curve"
	case CurveGamma:
		return fmt.Sprintf("gamma %.6g", c.Gamma)
	case CurveTable:
		return fmt.Sprintf("%d-entry table", len(c.Table))
	case CurveParametric:
		return fmt.Sprintf("parametric type %d", c.ParamType)
	}
	return "no curve"
}

// TRC returns the parsed tone reproduction curve for one channel, addressed by tag
// signature "rTRC", "gTRC" or "bTRC".
func (p *Profile) TRC(sig string) (Curve, error) {
	b, ok := p.TagData(sig)
	if !ok {
		return Curve{}, fmt.Errorf("%w: no %s tag", ErrMalformed, sig)
	}
	return parseCurve(b)
}

// TRCs returns all three channel curves. Most profiles point the three tags at one
// shared byte range, in which case the three results are equal.
func (p *Profile) TRCs() (r, g, b Curve, err error) {
	if r, err = p.TRC("rTRC"); err != nil {
		return
	}
	if g, err = p.TRC("gTRC"); err != nil {
		return
	}
	b, err = p.TRC("bTRC")
	return
}
