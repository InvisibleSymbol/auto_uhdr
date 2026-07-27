package basefix

import (
	"math"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// lumaWeights are the working space's BT.709 luminance coefficients, resolved once. The
// per-pixel loops below run tens of millions of times per image, so the map lookup inside
// [color.Space.LumaWeights] is hoisted out rather than paid per pixel.
var lumaWeights = color.WorkingSpace.LumaWeights()

// lumaOf returns relative luminance for a linear working-space triple.
func lumaOf(r, g, b float32) float64 {
	return lumaWeights[0]*float64(r) + lumaWeights[1]*float64(g) + lumaWeights[2]*float64(b)
}

// shoulder is the highlight compression curve: the identity up to knee, then a concave
// roll-off that reaches exactly 1.0 at top. It works on *encoded* levels, because that is
// where "how much contrast did this cost" is a fair question — a fixed number of code
// values means roughly the same visible step anywhere in the range, and a fixed linear
// increment does not.
//
// In units of the output range still available above the knee,
//
//	u    = (e-knee)/(1-knee),   p = (top-knee)/(1-knee),
//	g(u) = u·(1 + u/p²)/(1 + u),
//	f(e) = knee + (1-knee)·min(g(u), 1)
//
// which is the Reinhard curve extended with a white point, shifted to start at the knee.
// Four properties are load-bearing:
//
//   - f(knee) = knee and f'(knee) = 1 exactly, so the compressed range joins the untouched
//     range with no step and no visible change of gradient. That join is a seam running
//     right through the midtones of every bright object in the frame, so a merely
//     continuous curve is not good enough; it has to be continuous in slope too.
//   - f(top) = 1 exactly, so the code values are spent on scene levels that exist. A curve
//     that only approaches 1 asymptotically reserves range for a brightness the frame does
//     not contain and recovers less for it.
//   - g'(u) = (1 + 2u/p² + u²/p²)/(1+u)² > 0 for every u ≥ 0: monotone everywhere, so scene
//     order is never inverted, and g'(top) = (2 + 2/p)/(1+p)² is *non-zero*. That last part
//     is why this is not the obvious pure-power curve knee + (1-knee)(1-(1-x)^p), which has
//     zero slope at top and therefore flattens the top of its own range. Measured on
//     DSC01062 the power curve left 58% of the fully-clipped pixels still at code 255 and
//     on DSC01885 99% — it recovered the transition and crushed the core. The numbers in
//     the package doc are this curve's.
//   - p = 1 when top = 1, where g(u) = u(1+u)/(1+u) = u and the curve is exactly the
//     identity, so the degenerate case needs no special handling beyond the clamp.
type shoulder struct {
	knee float64
	top  float64
	p    float64
	// flat is true when there is nothing above 1.0 to make room for, in which case the
	// curve degenerates to the identity followed by a clamp.
	flat bool
}

// newShoulder builds the curve compressing [knee, top] into [knee, 1]. top is the encoded
// level the reconstruction actually reaches; values at or below 1 mean the reconstruction
// fits already and no compression is applied.
func newShoulder(knee, top float64) shoulder {
	knee = xmath.Clamp01(knee)
	if top <= 1 || knee >= 1 || top <= knee {
		return shoulder{knee: knee, top: math.Max(top, 1), p: 1, flat: true}
	}
	return shoulder{knee: knee, top: top, p: (top - knee) / (1 - knee), flat: false}
}

// apply maps an encoded level through the curve. Input below the knee comes back
// unchanged bit for bit, which is what makes the "do no harm" guarantee exact rather than
// approximate.
func (s shoulder) apply(e float64) float64 {
	if e <= s.knee {
		return e
	}
	if s.flat {
		return math.Min(e, 1)
	}
	u := (e - s.knee) / (1 - s.knee)
	g := u * (1 + u/(s.p*s.p)) / (1 + u)
	return s.knee + (1-s.knee)*math.Min(g, 1)
}

// headroom reports the compression the curve applies at its top, in stops of encoded
// level. It exists so the trade can be reported as a number instead of asserted.
func (s shoulder) headroom() float64 {
	if s.flat {
		return 0
	}
	return math.Log2(s.top)
}
