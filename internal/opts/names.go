// Package opts is the single source of truth for arw2uhdr's option vocabulary: how each
// user-facing option is spelled on a command line, and how a resolved [arw2uhdr.Options]
// maps onto the per-stage option structs the pipeline stages consume.
//
// Two callers need that mapping and neither could reach it. The CLI (internal/cli) turns
// flag strings into an [arw2uhdr.Options]; the diagnostic commands under tools/ take a
// shipped Options and drive hdrbuild, gainmap, raw and ultrahdr directly, because they
// render intermediate results the [arw2uhdr.Converter] pipeline never exposes. Each used to
// carry its own copy — the spellings in internal/cli/flags.go, the stage mapping in
// tools/internal/toolopts — and both copies drifted from the library and from each other.
//
// The stage resolvers in stages.go mirror the unexported methods on [arw2uhdr.Options]
// (rawOpts, warpConfig, hdrOptions, gainmapOptions, encodeOptions and Demosaic.libraw).
// That one mirror cannot be removed from this side: the mapping's input type is defined in
// the root package, so this package must import the root package, and therefore the root
// package cannot delegate to it — Go would not build the cycle. Removing it means moving
// [arw2uhdr.Options] itself here and aliasing it from the root package. Until then
// equiv_test.go keeps the mirror honest: it runs the library's own stage constructors
// against these resolvers and fails when the two stop agreeing.
package opts

import (
	"fmt"
	"strings"

	"github.com/invis/arw2uhdr"
)

// Names is the set of accepted spellings for one enum option, in help order.
//
// It is the only place a spelling is written down: flag help, the flag's default value,
// parsing and the error text for a rejected value all read the same table, so a spelling
// cannot be accepted by one command and rejected by another, and a new enum value cannot be
// added to the library without every command that names it going out of date at once.
type Names[T comparable] struct {
	what  string     // what the option selects, for error text ("hdr mode")
	pairs []named[T] // accepted spellings, in the order help lists them
}

type named[T comparable] struct {
	name  string
	value T
}

// List renders the accepted spellings for flag help: "raw | highlight | develop".
func (n Names[T]) List() string {
	out := make([]string, 0, len(n.pairs))
	for _, p := range n.pairs {
		out = append(out, p.name)
	}
	return strings.Join(out, " | ")
}

// Parse maps a spelling to its value. The match is exact: "Raw" is not "raw", because a
// silently accepted near-miss renders a different pipeline than the one asked for. The
// error names the option and lists the alternatives; the returned value on failure is the
// zero value, which callers must not use — it is not the shipped default for every table.
func (n Names[T]) Parse(s string) (T, error) {
	for _, p := range n.pairs {
		if p.name == s {
			return p.value, nil
		}
	}
	var zero T
	return zero, fmt.Errorf("unknown %s %q (%s)", n.what, s, n.List())
}

// Name maps a value back to its canonical spelling, so a flag's default can be derived from
// [arw2uhdr.DefaultOptions] rather than restated as a literal that later drifts from it.
// A value with no spelling returns "".
func (n Names[T]) Name(v T) string {
	for _, p := range n.pairs {
		if p.value == v {
			return p.name
		}
	}
	return ""
}

// Values returns every value in the table, in help order. Tests use it to check the table
// against the library's constants without restating the list a third time.
func (n Names[T]) Values() []T {
	out := make([]T, 0, len(n.pairs))
	for _, p := range n.pairs {
		out = append(out, p.value)
	}
	return out
}

// The option vocabularies. Each lists the value [arw2uhdr.DefaultOptions] selects first, so
// the help text reads default-first; TestTablesLeadWithTheShippedDefault pins that.
var (
	// Modes are the --hdr-mode / -mode spellings.
	Modes = Names[arw2uhdr.HDRMode]{
		what: "hdr mode",
		pairs: []named[arw2uhdr.HDRMode]{
			{"raw", arw2uhdr.HDRRaw},
			{"highlight", arw2uhdr.HDRHighlight},
			{"develop", arw2uhdr.HDRDevelop},
		},
	}

	// GainMaps are the --gainmap spellings.
	GainMaps = Names[arw2uhdr.GainMapMode]{
		what: "gain map mode",
		pairs: []named[arw2uhdr.GainMapMode]{
			{"rgb", arw2uhdr.GainMapRGB},
			{"single", arw2uhdr.GainMapLuminance},
		},
	}

	// Demosaics are the --demosaic spellings.
	Demosaics = Names[arw2uhdr.Demosaic]{
		what: "demosaic algorithm",
		pairs: []named[arw2uhdr.Demosaic]{
			{"ahd", arw2uhdr.DemosaicAHD},
			{"dcb", arw2uhdr.DemosaicDCB},
			{"dht", arw2uhdr.DemosaicDHT},
			{"vng", arw2uhdr.DemosaicVNG},
			{"ppg", arw2uhdr.DemosaicPPG},
			{"linear", arw2uhdr.DemosaicLinear},
		},
	}

	// Lenses are the --lens spellings.
	Lenses = Names[arw2uhdr.LensMode]{
		what: "lens correction mode",
		pairs: []named[arw2uhdr.LensMode]{
			{"distortion+ca", arw2uhdr.LensDistortionCA},
			{"distortion", arw2uhdr.LensDistortion},
			{"off", arw2uhdr.LensOff},
		},
	}

	// Spaces are the --source-space spellings.
	Spaces = colourSpaceNames()
)

// colourSpaceNames builds the --source-space vocabulary from the library's own list.
//
// This is the one table that is derived rather than written out, because ColorSpace is the
// one enum that already carries a canonical spelling of its own:
// [arw2uhdr.ColorSpace.String] prints it and [arw2uhdr.ColorSpace.UnmarshalText] parses it
// back. A literal table here would be a second vocabulary for the same values, which is the
// exact failure this package was created to remove, and [arw2uhdr.Spaces] is documented as
// the list a front end should offer.
//
// One consequence worth recording: internal/color's parser also accepts aliases ("p3",
// "rec709"), and the flag does not, because [Names.Parse] matches exactly like every other
// enum flag here. Rejecting "p3" with the six accepted spellings printed is a worse fit for
// a config file than for a command line, and a command line is what this table spells.
//
// [arw2uhdr.SpaceAuto] leads, both because every table here lists the shipped default first
// and because it is what [arw2uhdr.DefaultOptions] leaves SourceSpace at. Spaces() excludes
// it deliberately — it is a request to identify the space from the file, not a space — so it
// is prepended rather than filtered in.
func colourSpaceNames() Names[arw2uhdr.ColorSpace] {
	known := arw2uhdr.Spaces()
	pairs := make([]named[arw2uhdr.ColorSpace], 0, len(known)+1)
	pairs = append(pairs, named[arw2uhdr.ColorSpace]{arw2uhdr.SpaceAuto.String(), arw2uhdr.SpaceAuto})
	for _, s := range known {
		pairs = append(pairs, named[arw2uhdr.ColorSpace]{s.String(), s})
	}
	return Names[arw2uhdr.ColorSpace]{what: "source colour space", pairs: pairs}
}
