# arw2uhdr

Convert Sony **ARW + JPEG** pairs into **Ultra HDR** (JPEG_R) images. The camera JPEG stays
byte-for-byte as the SDR base, the RAW drives highlight recovery, and a gain map makes highlights
pop on HDR displays — while SDR screens still show the original JPEG, unchanged.

Built for and validated on the Sony RX100M7, and designed to extend to other Sony bodies.

![arw2uhdr showcase](docs/showcase.jpg)

*Seven frames through the pipeline, one per column. Top to bottom: the camera JPEG, the gain map,
the Ultra HDR result, and an SDR preview of it for non-HDR screens. The figure is itself a single
Ultra HDR JPEG — see [`tools/showcase`](tools/showcase).*

## How it works

The conversion runs as six stages:

1. **RAW decode** — LibRaw (cgo) to scene-linear, decoded sensor-native so it stays aligned with
   the stored JPEG's orientation.
2. **Lens correction** — applies Sony's embedded distortion/CA profile, parsed from the ARW in pure
   Go.
3. **Registration** — fits the residual scale and translation between the corrected RAW and the
   camera JPEG's own grid and resamples onto it, so the two align pixel-for-pixel. It is the most
   expensive step in a conversion; `--no-register` skips it.
4. **Base repair** — off by default: the camera JPEG is passed through byte-for-byte, which is this
   tool's premise. `--base-fix` instead rebuilds its clipped highlights from the RAW, at the cost
   the flag table names.
5. **HDR rendition** — the default `raw` mode takes the boost from how much brighter the RAW is than
   the JPEG, gated by JPEG luma so highlights lift while shadows stay put. `highlight` (synthetic
   boost) and `develop` modes are also available.
6. **Gain map + container** — builds a single- or per-channel gain map with the Adobe/Google `hdrgm`
   math, writes an ISO 21496-1 metadata segment beside the XMP, and assembles the JPEG_R container,
   all in pure Go.

Each stage is a Go interface with a default implementation, so any can be swapped — see
[Extending](#extending-the-pipeline). Registration and base repair are optional: a nil stage means
that step does not happen, and it is the only switch for it.

## Build

Requires Go ≥ 1.24 and LibRaw headers (`apt install libraw-dev` / `brew install libraw`).

```
make            # builds bin/arw2uhdr
make tools      # builds the dev/debug tools under tools/
make test       # unit tests (two ARW-parser tests need sample files — see below)
make lint       # golangci-lint run ./... (config in .golangci.yml; needs golangci-lint v2)
make nocgo      # CGO_ENABLED=0 build, vet and test, plus cross-compiles to windows/arm64 and darwin/arm64
make check      # gofmt + vet + lint + nocgo + test
```

Only `internal/raw` needs LibRaw; it sits behind `//go:build cgo` with a stub that reports
`raw.ErrNoCGO`, so the rest of the tree stays usable from a pure-Go program. `make nocgo` is what
proves that: the cross-compiles are what actually fail when a cgo dependency creeps back in, and its
test run is the only thing that ever compiles the stub's own `//go:build !cgo` tests, which the
ordinary `go test ./...` skips.

Everything runs without sample files except two `internal/sonylens` tests,
`TestReadARW_DSC01617` and `TestReadARW_Orientation`, which check the ARW metadata parser against
real camera files. They look for a `samples/` directory **beside the repository** — `../samples`
relative to the repo root — holding `DSC01617.ARW`, `DSC01063.ARW`, `DSC01885.ARW` and
`DSC02028.ARW`. Put the files anywhere else and those two tests skip, silently and successfully, so
`make test` staying green is not by itself evidence that the parser was exercised.

## Usage

```
arw2uhdr convert [flags] <input.arw> [input.jpg]      convert a pair (default command)
arw2uhdr batch   [flags] <dir|file>...                convert every paired ARW under paths
arw2uhdr verify  <file.jpg>                           check Ultra HDR structure and reader compatibility
arw2uhdr inspect <file.arw|file.jpg>                  lens profile of an ARW, gain-map report of a JPEG
arw2uhdr extract-gainmap [-o out] [-lift] <file.jpg>  write out the embedded gain map
arw2uhdr version
```

`convert` is the default command, so `arw2uhdr photo.arw` works too; the JPEG is inferred from the
ARW basename if omitted.

```
arw2uhdr convert photo.ARW                    # pairs with photo.JPG automatically
arw2uhdr convert --gainmap rgb photo.ARW      # per-channel gain map (coloured lights stay saturated)
arw2uhdr convert --strength 1.5 photo.ARW     # push the RAW-driven lift harder
arw2uhdr convert --gainmap-scale 4 photo.ARW  # coarser gain map, smaller file
arw2uhdr convert --verify --json photo.ARW    # machine-readable result + structural self-check
arw2uhdr batch -o out/ ~/Photos               # parallel batch, -j sized from free RAM
arw2uhdr extract-gainmap --lift photo_uhdr.jpg  # pull out the gain map, brightened to view
```

`extract-gainmap` writes the embedded gain-map image to `<input>_gainmap.jpg` (or `-o`), rotated to
match the base's EXIF orientation so a portrait map comes out upright. The raw gain map is near-black
(its values are log-encoded gains); pass `--lift` to gamma-brighten it into a viewable `.png`.

Key `convert` / `batch` flags:

| flag | default | meaning |
|---|---|---|
| `--hdr-mode` | raw | `raw` (RAW-driven, JPEG-gated), `highlight` (synthetic boost), or `develop` |
| `--strength` | 1.0 | one dimensionless multiplier, the same unit in every mode: `hdr = sdr · 2^(strength · stops)`, where `stops` is what the mode derived for that pixel — the measured RAW/JPEG ratio in `raw`, the gated display boost in `highlight`, the developed RAW's own headroom in `develop`. 1.0 is exactly what the mode says, 2.0 doubles the log-domain distance from the SDR, `0` is no boost in *every* mode, and negatives are rejected rather than floored. The declared gain-map capacity is normalised by it, so the dial scales what a display renders instead of dividing out against a conforming renderer's own weight |
| `--threshold` | 0.5 | JPEG-luma where the boost ramp begins (lower reaches more of the image). At `1.0` nothing is boosted, including pure white; higher values are rejected |
| `--ramp-width` | 0.35 | luma span over which the boost reaches full strength. `0` is a hard step at `--threshold`, not an error |
| `--max-boost` | 3.0 | total-boost ceiling in stops (soft shoulder) |
| `--chroma` | 0.3 | RGB gain saturation, 0..1 (0 = neutral, 1 = full per-channel colour) |
| `--chroma-track` | off | ramp `--chroma` with JPEG brightness (neutral midtones, full colour in highlights) |
| `--boost-curve` | 0 | raw mode: log-shape the boost, lifting recovered mid-highlights toward the ceiling (0 = linear) |
| `--raw-lift` | 0 | raw mode: synthetic luma lift (stops) on top of recovery, brightens unclipped mid-highlights (gated by `--threshold`) |
| `--gainmap` | rgb | `rgb` (per-channel colour) or `single` (luminance) |
| `--gainmap-scale` | 1 | gain-map downsample factor per dimension (raise for smaller files) |
| `--gainmap-quality` | 90 | gain-map JPEG quality, 1..100 |
| `--neutralize` | off | neutralize per-channel colour inside clipped highlights (RGB gain map) |
| `--demosaic` | ahd | LibRaw algorithm: `ahd`, `dcb`, `dht`, `vng`, `ppg`, or `linear` |
| `--lens` | distortion+ca | `distortion+ca`, `distortion`, or `off` |
| `--vignetting` | off | apply Sony's radial vignetting profile to the raw. The correction is right — it reproduces darktable's to 4.44e-16 — but the camera JPEG has already had it applied, so this double-corrects by a further +0.43 to +0.81 stops at the corner. For a base that is *not* the camera JPEG |
| `--source-space` | unknown | colour space of the base JPEG's pixels: `unknown`, `srgb`, `linear-srgb`, `display-p3`, `adobe-rgb`, or `bt2020`. `unknown` reads it from the file's ICC profile or EXIF, which is right for every camera JPEG; set it only when the file's own metadata is wrong |
| `--base-fix` | off | rebuild the SDR base's clipped highlights from the raw. Costs +38-40% wall clock (+25% allocation), and re-encodes the base JPEG (dropping its APP2/MPF segments), so the SDR view is no longer the camera's own bytes |
| `--no-register` | off | skip residual registration (debug) |
| `-v` | off | verbose progress to stderr |

Per-command flags on top of those: `convert` takes `-o PATH` (default `<jpg-base>_uhdr.jpg`),
`--skip-existing` (exit 0 without work if the output already exists), `--verify` (structurally check
the file it just wrote) and `--json` (machine-readable result on stdout). `batch` takes `-j N`
(parallel jobs, defaulting to what this machine's free memory and core count allow — see below),
`-o DIR` (default: next to each JPEG) and `--skip-existing`. `verify` and
`inspect` each accept `-json` too — `verify` reports `{"file":…,"valid":…,"compatibility":…}`,
`inspect` dumps the parsed lens profile of an ARW or the gain-map report of a JPEG.
`extract-gainmap` takes `-o PATH` and `--lift`.

Every numeric flag is range-checked: a value outside its accepted range exits `2` (usage) with a
message naming the flag, rather than being silently clamped downstream or coerced back to the
default.

Exit codes: `0` ok · `2` usage · `3` input · `4` raw decode · `5` lens metadata · `6` render ·
`7` encode · `8` write · `9` registration · `10` base-highlight repair.

Registration and base repair run between lens and render, but they became stages after `3`–`8`
were published, so they took the next free values rather than renumbering a scripting contract.
Numeric order is therefore no longer pipeline order — which only matters to `batch`, and it sorts
on the stage, not the number.

`batch` prints a summary counting converted, skipped and failed pairs separately, and propagates the
per-pair exit code: it exits with the same code a single `convert` would have returned for the
failure, so a missing JPEG and a full disk are distinguishable to a calling script. When pairs fail
at different stages it reports the earliest one, so the same batch returns the same code every run.

`batch` peaks at ~1.1 GiB of resident memory per job at 20 MP and runs ~10 s per image on a modern
multi-core machine. That per-job figure is measured, not estimated: `wait4(2)`'s `ru_maxrss` (the
kernel's own high-water mark, what `/proc/<pid>/status` calls `VmHWM`) over RX100M7 frames of
5472×3648 = 19.96 MP. It scales with pixel count, so a 12 MP body costs roughly 60% of it and a
60 MP one roughly triple. A whole 7-pair run at `-j 2` peaked at 2551 MiB.

`-j` is therefore not a constant: its default is derived from `MemAvailable` in `/proc/meminfo` and
`NumCPU`, whichever of the two allows fewer jobs, and falls back to 1 where `/proc/meminfo` cannot
be read. A larger `-j` is still honoured: it is warned about, with the predicted peak and the
machine's available memory both named, rather than silently reduced. For the duration of a batch the
collector's heap growth target is lowered, which is what brings the per-job cost down to 1.1 GiB
from the 2.1 GiB the stock GC needs; that is skipped if you have set `GOGC` or `GOMEMLIMIT`
yourself, and the default `-j` is derived from the higher figure instead.

`scripts/batch.sh` is a bash equivalent (bash + GNU find/sort/xargs; not POSIX sh).

## Library

```go
import "github.com/invis/arw2uhdr"

res, err := arw2uhdr.Convert(ctx, arw2uhdr.Input{
    ARW:    "photo.ARW",
    JPEG:   "photo.JPG",
    Output: "photo_uhdr.jpg",
}, arw2uhdr.DefaultOptions())
```

`Convert` is a one-shot convenience over `New(opts).Convert(ctx, in)`. The context is honoured at
every stage boundary, so long batches cancel promptly.

### Extending the pipeline

`New` wires six swappable stages onto a `Converter`. Replace any of them to plug in custom
behaviour — e.g. a different raw handler, or an Ultra HDR encoder that shells out to libultrahdr:

```go
type RawDecoder interface {
    Decode(ctx context.Context, arwPath string) (*Image, *RawMeta, error)
}
type LensCorrector interface {
    Correct(ctx context.Context, img *Image, arwPath string) (*Image, error)
}
type Registrar interface {
    Register(ctx context.Context, ref, mov *Image) (*Image, Registration, error)
}
type BaseFixer interface {
    FixBase(ctx context.Context, baseJPEG []byte, sdrLinear, rawLinear *Image) (BaseFix, error)
}
type HDRRenderer interface {
    Render(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, error)
}
type UltraHDREncoder interface {
    Encode(ctx context.Context, baseJPEG []byte, sdrLinear, hdrLinear *Image) (EncodeResult, error)
}

conv := arw2uhdr.New(opts)
conv.Encoder = myLibUltraHDREncoder{}   // keep the rest of the pipeline
res, err := conv.Convert(ctx, in)
```

`Registrar` and `BaseFixer` are the two that may be nil — `New` leaves them nil when
`Options.Register` is false and `Options.BaseFix` is off — and nil means that step does not happen.
A `BaseFixer` returns the new base and the linear image that goes with it in one value, and the gain
map **must** be computed from that `SDRLinear`; hand-wiring the stage and keeping the old linear
image applies the highlight correction twice, silently. The default implementations are exported
constructors (`NewLibRawDecoder`, `NewEmbeddedLensCorrector`, `NewAffineRegistrar`,
`NewHighlightBaseFixer`, `NewRawBoostRenderer`, `NewGoEncoder`), so a custom stage can wrap and
delegate to them. (`NewHighlightRenderer` is kept as a deprecated alias for `NewRawBoostRenderer`:
it never built the `highlight` mode — use `--hdr-mode highlight`, or `Options.Mode = HDRHighlight`,
for that.)

A configured `Converter` is safe for concurrent use by many goroutines; its own fields must not be
mutated while a conversion is running.

## Repository layout

```
.                    library API: Converter, stages, Options, errors
cmd/arw2uhdr         the CLI (thin dispatcher over internal/cli)
internal/
  cli                command implementations
  opts               the option vocabulary the CLI and tools share
  raw                LibRaw cgo decode, behind //go:build cgo with a pure-Go stub
  sonylens           ARW lens-metadata parse + geometric/photometric warp
  register           residual affine registration
  basefix            clipped-highlight repair of the SDR base (--base-fix)
  hdrbuild           HDR-linear rendition
  gainmap            gain-map compute / reconstruct
  ultrahdr           JPEG_R container writer, ISO 21496-1 segment, verify
  imaging            float32 RGB image, parallel loops, box blur
  color              colour spaces: transfer functions and primaries matrices
  icc                ICC profile parse/build, and identifying a JPEG's colour space
  xmath              shared numeric helpers
  specmeasure        real-capture measurements behind the spec fixes (tests only)
tools/               dev/debug commands (showcase, warptest, gmtest, …)
docs/                research notes and design
```

## Notes & limitations

- Needs the full-resolution camera JPEG (shoot RAW+JPEG); the small preview embedded in the ARW is
  too low-res to serve as the SDR base.
- Output is Ultra HDR v1 (`hdrgm` XMP + MPF), read by Android 14+, Chrome, Google Photos, and most
  gain-map-aware viewers, plus an ISO 21496-1 metadata segment on both images.
- The ISO segment is not decoration. The default per-channel gain map needs three values per
  property, which `hdrgm` XMP can only express as `rdf:Seq` elements, and libultrahdr's XMP reader
  looks at `rdf:Description` attributes only — so without the segment it refuses the file outright
  ("could not find attribute `hdrgm:GainMapMax`"). libultrahdr v1.4.0 and later read the ISO block
  in preference to the XMP, which is what makes a per-channel map readable by both parser families;
  Skia — Chrome, Android's `ImageDecoder` — reads either form. `verify` and `inspect` print which
  families can read a given file, and `convert` warns on stderr whenever the answer is not "all".
- The gain map is written at full resolution, where the Ultra HDR spec recommends quarter
  dimensions. That is a deliberate deviation, measured across the seven RX100M7 test scenes:
  structure retained at full resolution versus ¼ ranges from +69% (DSC02028) down to +13%
  (DSC01617), with p99 differences up to 0.322 stops. The cost is file size — `--gainmap-scale 4`
  takes the spec's recommendation.
- Lens correction is verified on the RX100M7; other bodies should work through the same parser but
  are untested. Vignetting correction is parsed and correct — it reproduces darktable's to 4.44e-16
  — but stays off by default because the camera JPEG already carries it; see the flag table.
- EXIF orientation (portrait shots) is preserved end-to-end.

## CI

`.github/workflows/ci.yml` runs gofmt, `go vet`, golangci-lint, `go test -race` and a build with
LibRaw installed, then repeats build/vet/test with `CGO_ENABLED=0` and cross-compiles to
`windows/arm64` and `darwin/arm64` — the same set `make check` runs. It fires on pushes to `main`,
`refactor` and `refactor-2`, and on every pull request.

The real-data measurements under `internal/specmeasure` need the RX100M7 sample pairs, which are not
in the repository; without them those tests skip, so CI checks the code and not the numbers this
README quotes. Those come from `make check` on a machine that has the samples.

The workflow lived at `ci/github-actions-ci.yml` until the token used to push this branch gained the
`workflow` scope, because GitHub rejects a push that adds or changes a file under
`.github/workflows/` without one. Every commit made before that move was gated by `make check` and
developer discipline alone, not by anything automatic.
