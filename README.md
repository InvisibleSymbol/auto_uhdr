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

The conversion runs as four stages:

1. **RAW decode** — LibRaw (cgo) to scene-linear, decoded sensor-native so it stays aligned with
   the stored JPEG's orientation.
2. **Lens correction** — applies Sony's embedded distortion/CA profile (parsed from the ARW in pure
   Go) and registers the RAW onto the JPEG grid so the two align pixel-for-pixel.
3. **HDR rendition** — the default `raw` mode takes the boost from how much brighter the RAW is than
   the JPEG, gated by JPEG luma so highlights lift while shadows stay put. `highlight` (synthetic
   boost) and `develop` modes are also available.
4. **Gain map + container** — builds a single- or per-channel gain map with the Adobe/Google `hdrgm`
   math and assembles the JPEG_R container, all in pure Go.

Each stage is a Go interface with a default implementation, so any can be swapped — see
[Extending](#extending-the-pipeline).

## Build

Requires Go ≥ 1.24 and LibRaw headers (`apt install libraw-dev` / `brew install libraw`).

```
make            # builds bin/arw2uhdr
make tools      # builds the dev/debug tools under tools/
make test       # unit tests (two ARW-parser tests need sample files — see below)
make lint       # golangci-lint run ./... (config in .golangci.yml; needs golangci-lint v2)
make check      # gofmt + vet + lint + test
```

Everything runs without sample files except two `internal/sonylens` tests,
`TestReadARW_DSC01617` and `TestReadARW_Orientation`, which check the ARW metadata parser against
real camera files. They look for a `samples/` directory **beside the repository** — `../samples`
relative to the repo root — holding `DSC01617.ARW`, `DSC01063.ARW`, `DSC01885.ARW` and
`DSC02028.ARW`. Put the files anywhere else and those two tests skip, silently and successfully, so
`make test` staying green is not by itself evidence that the parser was exercised.

## Usage

```
arw2uhdr convert [flags] <input.arw> [input.jpg]   convert a pair (default command)
arw2uhdr batch   [flags] <dir|file>...             convert every paired ARW under paths
arw2uhdr verify  <file.jpg>                         check a file's Ultra HDR structure
arw2uhdr inspect <file.arw>                         print the embedded Sony lens profile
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
| `--strength` | 1.0 | raw mode: a dimensionless multiplier on the *measured* RAW/JPEG ratio — 1.0 is exactly what the RAW says, 2.0 doubles it in the log domain, so its effect depends on the scene. Highlight mode: stops of display boost at the plateau. `0` means no boost in either mode, and negatives are floored at 0 |
| `--threshold` | 0.5 | JPEG-luma where the boost ramp begins (lower reaches more of the image). At or above `1.0` nothing is boosted, including pure white |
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
| `--base-fix` | off | rebuild the SDR base's clipped highlights from the raw. Costs +25-40% wall clock, and re-encodes the base JPEG (dropping its APP2/MPF segments), so the SDR view is no longer the camera's own bytes |
| `--no-register` | off | skip residual registration (debug) |
| `-v` | off | verbose progress to stderr |

Per-command flags on top of those: `convert` takes `-o PATH` (default `<jpg-base>_uhdr.jpg`),
`--skip-existing` (exit 0 without work if the output already exists), `--verify` (structurally check
the file it just wrote) and `--json` (machine-readable result on stdout). `batch` takes `-j N`
(parallel jobs, defaulting to what this machine's free memory and core count allow — see below),
`-o DIR` (default: next to each JPEG) and `--skip-existing`. `verify` and
`inspect` each accept `-json` too — `verify` reports `{"file":…,"valid":…}`, `inspect` dumps the
parsed lens profile. `extract-gainmap` takes `-o PATH` and `--lift`.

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

`New` wires four swappable stages onto a `Converter`. Replace any of them to plug in custom
behaviour — e.g. a different raw handler, or an alternative Ultra HDR generator (libultrahdr,
ISO 21496-1):

```go
type RawDecoder interface {
    Decode(ctx context.Context, arwPath string) (*Image, *RawMeta, error)
}
type LensCorrector interface {
    Correct(ctx context.Context, img *Image, arwPath string) (*Image, error)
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

The default implementations are exported constructors (`NewLibRawDecoder`, `NewEmbeddedLensCorrector`,
`NewRawBoostRenderer`, `NewGoEncoder`), so a custom stage can wrap and delegate to them.
(`NewHighlightRenderer` is kept as a deprecated alias for `NewRawBoostRenderer`: it never built the
`highlight` mode — use `--hdr-mode highlight`, or `Options.Mode = HDRHighlight`, for that.)

## Repository layout

```
.                    library API: Converter, stages, Options, errors
cmd/arw2uhdr         the CLI (thin dispatcher over internal/cli)
internal/
  cli                command implementations
  raw                LibRaw cgo decode
  sonylens           ARW lens-metadata parse + geometric/photometric warp
  register           residual affine registration
  hdrbuild           HDR-linear rendition
  gainmap            gain-map compute / reconstruct
  ultrahdr           JPEG_R container writer + verify
  imaging            float32 RGB image, parallel loops, box blur
  color              sRGB transfer functions
  xmath              shared numeric helpers
tools/               dev/debug commands (showcase, warptest, gmtest, …)
docs/                research notes and design
```

## Notes & limitations

- Needs the full-resolution camera JPEG (shoot RAW+JPEG); the small preview embedded in the ARW is
  too low-res to serve as the SDR base.
- Output is Ultra HDR v1 (`hdrgm` XMP + MPF), read by Android 14+, Chrome, Google Photos, and most
  gain-map-aware viewers. ISO 21496-1 is a possible future addition.
- Lens correction is verified on the RX100M7; other bodies should work through the same parser but
  are untested. Vignetting correction is parsed but off by default (its scale isn't validated yet).
- EXIF orientation (portrait shots) is preserved end-to-end.

## CI

`ci/github-actions-ci.yml` runs gofmt / vet / golangci-lint / `test -race` / build with LibRaw
installed. Move it to `.github/workflows/ci.yml` to activate.
