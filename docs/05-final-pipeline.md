# Final pipeline notes — the HDR curve, and what we learned getting there

*Phase 3 wrap-up. Records the settled HDR-derivation design and the artifact→fix history, so the
reasoning isn't lost. All findings validated on-device (RX100M7 files, HDR phone display).*

## The settled design (v10, amended)

Per-pixel, with `Y` = SDR (JPEG) luma, linearized. This is `hdrbuild.ModeHighlight` — still
`hdrbuild.DefaultOptions()` and still what `TestGoldenCurveV10` pins, though the shipped CLI
default has since moved to `--hdr-mode raw`, whose gate is the same shape driven by the RAW's
own gain rather than by a splice.

1. **Content**: `content = sdr` everywhere, except a clip-gated splice
   `content = mix(sdr, max(sdr, k(Y)·raw), smoothstep(0.90, 0.97, Y))` — RAW detail replaces JPEG
   content **only where the JPEG is clipped** and has nothing to lose.
2. **Boost**: the recovery and the display lift are now added *in the log domain* and scaled
   together, `stops = Strength · (log2((content+ε)/(sdr+ε)) + HighlightStops · smoothstep(T, T+W, Y))`
   — still **monotonic** in luma, still ramping from threshold `T` over fixed width `W`
   (default 0.35) to a plateau. `ε = 1e-4`; the inner `log2` is itself clamped to
   `[0, max-boost]`.
3. **Ceiling**: `hdr = softShoulder(sdr · 2^min(stops, max-boost))` — log-domain tanh shoulder
   below `max-boost` (knee at `max-boost − 0.7`), compressing instead of clipping.

Gain map = `log2((hdr+ε)/(sdr+ε))` per hdrgm math, single or per-channel.

Three parts of that changed after v10 shipped, each for a measured reason.

### `k` became `k(Y)` — the anchor is tone-dependent (finding R4)

`k` used to be one number per channel: the median of `sdr/raw` over the luma window 0.12–0.90.
That assumed the RAW and the JPEG differ by a constant scale, which is false — the camera's tone
curve is a curve, so the ratio the median measures in the midtones is not the ratio that holds
where the splice actually fires, up at the clip point. On DSC01220 the residual swung 2.15 stops
across the tone range; the single number was right in the middle and wrong at both ends. On
DSC01885 the measured ratio ran 0.83 → 3.95 → 2.41 from shadows to highlights.

`k(Y)` is that same ratio fitted *as a function of tone*: binned medians of `log2(sdr/raw)` over
24 bins on a `sqrt(Y)` axis (monotone, spreads a photographic range about as evenly as the OETF
at one instruction instead of a `pow`), smoothed, resolved to a 1024-entry LUT and interpolated
at each pixel's own SDR luma. Bins with under 200 samples are not trusted; if the fit as a whole
fails there is still the old scalar median, kept verbatim as the fallback so the degraded case is
exactly the old behaviour.

What it bought, as mean |log2(predicted/actual)| per sample across the seven captures:
0.296→0.016, 0.622→0.025, 0.515→0.045, 1.381→0.056, 1.514→0.069, 1.556→0.086, 0.537→0.022 stops.
DSC01220's 2.15-stop residual swing collapsed to 0.16. DSC01885's top-bin spread between channels
— which is visible colour error in a recovered highlight, not just a fit statistic — went from
0.563 to 0.063 stops, 8.9× less.

### `Strength` scales the total, and the magnitude moved to `HighlightStops` (finding A9)

The old `boost = 2^(Strength · smoothstep(...))` multiplied only the display lift. The recovery
splice ran unconditionally beside it, so the two knobs meant different things in different modes:
measured at `Strength 0`, `ModeRawBoost` gave 0.000 stops everywhere while `ModeHighlight` still
gave up to 0.571 stops on the same seven samples. `Strength` is now a dimensionless multiplier on
the *total* log2 boost, recovery included, and it reads 0.000 in both modes. The stop-valued
magnitude it used to carry lives in `HighlightStops`, so the pair (`Strength 1`,
`HighlightStops 1.5`) reproduces the old `Strength 1.5` exactly — and `--strength 2` in highlight
mode is now 3 stops, which is the point of the knob meaning one thing.

`max-boost` now bounds that total rather than only the shoulder (findings R3/P2). It had been
possible to raise the ceiling and change nothing at all: the shipped boost tops out at 0.22–1.61
stops on these captures, so every setting above that was byte-identical output and a silent knob.
The rejected alternative was to widen the gate instead so the ceiling could bind — measured at
`Threshold 0.00`, and rejected because pushing boost into the midtones is the artifact class this
whole document is about.

The ramp top is also no longer clamped: it was `smoothstep(T, min(T+W, 1), Y)` and is now
`smoothstep(T, T+W, Y)`. `min` looked like defensive hygiene and was a bug — at `Threshold ≥ 1.0`
it collapsed the smoothstep to a step at the threshold and delivered *full* boost to pure white,
the opposite of what a threshold above the signal range should do.

Cost of the two changes to the golden curve, which was regenerated deliberately as v11: `logEps`
in the log ratio is worth 4e-5 relative (at x=232, 5.308692 → 5.308450), and the total-vs-shoulder
ceiling moves x=253 from 7.200730 to 7.126116, where 1.537 stops of recovery plus 1.5 of lift is
3.037 and now clips to 3.0 — 0.015 stops of final value.

### Everything is measured in the base's own primaries (finding S4)

`Y` above is not a fixed BT.709 dot product any more. The base JPEG's colour space is resolved
once per conversion and reaches the renderer through `Scene.BaseSpace`; the luma weights, the
linearization of the base, and the anchor fit all follow it, and the RAW — which arrives on
BT.709 primaries — is moved onto the base's before any of the three treats them as commensurable.
For an sRGB base the matrix is exactly the identity, so all seven samples stay byte-identical;
this is entirely about the non-sRGB case, where the old fixed weights were wrong by 0.088 (Adobe
RGB), 0.050 (BT.2020) and 0.023 (Display P3) in the luma coefficients. Rendered, that was a mean
error of 0.132 stops on P3 (p99 1.156, max 3.13) and 0.153 on Adobe RGB (p99 1.651, max 4.04),
with hue shifts up to p99 1.347 and 1.863 — a gate opening at the wrong luma and an anchor fitted
against the wrong tone. Afterwards the peak-boost error is 0.0016 stops in both.

The mechanism (`Options.SourceSpace`, `resolveSpace`, the `Scene` seam) is in
[06-refactor-architecture.md](06-refactor-architecture.md); only the rendering consequence
belongs here.

### One thing upstream can change the `sdr` in every formula above (finding P5)

The optional `BaseFixer` stage repairs clipped highlights in the SDR base itself, before the
render. It is off by default, and this document's arithmetic is written for the default. When it
is on, note that `sdr` here means the *repaired* base and the gain map must be computed from it:
using the old linear base with the new JPEG applies the same highlight correction twice, by
0.47–0.67 stops on these samples, invisibly. What it repairs is real — 0.00–9.12% of a frame
permanently flat white, with 0.6–2.7 stops still sitting in the RAW — and the trade (a re-encoded
base, 0.81–6.21% of never-clipped pixels moved by a mean 6.4–13.2 code values, a third more wall
clock) is why it is opt-in. The stage itself is documented in
[06-refactor-architecture.md](06-refactor-architecture.md).

## Artifact history (each found by the user on a real HDR display)

| symptom | root cause | fix |
|---|---|---|
| gain map offset growing toward corners | naive resize between LibRaw grid (5496×3672) and JPEG grid (5472×3648) applied anisotropic scale | registration stage: block-match + robust affine fit (15 px → <1 px) |
| punchy settings clip highlight detail | boost stacked on recovery and hit a hard `min()` ceiling | soft log-domain shoulder |
| gray outline around everything bright | the "taper" (boost fading to zero before the recovery zone) carved a gain valley into every bright-object gradient | **remove the taper**; keep boost monotonic — the shoulder alone handles the ceiling |
| cyan/stained mottling on bright signs | recovery gate at luma 0.45 blended partially-clipped RAW (hue-stained demosaic) into areas where the JPEG was valid | clip-gate the recovery (0.90→0.97): RAW only replaces clipped data |
| threshold dial looked inert | ramp spanned threshold→white, so lowering it stretched the ramp thinner instead of moving boost into midtones | fixed-width ramp (threshold → threshold+0.35) |
| max-boost dial looked inert | it capped only the shoulder, and the shipped boost (0.22–1.61 stops) never reached it | cap the total log2 boost, before the shoulder |
| recovered highlights shifted hue on some scenes | one median anchor per channel, fitted in the midtones, applied at the clip point | fit the anchor against tone: `k(Y)` |

Dead ends worth remembering: gain-map blurring (kills real detail with the ringing), SDR-guided
filtering of recovery gain (helps mottling but softens legit detail — kept as expert knob,
default off), `highlight=0` decode (clean but discards partial-channel recovery), reliability
masks keyed on clip ceiling (blend-mode decode hides clipping below the ceiling), widening the
boost gate so `max-boost` would bind (works, but puts boost in the midtones — see above).

Misdiagnosis to not repeat: the KOMIYAKI sign's outlined lettering was real content, not
sharpening halos — that wrong call led to the luma-0.45 recovery gate and its mottling.

## Performance

Parallelized (warp, resize, register-apply, linearize, hdr-build, gain-map loops) across cores:
**~10 s per 20 MP image** (from ~60–90 s single-threaded). Batch: 7 pairs in 62 s at `-j 2`
(memory-bound: ~1.1 GiB/job peak at 19.96 MP, `wait4` `ru_maxrss`; `-j`'s default is derived from
`MemAvailable` and `NumCPU`, not a constant).

## Verified end-to-end (all 7 sample pairs)

Structure (MPF 2-image + GContainer + hdrgm + an ISO 21496-1 metadata segment,
exiftool-independent), `--verify` self-check, EXIF orientation preserved on portrait shots
(pipeline is stored-pixel-space; gain-map/SDR phase shift (0,0) on orientation-6 and -8 files),
on-device HDR rendering confirmed by the user through v10.
