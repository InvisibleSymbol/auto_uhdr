# Changelog

All notable changes to this project are documented here. The format is loosely
based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

Nothing has been released yet, so every section below is unreleased. They are
kept apart because each records a distinct round of work — the refactor, then a
review of the refactor against its own claims, then a review of the fundamentals
underneath it — and merging them would lose which round found what. Newest
first.

## [Unreleased] — fundamentals review (refactor-2 branch)

A review of the fundamentals — format conformance, colour, the raw develop, the
public API, memory and the build — and the fixes it produced. Two things that
had been inline steps became real pipeline stages, and the figures quoted here
are from the commit bodies; unless stated otherwise they are measured over the
seven RX100M7 ARW + camera-JPEG sample pairs.

### Rendering
- `--strength` no longer cancels itself against the declared gain-map capacity.
  A conforming Ultra HDR renderer weights the map by
  `w = clamp((log2(D) − CapacityMin) / (CapacityMax − CapacityMin), 0, 1)`, so
  `CapacityMax` is a denominator rather than a description of the content. It was
  set from gains an upstream strength multiplier had already scaled, so below
  saturation the multiplier divided straight back out and the dial did nothing on
  any display. The declared capacity is now normalised back to its strength-1.0
  value. Measured at strengths 0.5/1/2/4 against display headrooms of 0.5/1/2/3
  stops, the dial was inert somewhere in 0.5..4.0 on 17 of 28 (scene, headroom)
  combinations before and 0 of 28 after; DSC01062 at 0.5 stops of headroom went
  from a flat 0.500 stops at every strength to 0.250/0.500/1.000/2.000. Output at
  the default `--strength 1.0` is bit-identical to before — 0 and any
  out-of-domain value mean "no normalisation" — verified by hash on DSC01062 and
  DSC01617.
- The tone-mapping anchor is a curve, not a scalar. `anchorGains` took one
  per-channel median of sdr/raw over luma 0.12..0.90, but the relationship is
  tone-dependent — the median sdrY/rawY runs 0.83 → 3.95 → 2.41 across DSC01220's
  range — so a scalar's residual grew toward the highlights, and by a different
  amount per channel: a colour cast on exactly the highlights raw mode exists to
  recover. The anchor is now fitted in 24 bins on a sqrt tone axis, smoothed, and
  resolved into a LUT the per-pixel path reads with one lerp. Pixel-weighted mean
  `|log2(predicted/actual)|` over unclipped pixels falls from 0.296–1.556 stops to
  0.016–0.086; DSC01885's top bin (codes 240–255) goes from a 0.563-stop
  per-channel spread to 0.063, and DSC01220's residual swing across the tone range
  from 2.15 stops to 0.16.
- `--strength` is one dimensionless multiplier on the total boost in all three
  modes. It had been stops of display boost in highlight mode and a multiplier in
  raw mode, so `--strength 0` produced 0.000 stops in one and up to 0.571 in the
  other, because the recovery splice ran unconditionally. The stop-valued
  magnitude moved to `Options.HighlightStops`, pinned to 1.0, so
  `--hdr-mode highlight --strength X` still reads as X stops at the plateau, and
  `--strength 0` now leaves every sample bit-for-bit untouched in all three modes.
  The correspondence is exact at strength 1 only: strength now multiplies the
  recovery splice as well as the display lift, which is the point of the change.
- `--max-boost` bounds what it names. It clamped only the RAW-derived component
  in raw mode and nothing at all in the other two, so `--raw-lift` and the display
  lift could carry the result past it; it now limits the total in every mode. At
  the shipped settings the boost tops out at 0.22–1.61 stops, so every ceiling
  above that was byte-identical and nothing said so — the gain map now reports
  MaxBoost, MeanBoost and ClampedFrac, and swept at `--strength 3` the dial is
  live across its whole range (DSC01062 goes from 12.7% to 5.8% of pixels clamped
  as the ceiling opens from 0.25 to 3.00 stops).
- `--base-fix` (default off) re-renders the SDR base's clipped highlights from the
  registered RAW. The camera JPEG is otherwise passed through byte-for-byte, so
  anything the camera clipped stays clipped in the layer an HDR viewer composites
  against as much as an SDR one: 0.00%–9.12% of a frame is permanently flat white
  that way while the RAW covering it still holds 0.6–2.7 stops of structure. On
  these samples a fully clipped region goes from a code spread of 0–1 values to
  12–35, and a standard deviation of 0.02–0.34 to 1.45–5.60. Channels that
  survived are kept exactly and the reconstruction is substituted only into
  clipped ones: replacing the whole pixel moved never-clipped pixels by up to 237
  code values, and the composite brings that to 17. The trade is real and
  reported per image — at the default knee 0.78, 0.81%–6.21% of never-clipped
  pixels move, by a mean of 6.4–13.2 code values — and the stage costs a
  re-encode: 21.29 s → 29.88 s and 20.07 s → 27.65 s on two real pairs, with the
  base JPEG dropping from 11205128 to 5193645 bytes and from 11030770 to 4509950,
  because Go's `image/jpeg` at quality 95 spends half what the camera's encoder
  spent on the same pixels. Hence opt-in.
- Registration is a pipeline stage. It was a hardcoded `register.Options{}` inline
  in `Convert` while accounting for 46% of wall clock (10.78 s of 23.59 s) and 66%
  of allocation. It is now a `Registrar` interface — swappable, tunable through
  `Options.RegisterTuning`, and present or absent according to `Options.Register`
  rather than a second source of truth — and the identity resize it used to run
  unconditionally is now conditional.

### Colour management
- The base image's colour space is identified and honoured. Every JPEG was
  linearized with the sRGB EOTF and mixed on BT.709 primaries whatever the file
  declared; for a Display P3 or Adobe RGB base that is not a uniform brightness
  shift but a per-channel divergence that tints highlights — p99 hue imbalance
  against a colour-managed path measures 1.35 stops for P3 and 1.86 for Adobe RGB.
  The base is now identified from its ICC profile, then EXIF, then sRGB, and
  linearised through the transfer function it actually declares, staying in its
  own primaries.
- New colour package: sRGB, linear sRGB, Display P3, Adobe RGB (1998) and BT.2020,
  each carrying primaries, white point and transfer pair, with RGB→XYZ matrices
  and luma weights constructed from chromaticities rather than tabulated, and
  Bradford chromatic adaptation for the D50 profile connection space. Display P3
  is DCI's primaries with sRGB's curve, not gamma 2.6, and Adobe RGB is a pure
  563/256 power law with no linear toe; both are pinned by tests because both are
  routinely got wrong. Verified against published matrices: Display P3 and BT.2020
  reproduce CSS Color 4 to 2.2e-16 and 3.3e-16, sRGB and Adobe RGB reproduce
  Lindbloom to 4.9e-8. Nothing clamps, so extended-range values survive every
  transfer function and every matrix intact.
- Luma weights come from the space rather than a hardcoded 0.2126/0.7152/0.0722.
  Those are BT.709's; Display P3 weights green at 0.6917 and BT.2020 at 0.6780.
  The shipped configuration does not move — 0 of 104,799,744 encoded bytes differ
  over the seven samples, with metadata identical to the last bit — while a
  single-channel map moves 6 of 34,933,248 bytes (0.00002%) by one code each,
  because the derived BT.709 weights match the old constants to four decimals and
  not beyond. Worst-case luminance shift over the unit cube is 7.8e-05, 0.02 of an
  8-bit code.
- ICC profiles are parsed, identified and built instead of assumed. `image/jpeg`
  discards APP2, so an embedded profile never reached the pipeline. The parser
  reads v2 and v4 headers, the tag directory and the tags this pipeline needs, is
  bounds-checked throughout and never panics on truncated or hostile input, and
  recovers device chromaticities by inverting the profile's own chad matrix rather
  than recomputing Bradford. Identification is measurement first and text second,
  reports `Unknown` when neither answers, and carries the evidence that produced
  the verdict. Validated externally: `exiftool -validate` reports OK on the built
  sRGB profile, its colorants and chad agree with littleCMS 2.18's own sRGB to all
  five decimals exiftool prints, and littleCMS builds a working transform from it
  that differs from its built-in sRGB by at most 1 code over a 6859-pixel sweep to
  Lab.
- The primary image is tagged sRGB. The Ultra HDR spec requires it to carry an ICC
  profile, and a Sony camera JPEG has none to inherit — it signals sRGB through
  EXIF `ColorSpace=1` / `InteropIndex` "R98", which no ICC-aware reader consults.
  A synthesised profile is attached only when the base carries nothing of its own,
  and it is re-derived from the base's own evidence first, so an untagged Adobe RGB
  file is not stamped sRGB. Cost: +2598 bytes, 0.020%–0.024% of the output.
- All seven sample captures declare sRGB and none carries an ICC profile, so this
  wiring is latent on every file the project itself converts and could have been
  wrong in either direction with the suite still green. Synthesized tagged bases
  cover it: reading a Display P3 base as sRGB moves peak boost from 0.0028 to
  0.0016 stops and Adobe RGB from 0.0046 to 0.0016, and the encoded bytes differ.

### Container and metadata
- ISO 21496-1 gain-map metadata is written alongside the hdrgm XMP. A per-channel
  gain map can only be spelled in hdrgm XMP as `rdf:Seq` elements and libultrahdr's
  XMP reader collects attributes only, so every RGB gain map this encoder produced
  was rejected by libultrahdr with "could not find attribute hdrgm:GainMapMax"
  while opening correctly in Chrome and on Android. The ISO block now goes into the
  gain map as an APP2 segment, with the 4-byte primary marker in the base image;
  libultrahdr v1.4.0 parses it in preference to the XMP, so one file is readable by
  both parser families. The XMP is unchanged and still written first, so nothing
  that reads it today is affected. Verified against libultrahdr's own
  `ultrahdr_app` on a real 20 MP conversion: without the segment it reports a parse
  error, with it, it reads back all three channels to within 1e-4 stops of what was
  encoded. `Options.NoISO21496` suppresses it; the zero value writes it.
- Reader compatibility is reported instead of assumed. `Verify` checked for
  gain-map metadata with a substring match, which cannot tell
  `hdrgm:GainMapMax="1.5"` from `<hdrgm:GainMapMax><rdf:Seq>` — and that
  distinction is the whole question, because the two spellings are read by disjoint
  sets of software. The packet is now parsed with `encoding/xml`, keyed on the
  namespace URI rather than a prefix, recording for each property whether it
  appeared as an attribute, as an element, or not at all. `VerifyReport` names the
  parser families that will accept the file and, when they will not all accept it,
  returns a warning the CLI prints verbatim: `convert` prints it unconditionally
  (measured at 2.6 ms against the 15.5 s conversion producing it), `verify` and
  `inspect` report it in one shared JSON shape, and `batch` checks one output per
  run — the lowest path among the successes, so a rerun reports the same file
  rather than whichever worker finished first. Warnings go to stderr, so `-json`
  leaves exactly one JSON value on stdout, and the report rides inside that JSON
  too. Cross-checked against `ultrahdr_app` over all four combinations of gain-map
  kind and ISO segment: only rgb-without-ISO fails, with exactly the error the
  warning predicts. `Verify` keeps its signature and its contract — structural
  validity only — and is now a thin wrapper over `VerifyReport`.
- `Options.ICCProfile` attaches caller-supplied profile bytes as ICC_PROFILE APP2
  segments per ICC.1 Annex B.4, chunked across as many segments as the 2-byte
  length field requires. A base that already carries a profile is left alone: its
  embedded profile describes the pixels that are actually there. Extraction
  reassembles chunks by their declared number rather than by the order they are met
  in, and reports a set with a gap, a duplicate or disagreeing totals as absent
  rather than handing back a truncated profile.

### Raw develop
- The decode is cropped to the vendor inset crop. A Sony ARW decodes to 5496x3672,
  but the camera only ever renders the 5472x3648 inset at (12,12), and that inset
  is exactly what the embedded JPEG covers; the pipeline was resizing the whole
  decoded frame onto the JPEG grid, stretching the 12 px border it should have
  discarded into the picture. Median patch residual against the camera JPEG with
  registration disabled: 8.12–11.49 px before, 0.08–0.31 px after. `ApplyInsetCrop`
  (default true) selects it, and `RawMeta.InsetCrop`, `InsetCropApplied` and
  `FullWidth`/`FullHeight` report it either way.
- `RawMeta.LinearLimit` reports where the develop stops being exactly linear.
  Highlight mode 2 is kept — it reconstructs clipped highlights best for gain-map
  work — but LibRaw's `blend_highlights()` rescales the chroma of every pixel with
  a channel above `min_c(65535 * pre_mul[c])`, so above that level the output is no
  longer the linear scene value. It measures 0.43024–0.48855 across the seven
  samples, so the compiled-in constant the renderer had been using was wrong for
  six of them; the value is now threaded per frame into the renderer, which drops
  those pixels from the anchor fit rather than mistaking a chroma reconstruction
  sitting +0.31 to +0.77 stops above true linear for a tone curve.

### CLI
- `--source-space`: the base JPEG's colour space, one of
  `unknown | srgb | linear-srgb | display-p3 | adobe-rgb | bt2020`, default
  `unknown`, which means read it from the file's ICC profile or EXIF. The accepted
  spellings are derived from `arw2uhdr.Spaces()` and `ColorSpace.String()` rather
  than written out, so there is no second vocabulary free to disagree with the
  type's own.
- `--base-fix`: the SDR base highlight repair described above. Positive sense,
  default off, and the help states what it costs.
- Exit codes 9 (registration) and 10 (base-highlight repair). Both stages run
  between lens (5) and render (6), where there is no free number, and 0 and 2–8
  were already a published scripting contract, so they took the next free values
  rather than renumbering what shipped. Numeric order is therefore no longer
  pipeline order. `batch`'s "keep the numerically lowest code" rule had been a
  proxy for "keep the earliest failing stage" that held only while the codes
  ascended with the pipeline — a write failure (8) would now be reported as
  earlier than a registration failure (9) — so batch sorts on an explicit stage
  rank instead. Both properties survive: the published values are unchanged, and
  batch still reports the first thing worth fixing.
- The option vocabulary has one home. Each enum flag had spelled its alternatives
  four times over (a switch, a literal default, the help string and the rejection
  message), nothing checked any of them against the library, and the stage mapping
  existed twice more — in the CLI and in a hand-maintained mirror under `tools/`,
  which had drifted far enough that four diagnostic tools spent months rendering
  a mode the product no longer shipped. All of it now reads one set of tables,
  shared by the CLI and the tools, with an equivalence test that runs the library's
  own stage constructors beside the mirror's on the same input and compares the
  results byte for byte. Verified byte-identical output and `-h` text against
  binaries built from the previous tree.
- Nine functions were exported from behind `internal/`, seven of them commands only
  `Dispatch` has any business calling. Those are unexported; what stays exported
  has a caller outside the package. `--gainmap`'s help now reads "rgb | single"
  rather than "single | rgb", because every list is default-first.

### Public API
- `Image` and `RawMeta` are defined types rather than aliases to internal ones, so
  `go doc` shows their fields and the `len(Pix) == W*H*3` invariant is written down
  along with the two other things every caller was assuming: samples are float32
  and deliberately unclamped, and an `Image` carries no colour space of its own.
  The invariant was real but unchecked, and a stage that violated it took the
  process down — five of seven malformed-stage trials panicked, three of them
  inside worker goroutines. There is now a checked constructor, `Validate`, an
  `image.Image` bridge in both directions, and validation at every stage boundary,
  so a custom stage returning a torn image gets a `StageError`. The accessors
  degrade instead of panicking: reads from an empty, nil or malformed image return
  black, and NaN sample coordinates are rejected.
- `Options.Validate` returns an `errors.Join` of one error per problem, each
  wrapping `ErrInvalidOptions`. Nothing checked `Options` and every knob had a
  downstream absorber — `HDRMode(99)` rendered highlight mode, `Demosaic(-1)`
  decoded AHD, a sub-1 `ScaleFactor` was raised to 1 — so each of those
  conversions succeeded and reported success while doing something other than what
  was asked. NaN was worse: it compares false against every bound, so it was not
  even clamped and propagated out as `hdrgm:GainMapMax="NaN"`. `New` keeps its
  signature and records the error; `Convert` returns it before reading any input,
  and a zero-value `Converter` returns a joined error instead of panicking.
- Cancellation is checked inside the long stages, not only on entry. One arriving
  during the encode was invisible: `Convert` wrote the file and returned a nil
  error, and the review measured a 10,642,129-byte Ultra HDR left behind by a
  conversion the caller had cancelled — which `--skip-existing` then treats as
  done. Output is also written atomically now, to a scratch file in the
  destination's own directory, fsynced and renamed into place, so a cancellation,
  an ENOSPC part-way through 13 MB or a kill cannot leave a partial JPEG where a
  reader expects a whole one.
- `ConvertStreams` for `io.Reader`/`io.Writer` callers; `Result.Render` and
  `EncodeResult.GainMap` carry statistics that were previously computed and
  discarded; the concurrency guarantee is documented.

### Build and packaging
- LibRaw is hidden behind `//go:build cgo`. `internal/raw` was the module's only
  cgo package, and because every Go file in it carried the LibRaw import,
  `CGO_ENABLED=0 go build ./...` failed with "build constraints exclude all Go
  files in internal/raw" and took the whole module down with it — including the
  packages that contain no cgo at all — and every cross-compile target failed for
  the same reason. The package is now split into an untagged file, a cgo file
  holding the develop verbatim, and a pure-Go stub returning `ErrNoCGO`. The
  exported surface is identical in both modes down to the parameter names, so a
  caller compiles and links unchanged for any GOOS/GOARCH and fails at the point of
  decoding with a message that names the cause. The ten pure-Go packages
  (imaging, color, icc, gainmap, hdrbuild, sonylens, ultrahdr, register, basefix,
  xmath) are usable from a pure-Go program; opts, cli and specmeasure import
  internal/raw and so reach the stub rather than avoiding it. No line of the
  implementation changed:
  the split was verified by diffing the original file's body against the
  concatenation of the two new ones.
- `make nocgo` enforces it and is wired into `make check`: a pure-Go build, vet,
  `go test ./... -count=1`, and windows/arm64 and darwin/arm64 cross-compiles.
  Nothing else stops one stray import from quietly poisoning the pure-Go packages
  again, and only the cross-compile actually fails when a cgo dependency creeps
  back in, which is how this broke the first time. The test run is part of the
  target because the file pinning the `ErrNoCGO` sentinel carries `//go:build
  !cgo` and so was never compiled by an ordinary `go test ./...`; it costs a
  measured 16 s for the whole tree, because without a decoder every real-data
  measurement skips.
- The CI workflow gained the same four commands — and an honest header. It spent
  most of this round under `ci/` rather than `.github/workflows/` for want of a
  `workflow` scope, and so described the intended gate rather than being it; once
  the pushing token gained that scope the file moved to `.github/workflows/ci.yml`
  and now runs. Everything committed before the move was gated by `make check` and
  developer discipline alone.

### Memory
- `batch -j` defaults to a derived count rather than the constant 2. The default is
  the largest job count whose predicted peak fits 80% of `MemAvailable` from
  `/proc/meminfo` (`MemFree` would understate by the whole page cache), capped by
  `runtime.NumCPU()`, since a job above the core count buys no throughput on a
  CPU-bound pipeline and still costs a full frame of RSS. Where memory cannot be
  read at all the answer is one job, stated as a guess. Peak RSS is affine in the
  job count, so the model is a fixed floor plus a per-job cost, fitted on 1- and
  2-job runs measured with `wait4(2)`'s `ru_maxrss` — the kernel's own high-water
  mark — over RX100M7 frames of 5472x3648 = 19.96 MP: 2364.7 MiB at `-j 1` and
  4538.8 MiB at `-j 2` under the stock GC, on a 2-core box with 8023 MiB and no
  swap.
- An explicit `-j` is warned about, never silently reduced. The warning names the
  predicted peak, the measured per-job cost, the floor, the machine's available
  memory and the count that would fit, and distinguishes "no headroom left" from
  "this will be OOM-killed". It is computed on `min(-j, len(pairs))` after the
  directory walk, because `-j 8` over a directory holding one pair used to announce
  a 9.3 GiB peak and a likely OOM kill for a run that peaks at roughly 1.4 GiB, and
  a back-pressure mechanism that cries wolf is one that gets ignored on the run
  that matters.
- A batch runs at `GOGC=10` for its duration, standing down entirely if `GOGC` or
  `GOMEMLIMIT` is set, since those are how a user says they are managing memory
  themselves. Profiling chose the mechanism rather than confirming it: over a
  two-pair run, 997 MiB of the 1910 MiB peak heap was uncollected garbage rather
  than live data, so a GC knob is the right instrument. Sweeping it at `-j 2` gives
  4538.8 MiB / 188.7 s at GOGC=100, 3446.3 / 160.1 at 40, 2853.2 / 152.3 at 20,
  2553.3 / 152.3 at 10 and 2393.2 / 153.6 at 5 — so GOGC=10 costs 43.7% less memory
  and 19.3% less CPU than stock, and 5 is past the knee. Collecting ten times as
  often being faster is not a paradox here: the heap is large pointer-free pixel
  buffers the collector never scans, so a cycle costs 0.5 ms, while the pages a
  tighter target never commits are pages the kernel never faults in and zeroes.
  System time alone falls from 40.2 s to 7.3 s. `scripts/batch.sh` exports the same
  setting unless the caller set it: a single convert on a 19.96 MP frame peaks at
  2199.5 MiB stock and 1141.0 MiB at GOGC=10, −48.1% for +1.1% CPU.
- `SetMemoryLimit` is not used. It does not measure worse (GOMEMLIMIT=2600MiB
  lands at 3225.0 MiB for 157.3 s, comparable to GOGC=40); it is rejected because
  it is an absolute byte budget while the quantity users care about is RSS, and the
  gap between them is the cgo allocation the Go runtime cannot see — the two
  GOMEMLIMIT runs overshot by 625.0 and 534.5 MiB. A ratio needs no such
  subtraction and is scale-free across machines and sensor sizes.
- Verified end to end at the derived default on all seven sample pairs: `-j 2`
  chosen, 7 ok / 0 failed, peak 2516.0 MiB against a predicted 2554 MiB — 1.5%
  over, on a run the model was not fitted to, and 44.6% below what the old
  hardcoded `-j 2` measured.

### Corrected
- The vignetting knot formula was wrong. Tag 0x7032 was read as a linear factor
  `1 + v·2^-14`, with a comment admitting the scale was a guess. darktable decodes
  the same tag as a transmission and divides by it; since the warp multiplies, the
  gain is the reciprocal, which collapses exactly to `2^(2^(v·2^-13) − 1)`.
  Verified against a literal transcription of darktable's expression on every
  0x7032 knot of all seven samples: worst relative difference 4.4e-16. At the
  corner the old reading understated the correction by 0.10–0.29 stops — for the
  largest knot in the samples (6994) it gave +0.513 stops where darktable gives
  +0.807. The direction had been right by luck rather than by construction, so
  gain(0) == 1, monotonicity and the sign are now pinned by tests.
- `--vignetting`'s help called the correction "experimental" and the README row
  called it "unvalidated". The project's own measurement disproves that: the
  implementation reproduces darktable's to 4.44e-16 relative error. What is
  actually wrong with turning it on is that the camera has already compensated the
  falloff before it writes the raw, so a decoded ARW and its own JPEG already agree
  radially — comparing equal-luminance pixels, which cancels the JPEG tone curve,
  `log2(jpegLinear/raw)` is flat to within 0.01–0.07 stops out to r=0.95 — and the
  correction therefore double-corrects, adding +0.43 to +0.81 stops at the corner.
  Both now say that instead. The option stays for callers whose base image is not
  the camera JPEG.
- The README, `docs/05-final-pipeline.md` and `scripts/batch.sh` all advertised
  ~1.5 GB per job at 20 MP and told the reader to scale `-j` accordingly. Under the
  GC those docs shipped with, a job's marginal peak measures 2174 MiB — read as
  GiB the claim understated by 41.5%, read as decimal GB by 52.0% — and it is what
  made `-j 4` sound like a reasonable thing to type on an 8 GB box. All three now
  quote ~1.1 GiB per job under the batch GC policy and name the measurement, so the
  next person to doubt the number knows what to re-run. The README also documented
  `-j`'s default as the constant 2; it now states the derivation and the parts of
  the contract a user can rely on. The throughput figures are left alone: they were
  measured on a different machine and nothing here says anything about them.
- The Sony lens profile's knot spacing and radius normalisation are recorded as
  measured optima rather than left as tribal knowledge. Re-measured on seven frames
  from 9 mm to 72 mm as the patch residual left after a best-fit affine, both are
  sharp: shifting the knots by a quarter step in either direction, or rescaling the
  normalised radius by 4%, costs an order of magnitude. This is worth writing down
  because darktable does it differently — it places Sony knots at `(i+0.5)/(nc−1)`,
  the worst variant measured here — and because darktable's own validator rejects
  RX100M7A files, so its spacing was never verified against this body.
- The decoder-equivalence test compared two decodes bitwise and failed on the only
  configuration that selects LibRaw's DHT interpolator. The mirror was fine: DHT is
  OpenMP-parallelised and is not bit-reproducible. Measured over six decodes with
  identical options, two of the five repeats disagreed with the first on 53 of
  59,885,568 samples (8.9e-7 of them) by at most 1.05e-3, the other three were
  bit-identical, and under `OMP_NUM_THREADS=1` all six agreed exactly. The
  comparison now tolerates 1e-4 of samples and 1e-2 of magnitude — 113x and 10x the
  measured noise — and, so that the tolerance stays defensible, measures the gap
  between two genuinely different decode paths on its own decodes and fails if it
  ever closes: AHD and DHT disagree on 96.7% of samples.

## [Unreleased] — self-review fixes

A review of the refactor against its own claims, and the fixes it produced. Most
of it is correctness and robustness in code the refactor had moved but not
re-examined: container parsing that only worked on files this project wrote,
NaN propagation, panics inside worker goroutines the caller cannot recover from,
and CLI paths that reported success while doing something else.

### Fixed
- The declared primary image ended at the end of the input rather than at its own
  EOI, so everything after it was folded in: re-encoding an existing Ultra HDR file
  swallowed the previously appended gain map, and any appended thumbnail or editor
  scratch data in a camera JPEG went the same way. The scan is now walked by the
  JPEG rules — stuffed `FF 00` bytes, restart markers, fill runs and the segments
  between the scans of a progressive file — and stops at the image's own EOI.
  Re-encoding a 2652-byte Ultra HDR file: 2652 bytes declared with two EOIs inside
  the primary region before, 1662 bytes ending `FF D9` after. A test was pinning
  the bug — it asserted only that the doubly-encoded file still passed `Verify`,
  which it did precisely because `Verify` accepts a primary that swallowed the
  previous map.
- The MPF index IFD is parsed instead of read from a hardcoded offset. The gain map
  was located by searching the whole file for `MPF\0`, assuming big-endian, reading
  the MP Entry at a fixed offset and ignoring `NumberOfImages` — which works on
  files this package wrote and misparses files it did not. The marker chain is now
  walked (stopping at SOS, so entropy-coded data is never searched) for the APP2
  segment whose payload begins `MPF\0`, and the endianness, TIFF magic, IFD offset,
  tag count, `NumberOfImages` and MP Entry are all read with every access
  bounds-checked. Measured on hostile fixtures: a little-endian file and one with
  five index tags now locate the map correctly, a decoy `MPF\0` in a COM segment or
  in entropy data is reported as a missing MPF APP2 rather than mistaken for one,
  and a truncated segment or `NumberOfImages=1` says so.
- An Exif APP1 that embeds an XMP packet in TIFF tag 0x02BC — what Adobe tools
  write — was classified as XMP by a whole-segment substring match and dropped
  wholesale, taking the camera's Exif with it. The namespace is now matched where
  the spec puts it, immediately after the 2-byte length field.
- One bad RAW sample could zero an entire gain map. A sample below −1e-4 makes the
  log2 numerator negative, `math.Log2` returns NaN, Go's `min`/`max` builtins
  propagate it (and so do the clamp helpers built on them), the max-tracking adopts
  it, and `uint8(NaN)` is 0. Measured on a 64x64 ramp with one −1e-3 sample: 0 of
  4096 non-zero bytes in the map against a control's 1024, and `hdrgm:GainMapMax`
  reading `NaN` — a structurally valid Ultra HDR file with no HDR in it, from one
  pixel. Non-positive and non-finite values now fold to 0 where the log is taken,
  and the gain map sanitizes at three further layers, so one bad sample costs one
  bad sample.
- `Reconstruct` upsampled with the resolution ratio while `Compute` box-downsamples
  with integer division; the two agree only while the dimension is a multiple of
  the scale factor. Over dimensions 1..64 and scale factors 1..16 the ratio mapping
  misaligned at least one coordinate in 20301 of 25600 cases. `Reconstruct` now
  inverts the binning exactly, and the scale factor is recorded on the gain map
  rather than re-derived, because deriving it as `ceil(H/gh)` picks a different
  value in 16186 of those cases.
- ARW parsing is bounded against hostile input. The IFD entry map was pre-sized
  from the count declared in the file, before the per-entry bounds check, and every
  sub-IFD listed by tag 0x014a was scanned, so four bytes of input bought one more
  sub-IFD and two bytes bought a 65535-entry map — a cheap CPU and allocator bomb
  in a file that arrives off a memory card or out of an email. Measured on a
  crafted 391 KB file with the caps reverted: 3m43.8s, 325.5 GB of cumulative
  allocation and 139.9 MB peak RSS, against 604 µs, 0.39 MB and 1.5 MB with them.
  The seven sample ARWs declare one sub-IFD and at most 35 entries in any IFD, so
  both caps have ample headroom, and a test asserts that against a real file.
- A panic inside a parallel worker ran on a goroutine the caller never sees, so no
  `recover()` upstream could catch it and the whole process died — a library
  defect, since this module is importable. Workers now recover, the first panic
  wins, and the re-panic carries the worker's own stack. Benchmarked as one
  deferred recover per band rather than per pixel: the paired difference is 0.26
  sigma on a 2-CPU box, i.e. below its noise floor.
- Degenerate inputs no longer panic: registration on a 1xN grid (an integer
  divide-by-zero) or on a zero-sized image, the lens warp against a profile
  advertising CA or vignetting with no knots (a SIGSEGV inside a parallel worker),
  and the renderer on mismatched sdr/raw dimensions, which panicked inside a worker
  one way round and returned a misaligned image with no error at all the other.
- Numeric CLI flags are range-validated instead of clamped silently downstream.
  `-gainmap-quality 5000` was clamped to 100, `-gainmap-scale 0` became 1 and
  `-threshold 9` produced an all-zero gain map — all three exiting 0 with a success
  line. Every bound is derived from what the code actually does with the value, and
  NaN and Inf are rejected explicitly, since `strconv.ParseFloat` accepts both and
  every comparison against NaN is false.
- `convert -skip-existing` validates its flags before short-circuiting, so a typo
  no longer survives precisely the batch-rerun scenario the flag exists for; `-h`
  on a subcommand exits 0 rather than 2, which is what the top-level usage block
  tells users to run; a mistyped subcommand exits 2 instead of being converted; and
  `inspect` uses the exit codes its contract promises.
- `batch` propagates the failing pair's own exit code instead of returning 7 for
  everything, so a missing JPEG and a full disk are no longer indistinguishable to
  a calling script. It also counts successes rather than subtracting failures —
  skipped and cancelled pairs were landing in the ok bucket, and an interrupted run
  exited 0 — and refuses `-o DIR` when two ARWs would be written to one output,
  which had produced two "OK" lines and one file on disk.
- An explicitly set flag that cannot take effect now warns on stderr:
  `--vignetting` with `--lens off`, `--neutralize` with `--gainmap single`, and the
  raw-mode dials outside `--hdr-mode raw` were all accepted in total silence.
  "Explicitly set" comes from `flag.Visit` rather than a comparison against the
  default, so `--chroma 0.3` is an explicit request that warns and an untouched
  `--chroma` is not.
- A valid ARW carrying no distortion data reported `embedded lens params
  unavailable: %!w(<nil>)`; it now returns a named sentinel with the make and
  model, and a genuine read failure wraps its cause so `errors.Is` works.
- `SRGBEncode` is the exact inverse of `SRGBDecode`: worst round-trip error
  1.19e-07 over [-8, 64].

### Added
- Gain-map truncation is measured and surfaced. `MaxBoostStops` caps a ratio while
  the renderer caps an absolute value, so wherever SDR < 1 the two disagree, the
  encoder clamps the affected samples to 255, and the highlight simply comes back
  dimmer than the HDR image asked for — with nothing saying so. The statistic is
  now computed in the existing per-band reduction and routed through the caller's
  logger. Measured on the seven scenes at the shipped defaults: nothing truncates
  at `--strength` 1.0 or 1.5; at 2.0 two scenes truncate 0.0002% and 0.0005% of
  samples, worst single sample 9.1% and 13.1% dimmer than requested; at 3.0 one
  scene truncates 0.2754% of samples with 0.3532% of gain-map bytes saturated and a
  worst sample 53.6% dim.
- Tests where there were none: the LibRaw decoder (which had no test file at all),
  the Ultra HDR round trip over a camera-shaped base and over a real 280 KB camera
  preview with 1.8 MB of raw data trailing it, three-channel gain maps end to end,
  the shipped default configuration as a set, the exit-code contract, and the pure
  helpers behind every diagnostic tool. Two ARW ground-truth tests — the only ones
  validating the parser against exiftool — had been hitting their skip on every run
  since they were written, because the sample path resolved one directory too deep.
  Two renderer tests could not fail for the reasons they claimed: zeroing the
  entire RAW input left all seven golden curve samples bit-identical, and the gate
  test asserted a floor that passes at strength 1, 2 and 4 alike.

### Changed
- `NewHighlightRenderer` is renamed `NewRawBoostRenderer` — it has returned the
  raw-boost rendition ever since that became the default, so the name pointed at
  the wrong one of the three strategies. The old name survives as a deprecated
  alias.
- Four diagnostic tools built their renditions from the renderer package's own
  defaults, which still meant highlight mode, and so showed a pipeline the product
  no longer runs. On DSC01617 the diagnostic gain map went from maxLog2
  `[1.951 1.951 2.346]` to `[0.921 0.558 0.730]`. They now render the shipped
  configuration, through a single tested mirror of the stage options.
- `showcase --gainmap-quality` reaches the encoder: before, q=1 and q=100 both
  wrote 139836 bytes; after, 133763 at q=1 and 151316 at q=100, with an unflagged
  run still writing the original 139836.

### Documentation
- README: the flags missing from the convert table, the real `--strength`,
  `--threshold` and `--ramp-width` semantics, that numeric flags are range-checked,
  that `batch` propagates per-pair exit codes, and where the ARW sample files must
  live — a green `make test` had not implied the ARW parser was exercised.
- `--strength`'s help text described "display boost in stops at the plateau", which
  was wrong twice: in the default raw mode it is a dimensionless multiplier on the
  measured RAW/JPEG ratio, and 0 means no boost rather than pure recovery.
- `docs/02-design.md` is marked a superseded phase-2 record, naming its concrete
  divergences, rather than reconciled with today's flags: `docs/` is framed
  throughout as a chronological record, and rewriting it would erase the reasoning
  it exists to preserve.
- `scripts/batch.sh` is called bash, because it is bash — `dash scripts/batch.sh`
  dies immediately on `set -o pipefail`. The bashisms are load-bearing, so the
  prose was corrected rather than the script rewritten.

## [Unreleased] — refactor branch

A ground-up refactor for maintainability and idiomatic, modern (Go 1.24) style,
plus a new default rendering and two correctness fixes to the highlight path.

### Rendering
- `--raw-lift` (raw mode, default 0): layers a neutral, luma-driven synthetic boost
  (in stops) on top of the RAW recovery. Unlike the recovery — which is zero wherever
  the JPEG wasn't clipped — this lifts unclipped mid-highlights too, riding the same
  JPEG-luma gate so `--threshold` still masks the shadows and reaches further down as
  it drops. Neutral (equal per channel), so it brightens without shifting colour.
- `--boost-curve` (raw mode, default 0): reshapes the RAW-derived recovery from
  linear toward logarithmic. The recovered gain is remapped by `log(1+b·t)/log(1+b)`
  over its `0..--max-boost` range, a concave curve that lifts partially-clipped
  mid-highlights up toward the recovery ceiling while the top compresses. Endpoints
  are fixed (no gain stays no gain; a fully-clipped pixel still reaches the ceiling),
  so it stays a faithful RAW recovery — just weighted toward the mid-highlights.
- New default `--hdr-mode raw`: a JPEG-gated, RAW-luminance-driven boost. The
  boost magnitude comes from how much brighter the RAW is than the JPEG (per
  channel), so bright surfaces lift by their real scene luminance and clipped
  regions reconstruct genuine RAW detail, while the JPEG luma gate masks shadows
  (no dark→bright glow, no RAW shadow noise). More faithful than the previous
  synthetic display boost, which remains as `--hdr-mode highlight` (still
  golden-tested). Defaults retuned accordingly (`--strength 1.0`, `--threshold
  0.5`, and `--gainmap-scale 1` — full-res, since raw mode carries real recovered
  detail in the map; raise it for smaller files).
- Gain map: per-channel colour is neutralized inside clipped highlights, so a
  blown white sky no longer picks up a colour cast in RGB gain maps while
  coloured, unclipped highlights keep their saturation. Opt-in via `--neutralize`
  (off by default; superseded for most cases by `--chroma`).
- `--chroma` (0..1, default 0.3): dials the RGB gain-map saturation in raw mode.
  Each channel's gain is `lerp(luminanceGain, perChannelGain, chroma)` — 0 is a
  neutral boost that keeps the JPEG's exact colour (and makes the RGB map ≡ the
  single-channel one), 1 is full per-channel recovery (rebuilds clipped colour
  but pulls mid-highlights toward the flatter RAW colour). ~0.3 adds real colour
  without a jarring mid-highlight transition.
- Default gain map is now `rgb` (was `single`), so the default `--chroma 0.3`
  actually takes effect; `--gainmap single` for a smaller luminance-only map.
- `--chroma-track`: ramps `--chroma` with JPEG brightness so per-channel colour
  recovery concentrates in the clipped highlights (where the JPEG lost colour)
  and stays neutral in the midtones (where the JPEG's colour is good) — `--chroma`
  becomes the peak reached at clipping. Fixes mid-highlight graying while still
  recovering full colour in blown areas.

### Fixed
- Portrait frames (EXIF 6/8) were misaligned: LibRaw auto-rotated the RAW to the
  shot's orientation while the JPEG stays sensor-native, so highlight recovery
  pasted rotated RAW content into the wrong place (e.g. a staircase in the sky).
  The RAW now decodes sensor-native (`user_flip=0`).

### Added
- Public library API at the module root: `arw2uhdr.Convert(ctx, in, opts)` with
  `Options`, `Result`, and typed stage errors (`errors.Is`-friendly). The CLI is
  now a thin client of this package.
- `context.Context` support: conversions can be cancelled at stage boundaries.
- Structured logging via `log/slog` (replaces the ad-hoc verbose printf).
- Redesigned subcommand CLI: `convert`, `verify`, `inspect`, `batch`, `version`.
  `inspect` folds in the former `arwmeta` debug tool; `batch` is a native
  worker-pool replacement for the shell script (the script remains for
  shell-orchestrated workflows; it needs bash and GNU find/xargs).
- `extract-gainmap`: pulls the appended gain-map image back out of an Ultra HDR
  file, to `<input>_gainmap.jpg` or `-o`. The map is stored in the base image's
  sensor orientation, so it is rotated to match the base's EXIF orientation and a
  portrait map comes out upright. Its values are log-encoded gains and render
  nearly black as-is; `--lift` gamma-brightens it (not colorimetric) and writes a
  PNG for eyeballing what the map actually covers.
- Optional vignetting correction (parsed from the ARW profile; default off). The
  scale factor it shipped with was a guess and was wrong, and the reason for the
  default was not the one recorded here; both are corrected under the
  fundamentals-review section above.
- Substantially expanded test suite (imaging, color, spline/warp, gainmap
  multichannel round-trip, Ultra HDR container offsets, stage-error mapping)
  plus benchmarks and a sample-gated end-to-end golden test.
- Project hygiene: CI workflow, `.golangci.yml`, `.editorconfig`, this changelog.
  The lint config is now actually enforced: `make lint` runs it, `make check`
  includes it, and CI gained a `golangci-lint` step. It had been configured but
  wired into neither, so it read as coverage that was not there.

### Changed
- Debug/dev commands moved from `cmd/` to `tools/`.
- Consolidated three separate box-blur implementations into one shared,
  parallelized routine in `internal/imaging`.
- Parallelized `gainmap.Compute`/`Reconstruct` and `hdrbuild.anchorGains`.
- Modernized throughout: `min`/`max` builtins, `for range N` loops,
  `slices`/`cmp`, generic clamp helpers; removed legacy workarounds.

### Fixed
- `gainmap`: local variable shadowing the `cap` builtin.
- Hardened the JPEG marker walker in the Ultra HDR writer against malformed
  segments.
