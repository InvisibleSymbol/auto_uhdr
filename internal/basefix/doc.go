// Package basefix reconstructs clipped highlights in the SDR base JPEG of an Ultra
// HDR file, using the RAW as the source of the detail the camera threw away.
//
// The camera JPEG is normally passed through byte-for-byte as the SDR base. Anything
// the camera clipped therefore stays clipped forever: the gain map can add luminance
// on top of a flat white region, but the region is still flat white to an SDR viewer,
// and it is still flat in the base layer an HDR viewer composites against. Measured on
// the project's seven samples, 0.00%-9.12% of the frame is permanently flat white that
// way (0.00%-11.88% has at least one channel pinned), while the RAW covering the same
// pixels still holds 0.6-2.7 stops of unclipped structure above the old white point —
// see [Stats.AvailableStopsP999].
//
// [Apply] takes the base JPEG, the linear SDR image derived from it, and the
// lens-corrected, registered linear RAW, and returns a new base JPEG in which those
// regions carry structure again, plus the new linear SDR image that goes with it.
// On the same samples that turns a fully-clipped region whose code spread is 0-1 values
// and whose standard deviation is 0.02-0.34 into one spanning 12-35 code values with a
// standard deviation of 1.45-5.60.
//
// # The gain map MUST be recomputed against the new SDR
//
// This is the one way to get this integration badly wrong, and it fails silently.
//
// A gain map encodes HDR/SDR. Changing the SDR base without recomputing the map leaves
// every stored gain describing a division by the *old*, brighter, clipped SDR. A player
// then multiplies the new, deliberately darker base by those stale gains and the
// highlight correction is applied twice: highlights blow past where the renderer
// intended, by exactly the amount [Stats.ExtraGainStopsMax] reports (0.47-0.67 stops on
// these samples). Nothing in the file says this happened.
//
//	res, err := basefix.Apply(baseJPEG, sdrLinear, rawLinear, o)
//	...
//	sdrLinear = res.SDRLinear // <- feed THIS to gainmap.Compute and to the encoder
//	baseJPEG  = res.JPEG      // <- and THIS as the base
//
// [Result.SDRLinear] is the linearisation of the pixels actually stored in
// [Result.JPEG] (before the JPEG codec's own quantisation), so passing it downstream is
// both correct and cheaper than decoding the new JPEG again. When
// [Options.Enabled] is false, Apply returns the caller's own inputs unchanged, so the
// two-line idiom above is safe to write unconditionally.
//
// # What the reconstruction does
//
// Reconstruction is local, not global, and every step is anchored to data that survives
// in the JPEG so the repair meets its surroundings.
//
//  1. Per-channel anchor gains scale the RAW onto the JPEG's midtones (median ratio over
//     a luma-gated sample; the median is the robustness story, since the two images
//     disagree wildly in the shadows and near white).
//  2. A low-resolution, per-channel field q measures the *remaining* ratio
//     sdr/(gain*raw) on unclipped channels only, weighted toward bright pixels. It
//     absorbs whatever the camera's tone curve, creative style and DRO did on the run-up
//     to clipping, locally. Holes — the clipped regions themselves — are filled from
//     their own boundaries by a push-pull pyramid, so q inside a blown-out sky is an
//     extrapolation of the ratio measured around its edge, obtained at a cost that does
//     not grow with the size of the hole.
//  3. The candidate reconstruction is q*gain*raw, per channel — but it is not what gets
//     stored. See "the composite" below.
//  4. The composite runs above 1.0 — that is the point — so a shoulder compresses it back
//     into [0,1]. See "the shoulder" below.
//  5. The result is blended over the original with a weight driven by a smoothed,
//     low-resolution headroom field, and pixels below [Options.Knee] in a neighbourhood
//     with no headroom are copied through untouched rather than recomputed.
//
// # The composite: keep what was measured, replace only what was pinned
//
// The single most important decision in this package, and the one an obvious
// implementation gets wrong. A pixel with one or two channels at 255 still carries real,
// measured, correctly-exposed data in the channels that survived. That data is better
// than any reconstruction of it, so it is kept exactly; the reconstruction is substituted
// only into the channels that are actually clipped, and even there only as
// max(reconstructed, original), so a bad reconstruction cannot punch a dark hole in a
// highlight.
//
// Replacing the whole pixel instead — which is what an earlier version of this code did —
// moved never-clipped pixels by up to 237 code values on these samples, because at
// high-contrast edges the RAW and the JPEG disagree about which side of the edge a pixel
// is on. The composite brought that to 17. It is also what makes the seam correct by
// construction: q is fitted on the unclipped channels of the same neighbourhood, so at a
// region's boundary the reconstructed channel arrives at very nearly the value the JPEG
// already shows.
//
// Partially-clipped pixels — one or two channels at 255 — outnumber fully-clipped ones on
// most frames (2.75% against 9.12% on the worst sample, but 3.79% against 1.53% on
// another) and are the case that punishes naive implementations. Reconstructing each
// channel independently, or compressing the channels independently, changes the R:G:B
// ratio and paints magenta or cyan fringes around every highlight. Here the shoulder is
// applied to the pixel's *level* — its largest channel — and all three linear channels are
// rescaled by one common factor, so linear-RGB ratios are preserved exactly through the
// compression.
//
// # The shoulder
//
// The curve is an extended Reinhard: with u = (e-knee)/(1-knee) and p = (top-knee)/(1-knee),
//
//	g(u) = u(1 + u/p²) / (1 + u),  f(e) = knee + (1-knee)·min(g(u), 1)
//
// It is exactly the identity below the knee, meets it with slope 1, reaches 1.0 at top,
// is strictly increasing throughout, and degenerates to the identity when p = 1.
//
// The non-zero slope at top is not a nicety. The obvious alternative — a power curve
// 1-(1-x)^p, which also joins with slope 1 and also reaches 1 at top — has zero slope
// there, so it crushes the top of its own range: measured, it left 58% of the
// fully-clipped pixels of one sample and 99% of another still at code 255. It recovered
// the transition and flattened the core, which is the opposite of the goal. On a
// representative curve this one gives the upper half of the recovered range 13.6 code
// values where the power curve gives 3.1.
//
// top is local: min(headroom field at this pixel, a global quantile cap). A pixel's curve
// is therefore sized to the highlight it is in, not to the brightest thing in the frame.
// The headroom field must be low-frequency for this to work — a per-pixel gate produces a
// bright rim around every blown region — so it is built at 1/8 resolution as a field of
// maxima, then smoothed.
//
// That smoothing hides a trap worth stating explicitly, because it silently reintroduces
// the exact artifact the curve exists to remove: blurring a field of maxima *lowers* it. A
// small bright blob is averaged with its dark neighbours, the field reports less headroom
// than the blob has, and the blob's own pixels then sit above their own curve's top and
// clamp flat. The field is therefore dilated by at least the blur's support before being
// blurred, which makes the smoothed field an upper envelope. Getting this wrong cost one
// sample 99% of its recovery.
//
// # The trade, stated plainly
//
// Structure above the old clipping point can only be shown by moving the clipping point
// down. There is no version of this that is free. [Options.Knee] is that dial: code
// values below it are untouched, code values between it and 255 are compressed to make
// room. Lower knee, more recovered detail, duller highlights. Measured on one sample,
// sweeping the knee from 0.92 to 0.60 takes the recovered code range from 22 to 52 and
// the fraction of never-clipped pixels touched from 1.5% to 4.8%, with the mean movement
// of those pixels going from 4.8 to 20.9 code values. The default 0.78 sits at the elbow:
// below it the damage keeps growing and the recovery does not.
//
// [Stats] reports both sides — [Stats.UnclippedChangedFrac] and [Stats.UnclippedMeanAbs]
// for the cost, [Stats.RepairedCodeRange] against [Stats.RepairedCodeRangeBefore] for the
// gain — so the trade can be judged per image rather than assumed. At the default,
// 0.81%-6.21% of never-clipped pixels move at all, by a mean of 6.4-13.2 code values and
// a maximum of 22-27.
//
// The cost falls on SDR viewers only. An HDR viewer sees base*gain, and the gain map
// recomputed from [Result.SDRLinear] absorbs the darkening exactly, so the HDR rendition
// is unchanged apart from needing [Stats.ExtraGainStopsMax] more headroom.
//
// # When there is nothing to recover
//
// A frame whose RAW is clipped in the same places as its JPEG has nothing to give back,
// and no amount of tuning changes that. [Stats.AvailableStopsSpread] separates that case
// from a tuning failure: near zero means the RAW was clipped there too, and demanding
// recovery would be demanding an invention. One of the seven samples is exactly this case
// — 81% of its clipped pixels sit above the RAW's own linear limit and 45% come back still
// at 255 ([Stats.ReclippedFrac]) — while the others reclip 0.0%-26.1%.
//
// # RAW linearity above LinearLimit
//
// LibRaw's blend_highlights() (highlight mode 2) stops being strictly linear above
// raw.Meta.LinearLimit, which on these samples is 0.43-0.49 of full scale — and that is
// exactly the region being reconstructed from. Pass that limit as
// [Options.RawLinearLimit] and [Stats.AboveRawLinearLimitFrac] reports how much of the
// repair stands on it; measured, 45%-97% of clipped pixels do. The consequence is bounded
// rather than eliminated: blend_highlights preserves R+G+B and only rescales chroma, so it
// stays monotone in level, and the shoulder compresses its top end anyway. Relative
// structure inside a highlight is trustworthy; the absolute level of the brightest
// recovered pixels is not, to within roughly half a stop.
//
// # Re-encoding
//
// Re-encoding is not free either, and its cost is separable from the reconstruction's:
// [ReencodeOnly] runs the same codec path over untouched pixels so a caller can measure
// what the codec costs on its own. Go's image/jpeg is 4:2:0 with its own quantisation
// tables and no way to match Sony's, so a round trip moves pixels even when the
// reconstruction does nothing.
//
// Measured on one sample at quality 95, the codec on its own moves 57.30% of all channels
// by a mean of 1.55 code values (RMS 1.45), with a worst case of 43 code values on a
// chroma edge in the shadows, and takes the file from 10.6 MB to 4.2 MB. The
// reconstruction on top of that moves a further 9.83% of channels, by a mean of 12.51 —
// i.e. the codec touches almost everything a little, and the reconstruction touches a
// little a lot. The file-size drop is the codec's doing, not the repair's.
//
// Metadata is carried across: every APP and COM segment of the source is copied onto the
// new file, EXIF included (about 100 KB on these files, byte-identical across the
// round trip). The MPF APP2 segment is the exception — it holds absolute byte offsets into
// the old file, and both the offsets and the preview image they point at are invalidated
// by any re-encode. It is dropped and named in [Result.DroppedSegments]. The Ultra HDR
// encoder downstream discards the base's MPF and writes its own regardless, so this costs
// nothing that survived to the output file.
package basefix
