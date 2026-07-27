// Package color provides the colour-management primitives the pipeline needs to
// stop assuming every input is sRGB: named RGB colour [Space]s carrying their own
// primaries and transfer functions, matrices derived from those primaries, and the
// encoded-to-working-space conversion path.
//
// # Working space
//
// The pipeline's working space is linear sRGB — linear light on BT.709 primaries
// with a D65 white point ([WorkingSpace]). Gain-map maths, registration and the
// HDR build all happen there. The job of this package is to get pixels into it
// correctly no matter what the camera or the ICC profile said, and to hand out the
// luma weights that belong to whichever space a caller is actually working in.
//
// # Why derive instead of tabulate
//
// Every matrix here is computed from four chromaticity pairs (see [Primaries]) at
// package-initialisation time rather than transcribed. Transcribed matrices drift
// from the primaries they claim to implement, and the failure is silent: a wrong
// coefficient in the fourth decimal place tints highlights instead of raising an
// error. Deriving them means a space is defined in exactly one place, and the
// tests compare the derivation against independently published values.
//
// The same argument applies to luma weights. 0.2126/0.7152/0.0722 is not "the"
// luminance formula, it is the middle row of the BT.709 RGB-to-XYZ matrix; used on
// Display P3 or Adobe RGB pixels it computes the wrong luminance, and because the
// error is per-channel it shows up as a hue shift in highlights rather than an
// honest brightness offset. [Space.LumaWeights] returns the right row for the
// space in hand.
//
// # Extended range
//
// imaging.Image carries values outside [0,1] for the HDR stage, so no transfer
// function in this package clamps. Each one extends its own segments — linear
// below the knee so negatives stay negative, power above it so highlights keep
// encoding monotonically — which makes every Encode/Decode pair an exact mutual
// inverse over the whole real line. Quantisation to 8 bits is the caller's step
// and the caller's clamp.
package color
