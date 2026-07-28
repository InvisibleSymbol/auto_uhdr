# Refactor architecture — pluggable pipeline stages

This note records the architecture introduced by the refactor. The behaviour (the
validated HDR look) is unchanged and pinned by `hdrbuild.TestGoldenCurveV10`; this
is purely about structure and extensibility.

## The shape

The conversion is a six-stage pipeline. Each stage is a small interface with a
default implementation, composed by a `Converter`:

```
RawDecoder     LensCorrector       Registrar        BaseFixer        HDRRenderer        UltraHDREncoder
 (LibRaw)  →  (Sony embedded  →  (block-match  →  (clipped-      →  (RAW-driven,   →  (pure-Go gain map
               profile + warp)     + affine)        highlight        JPEG-gated        + JPEG_R container,
                                   [optional]       repair)          boost)             ICC + ISO 21496-1)
                                                    [optional]
```

- **RawDecoder** — `Decode(ctx, arwPath) (*Image, *RawMeta, error)`
- **LensCorrector** — `Correct(ctx, img, arwPath) (*Image, error)`
- **Registrar** — `Register(ctx, ref, mov *Image) (*Image, Registration, error)`
- **BaseFixer** — `FixBase(ctx, baseJPEG, sdrLinear, rawLinear) (BaseFix, error)`
- **HDRRenderer** — `Render(ctx, sdrLinear, rawLinear) (*Image, error)`
- **UltraHDREncoder** — `Encode(ctx, baseJPEG, sdrLinear, hdrLinear) (EncodeResult, error)`

Two of the six are optional, and a nil field is the only switch for them:
`New` leaves `Registrar` nil unless `Options.Register` and `BaseFixer` nil unless
`Options.BaseFix`, and `Converter.run` skips a nil stage rather than testing an
option again. A nil `Registrar` still reports the identity `Registration` (scale 1,
`Applied` false) so that "nothing was done" doesn't read as a collapsed image.

The `Converter` still owns the glue that is not itself a swap point: decoding the
base JPEG, identifying its colour space, linearizing it, moving the RAW onto the
base's primaries, and — *conditionally* — resizing the RAW to the JPEG grid. That
resize used to be unconditional. It is now guarded because on this project's inputs
it does nothing:

> Since the decoder started honouring the vendor inset crop, every one of this
> project's samples decodes to exactly the JPEG's 5472x3648, where this resize is a
> bit-exact identity: measured 0 of 59,885,568 float32 samples changed on all seven,
> at the cost of a 228 MiB allocation and a full bilinear pass. A raw that does not
> match still gets resampled.
> — `converter.go`, at the guard itself

59,885,568 is one frame's sample count (5472 × 3648 × 3), and the measurement is that
none of them moved, on each of the seven pairs. `internal/specmeasure` carries the same
guard and the same note, because a measurement that skipped it would not be measuring
the shipped pipeline.

Registration is no longer part of that glue. It was promoted to a stage under review
finding A2, on the grounds that it is the single most expensive thing the pipeline does
— 10.78 s of a 23.59 s conversion and 1931 MiB of 2927 MiB allocated, 46% of wall clock
— so anyone with a better estimator has the most to gain from being able to substitute
one. The order in `run` is deliberate: registration is fitted against the JPEG's
*encoded* pixels, so the base is linearized after it, not before.

The pipeline order is also a memory plan (review finding C2): each image's last use is
brought as early as it can go so the collector can drop it, which is why the base
JPEG's dimensions are read where they are and why `rawImg` dies at the resize.

## Why this shape

The goal was extensibility along the axes that actually vary:

- **Custom raw handling** for particular images or bodies → a new `RawDecoder`.
- **An alternative Ultra HDR generator** (a native encoder, or libultrahdr via cgo) →
  a new `UltraHDREncoder`. Making the encoder own both gain-map derivation and
  container assembly matches how such backends are actually packaged (libultrahdr does
  both), so swapping one in doesn't force our gain-map math on it.
- **A different tone-mapping** → a new `HDRRenderer`.
- **A better alignment** → a new `Registrar`, which is where the time is.

This is the Strategy pattern, not a repository/data-access layer — there is no
persistence to abstract; the pipeline is a stateless transform.

### Per-frame facts: the `Scene` seam

Some inputs to a stage are only knowable per frame — the raw's linearity limit (which
ranges 0.43024–0.48855 across the seven samples, so no constant is right), the base
JPEG's colour space. Routing those through `Options` would have made `Options` a
per-image struct. Instead `Converter.run` builds a `Scene{Raw, BaseSpace, BaseWidth,
BaseHeight, Log}` and offers it through optional interfaces — `SceneRegistrar`,
`SceneBaseFixer`, `SceneRenderer`, `SceneEncoder` — each with a single method
`ForScene(Scene)` returning a *copy* of the stage specialised for that frame. A stage
that doesn't care doesn't implement it and doesn't change.

Returning a copy rather than mutating the receiver is what keeps a `Converter` safe for
concurrent use, which review finding A11 measured: eight parallel conversions of the
same pair produce identical output and run clean under `-race`.

`StatsRenderer` follows the same optional-interface pattern for output rather than
input: `RenderWithStats` additionally reports what the build measured (the fitted
anchor, the peak boost actually applied), which is the difference between a ceiling
that bound and one that could not have.

## Colour management crosses the whole pipeline

The base's colour space is resolved once, in the `Converter`, and then everything
downstream is expressed in it (review finding S4). `resolveSpace` reconciles three
sources in a fixed order — an explicit `Options.SourceSpace`, then the file's own
evidence (`icc.IdentifyJPEG`: an embedded ICC profile, else EXIF `ColorSpace` /
`InteropIndex`), then a logged fallback to sRGB. The fallback is logged and reported in
`Result.BaseSpace` because "the file did not say and sRGB was assumed" is a decision the
output depends on, and it used to be made silently.

The resolved space then reaches the renderer through `Scene.BaseSpace` (the rendering
consequences are in [05-final-pipeline.md](05-final-pipeline.md)) and the encoder
through the same seam, where it decides what profile to attach.

## Boundaries and defaults

- Interfaces and the `Converter` live in the root package `arw2uhdr` (public API).
  Stage implementations live in `internal/*`; the root package adapts them.
- `New(Options)` wires the defaults from a flat, primitive/enum `Options` surface
  (no internal option structs leak into the public API). The exported constructors
  (`NewLibRawDecoder`, `NewEmbeddedLensCorrector`, `NewAffineRegistrar`,
  `NewHighlightBaseFixer`, `NewRawBoostRenderer`, `NewGoEncoder`) let a custom stage
  wrap and delegate to a default. Note the asymmetry for the two optional stages: the
  constructors always return a working stage, and it is `New` that declines to call
  them — so a caller who wants registration or a base fix on a hand-built `Converter`
  calls the constructor directly rather than setting an option. The default renderer
  builds `hdrbuild.ModeRawBoost`, matching the shipped `--hdr-mode raw` default;
  `NewHighlightRenderer` remains only as a deprecated alias for it, and never selected
  the `highlight` mode despite the name.
- `context.Context` is checked at every stage boundary. The LibRaw decode is a
  blocking C call and cannot be interrupted mid-flight, so cancellation is a
  between-stages guarantee, not a mid-stage one. `Convert` re-checks after the encode
  too, before it commits anything to disk: review finding A5 measured a
  10,642,129-byte output left behind by a conversion the caller had cancelled.
- Errors are wrapped in `StageError{Stage, Err}`; the CLI maps `Stage` to a stable
  exit code via `errors.As`. The two newer stages extend the same table rather than
  reusing a neighbour's code — `StageRegister` is 9, `StageBaseFix` is 10.

## What the encoder stage assembles

The encoder owns the container, so the two format decisions that grew out of the review
live behind that one interface rather than being spread through the pipeline.

**ISO 21496-1 alongside hdrgm (finding S2).** The output carries the ISO 21496-1 binary
gain-map metadata in an APP2 segment *in addition to* the hdrgm XMP, never instead of
it. This is not decoration: libultrahdr v1.4.0 cannot read the element-form (`rdf:Seq`)
XMP this tool writes for a three-channel map, and rejected every RGB map with "could not
find attribute hdrgm:GainMapMax" — the ISO block is what makes a multi-channel map
readable by the reference implementation at all, verified by `ultrahdr_app` recovering
all three channels to within 1e-4 stops. The flag is negative (`NoISO21496`) so that the
zero value writes it.

**A synthesized ICC profile for an untagged base (finding S3).** A base JPEG that already
carries a profile is left alone. One that doesn't gets tagged: sRGB when there is no
evidence at all — every reader already assumes sRGB, so this changes no rendering and
only stops the file being ambiguous — or a built profile describing the base's measured
space when the evidence names a non-sRGB one. `goEncoder.profileFor` ranks the three
sources the same way the pipeline does: the `Scene`'s resolved space, then the file's own
evidence, then what `Options` configured. The cost is +2598 bytes (a 2580-byte ICC v2
profile plus an 18-byte APP2 wrapper), 0.020–0.024% of the output, and it moves
identification from srgb/named to srgb/exact.

## The optional base fix

`BaseFixer` is the one stage that rewrites its own input. It reconstructs clipped
highlights *in the SDR base* from the RAW, so an SDR viewer sees detail where the camera
JPEG has a flat white patch (review finding P5). It is off by default because it breaks
this tool's founding promise — that the camera JPEG survives byte-for-byte — and because
the trade is real: on the seven samples 0.00–9.12% of the frame is permanently flat white
with 0.6–2.7 stops still recoverable from the RAW, but repairing it re-encodes the base
(11,205,128 → 5,193,645 bytes on one sample, dropping APP2/MPF segments) and perturbs
0.81–6.21% of never-clipped pixels by a mean 6.4–13.2 code values, at roughly a third
more wall clock (21.3 s → 29.9 s on DSC01063).

It also carries a hazard the interface shape is designed around. `FixBase` returns a
`BaseFix` holding *both* the new JPEG and the new linear image, and they must be carried
forward together: computing the gain map from the old `sdrLinear` while shipping the new
base applies the highlight correction twice, by exactly `BaseFixStats.ExtraGainStopsMax`
(0.47–0.67 stops on these samples), and nothing in the output file says it happened.
Returning one struct rather than two values is what makes the mistake hard to make.

## Adding a stage — worked example

```go
type doubleEncoder struct{ inner arw2uhdr.UltraHDREncoder } // e.g. also emit an AVIF sidecar

func (d doubleEncoder) Encode(ctx context.Context, base []byte, sdr, hdr *arw2uhdr.Image) (arw2uhdr.EncodeResult, error) {
    r, err := d.inner.Encode(ctx, base, sdr, hdr) // delegate to the default
    if err != nil {
        return r, err
    }
    // ... augment r.Data ...
    return r, nil
}

conv := arw2uhdr.New(opts)
conv.Encoder = doubleEncoder{inner: conv.Encoder}
```

This example used to be captioned "e.g. also emit ISO 21496-1". That case has since
moved into the default encoder (see above), which is the better outcome but leaves the
illustration describing shipped behaviour rather than an extension — so the caption now
names something still outside the tool. The mechanism is unchanged, and the original
choice of example was sound: a wrapping encoder really was how the dual write got
prototyped before it was promoted.

Testing follows the same seam: `arw2uhdr_test.go` drives the `Converter` with fake
decoder/corrector stages, so the orchestration is covered without LibRaw or a real
ARW.
