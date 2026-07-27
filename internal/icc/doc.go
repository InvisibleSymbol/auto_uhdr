// Package icc reads and writes the small corner of the ICC specification that a
// photographic RGB pipeline actually needs.
//
// # Why this exists
//
// Go's image/jpeg discards the APP2 segments that carry an embedded ICC profile,
// and image.Decode hands back pixels with no record of what they meant. A
// converter that then linearizes everything with the sRGB curve is right for most
// files and wrong for every Display P3 or Adobe RGB one, in a way that tints
// highlights rather than merely shifting brightness. This package closes that gap
// in both directions:
//
//   - [ExtractProfile] pulls the profile back out of a JPEG, [Parse] reads it, and
//     [Profile.Identify] decides which [color.Space] it describes — or reports
//     that it does not know, which is strictly better than guessing sRGB.
//   - [SRGBProfile] and [Build] emit a profile to embed on the way out, so the
//     files this pipeline writes are not themselves ambiguous.
//
// # Scope
//
// Only matrix/TRC RGB profiles are interpreted. Those are what cameras, phones
// and browsers embed in JPEGs: three colorant tags, three tone curves, a white
// point and usually a chromatic-adaptation matrix. Profiles built around A2B/B2A
// lookup tables (most CMYK press profiles, scanner profiles, and anything with a
// non-RGB data space) are parsed at the header and tag-directory level, so they
// can be described and rejected, but their transforms are not evaluated. Such a
// profile identifies as [color.Unknown] with evidence saying why, and the caller
// decides whether to fall back or to fail.
//
// Both ICC v2 and v4 layouts are read. They differ in the two places that matter
// here: v2 spells a description with textDescriptionType ('desc') and a tone curve
// with a sampled table ('curv'), while v4 uses multi-localized Unicode ('mluc') and
// often a parametric curve ('para'). Real files in the wild are a mix, and a
// parser that handles only one of them fails on half the input.
//
// Profiles are written as v2. It is the conservative choice: every v4 consumer
// reads v2, the reverse is not reliably true, and nothing this package needs to
// express requires v4.
//
// # Identification is evidence-based
//
// [Identification] carries a [Confidence] and a list of human-readable evidence
// strings alongside its [color.Space], because "this file is Display P3" and "this
// file says 'sRGB IEC61966-2.1' in its description but has no colorants to check"
// are different claims that a log line, a warning, or a decision to bail should be
// able to tell apart.
package icc
