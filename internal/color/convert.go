package color

import (
	"errors"
	"fmt"
)

// ErrBadBuffer is returned by the buffer-level conversions when the slices they
// were handed cannot describe interleaved RGB triples.
var ErrBadBuffer = errors.New("color: bad RGB buffer")

// DecodeToWorking converts one encoded RGB triple in space s to linear
// [WorkingSpace] RGB. It is the whole colour-management story for a single pixel,
// in the order it must happen:
//
//  1. undo the space's transfer function, giving linear light on the *source*
//     primaries;
//  2. apply the source-to-working 3x3, giving linear light on BT.709 primaries.
//
// Doing (2) without (1) — mixing channels while they are still gamma-encoded — is
// the mistake that makes wide-gamut sources come out with tinted highlights.
//
// Nothing is clamped: negative and above-1 values pass straight through, which is
// both required by the extended-range convention and expected, since a wide-gamut
// colour outside the BT.709 gamut legitimately maps to a negative working-space
// channel.
//
// For s == [Unknown] this returns the input unchanged; the caller is responsible
// for having established a space first.
func (s Space) DecodeToWorking(r, g, b float32) (float32, float32, float32) {
	in := s.info()
	lr, lg, lb := in.tf.Decode(r), in.tf.Decode(g), in.tf.Decode(b)
	if in.toWorking == Identity3 {
		return lr, lg, lb
	}
	x, y, z := in.toWorking.Apply(float64(lr), float64(lg), float64(lb))
	return float32(x), float32(y), float32(z)
}

// EncodeFromWorking is the inverse of [Space.DecodeToWorking]: linear working-space
// RGB to encoded RGB in s. It matrixes first and applies the transfer function
// last.
func (s Space) EncodeFromWorking(r, g, b float32) (float32, float32, float32) {
	in := s.info()
	lr, lg, lb := float64(r), float64(g), float64(b)
	if in.fromWorking != Identity3 {
		lr, lg, lb = in.fromWorking.Apply(lr, lg, lb)
	}
	return in.tf.Encode(float32(lr)), in.tf.Encode(float32(lg)), in.tf.Encode(float32(lb))
}

// LinearizeRGB converts an interleaved RGB float32 buffer encoded in space s into
// linear [WorkingSpace] RGB, writing into dst. dst and src must have the same
// length and that length must be a multiple of 3; dst may alias src exactly, for an
// in-place conversion.
//
// s must be a known space: passing [Unknown] is an error rather than a silent
// pass-through, because "we never found out what this file was" is exactly the
// condition that used to be papered over with an unconditional sRGB decode.
//
// The conversion is per-pixel and order-independent, so a caller that wants
// parallelism can hand disjoint sub-slices to separate goroutines:
//
//	imaging.ParallelBands(len(src)/3, func(lo, hi int) {
//		_ = color.LinearizeRGB(dst[lo*3:hi*3], src[lo*3:hi*3], space)
//	})
func LinearizeRGB(dst, src []float32, s Space) error {
	if err := checkBuffers(dst, src); err != nil {
		return err
	}
	if !s.Valid() {
		return fmt.Errorf("color: cannot linearize from %s: %w", s, ErrUnknownSpace)
	}
	in := s.info()
	dec := in.tf.Decode
	if in.toWorking == Identity3 {
		for i := range src {
			dst[i] = dec(src[i])
		}
		return nil
	}
	m := in.toWorking
	for i := 0; i < len(src); i += 3 {
		r, g, b := dec(src[i]), dec(src[i+1]), dec(src[i+2])
		x, y, z := m.Apply(float64(r), float64(g), float64(b))
		dst[i], dst[i+1], dst[i+2] = float32(x), float32(y), float32(z)
	}
	return nil
}

// EncodeRGB is the inverse of [LinearizeRGB]: linear working-space RGB in src to
// encoded RGB in space s, written to dst. The same length and aliasing rules apply.
func EncodeRGB(dst, src []float32, s Space) error {
	if err := checkBuffers(dst, src); err != nil {
		return err
	}
	if !s.Valid() {
		return fmt.Errorf("color: cannot encode to %s: %w", s, ErrUnknownSpace)
	}
	in := s.info()
	enc := in.tf.Encode
	if in.fromWorking == Identity3 {
		for i := range src {
			dst[i] = enc(src[i])
		}
		return nil
	}
	m := in.fromWorking
	for i := 0; i < len(src); i += 3 {
		x, y, z := m.Apply(float64(src[i]), float64(src[i+1]), float64(src[i+2]))
		dst[i], dst[i+1], dst[i+2] = enc(float32(x)), enc(float32(y)), enc(float32(z))
	}
	return nil
}

func checkBuffers(dst, src []float32) error {
	if len(dst) != len(src) {
		return fmt.Errorf("%w: dst has %d values, src has %d", ErrBadBuffer, len(dst), len(src))
	}
	if len(src)%3 != 0 {
		return fmt.Errorf("%w: length %d is not a multiple of 3", ErrBadBuffer, len(src))
	}
	return nil
}
