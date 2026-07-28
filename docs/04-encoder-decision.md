# Encoder path decision — pure-Go gain map (with libultrahdr as a future swap-in)

## Context
The design (`02-design.md` §4/§5) chose libultrahdr via cgo for the Ultra HDR encode, with
"compute the gain map ourselves" as the documented alternative (§5.3). In this build environment:

- libultrahdr is **not** in apt (checked: no `libuhdr*/libultrahdr*` packages).
- The sandbox egress allowlist blocks `github.com`/`codeload.github.com` (release tarball → 403) and
  the gist host; only `raw.githubusercontent.com` is reachable (single files, HTTP 200). Building
  libultrahdr from source would mean fetching 50+ files plus its `third_party/image_io` dependency
  one-by-one — fragile and version-brittle.

## Decision
Implement the **gain-map computation and the Ultra HDR (JPEG_R) container writer in pure Go** now.

Rationale:
1. Fully implementable and testable in this environment — no blocked dependency.
2. Gives first-class control over **single-channel vs RGB (3-channel) gain maps** — the user's stated
   goal — rather than a single library toggle.
3. Produces a real, inspectable Ultra HDR file this run for validation and visualization.
4. Keeps the same package boundary (`internal/ultrahdr.Encode(sdrJPEG, hdrLinear, opts)`), so a
   libultrahdr **cgo backend can be swapped in later** unchanged if we obtain the library (e.g. the
   user adds `github.com` to the egress allowlist, or provides a prebuilt `libuhdr`).

### What this decision is not

Stated plainly, because the rationale above reads like a comparison and is not one: **libultrahdr
was never evaluated.** It was not built, not benchmarked, its output was never compared against
ours, and no defect was found in it. It was unreachable — the egress allowlist in Context is the
whole of the reason — and pure Go is what could be written without it. Rationale items 1, 3 and 4
are consequences of that constraint rather than independent arguments for the outcome; only item 2
(first-class control over single-channel vs RGB) would have carried weight had the library been
fetchable, and even that is a preference, not a finding.

This matters because an environmental accident hardens into architecture if nobody writes down that
it was an accident. If the encoder path is ever revisited, revisit it on the merits, from a build
environment that can fetch the library, and do not read this document as evidence that libultrahdr
was tried and found wanting.

## Interop target
Follow the **Android Ultra HDR v1.1 / Adobe `hdrgm` XMP** structure (the original, widely-read
variant: Android 14+, Chrome, Photos):

- Primary SDR JPEG carries: APP1 XMP with a GContainer directory (Primary + GainMap items, GainMap
  `Length` in bytes) and `hdrgm:Version="1.0"`; APP2 MPF index with the two images' offsets/sizes.
- The gain-map JPEG is appended after the primary's EOI, carrying its own APP1 XMP with the `hdrgm`
  metadata (GainMapMin/Max, Gamma, OffsetSDR/HDR, HDRCapacityMin/Max, BaseRenditionIsHDR).

ISO 21496-1 binary metadata is a later addition (dual-write for Android 15+); the XMP path is
implemented first and is sufficient for broad viewer recognition. Validation: verify structure
(markers, XMP, MPF offsets, appended gain map) and round-trip reconstruct the HDR to check the math.

> **Superseded.** The ISO segment ships and is written by default (`Options.NoISO21496` suppresses
> it). For the default RGB gain map the XMP path alone is **not** sufficient for broad recognition —
> see "In hindsight" below for what it turned out to be load-bearing for.

## In hindsight

`internal/ultrahdr` now writes an **ISO 21496-1 gain-map metadata APP2 segment by default**,
alongside the `hdrgm` XMP. That changes what this decision looks like, in a direction the original
reasoning did not anticipate.

The worry implicit in "Interop target" was that a hand-written encoder would be the odd one out
against the reference implementation. What actually happened is narrower and sharper. The shipped
default is a per-channel RGB gain map, which can only be expressed as `rdf:Seq` element-form XMP;
libultrahdr's `XMPXmlHandler` reads `rdf:Description` **attributes** only, while Skia (Chrome,
Android) tries the element form first. So the XMP-only file was correct, and rendered correctly
everywhere except in the one library this document decided not to use. The ISO segment is what
closed that: libultrahdr v1.4.0+ reads ISO in preference to XMP, so **the library we could not fetch
is now a reader of our output** — which is a better outcome than the swap-in escape hatch in
rationale item 4, and that hatch has never been needed.

The claim is checked rather than assumed, wherever the library is available.
`TestLibUltraHDRReadsRGBGainMap` in
`internal/specmeasure/iso_test.go` encodes one real capture twice — with and without the segment —
runs `ultrahdr_app` over both, and checks the content boosts it reports against the metadata that
was actually encoded. The XMP-only file is the negative control: the test **fails if libultrahdr
ever succeeds on it**, because that would mean the divergence was fixed upstream and the segment is
no longer load-bearing. The test skips when the samples or the `ultrahdr_app` binary are absent,
which includes this environment; what runs unconditionally is the byte-layout coverage in
`internal/ultrahdr/iso21496_test.go`, including the check that `NoISO21496` suppresses both segments
and leaves a still-valid file.

None of this vindicates the original reasoning, which was about what could be downloaded. It does
mean the decision survived contact with the thing it was avoiding.
