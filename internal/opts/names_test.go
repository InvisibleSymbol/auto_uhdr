package opts

import (
	"strings"
	"testing"

	"github.com/invis/arw2uhdr"
)

// table describes one vocabulary in a form the shared checks can iterate over. The Names
// type is generic, so a []Names is impossible; each entry closes over its own table.
type table struct {
	option  string // the flag it spells, for failure messages
	list    func() string
	names   func() []string           // Name(v) for every value, in help order
	parse   func(string) (any, error) // Parse, with the value boxed for comparison
	values  func() []any              // Values(), boxed
	shipped any                       // what arw2uhdr.DefaultOptions() selects, boxed
}

func tables() []table {
	def := arw2uhdr.DefaultOptions()
	return []table{
		{
			option:  "hdr-mode",
			list:    Modes.List,
			names:   func() []string { return names(Modes) },
			parse:   func(s string) (any, error) { v, err := Modes.Parse(s); return v, err },
			values:  func() []any { return boxed(Modes.Values()) },
			shipped: def.Mode,
		},
		{
			option:  "gainmap",
			list:    GainMaps.List,
			names:   func() []string { return names(GainMaps) },
			parse:   func(s string) (any, error) { v, err := GainMaps.Parse(s); return v, err },
			values:  func() []any { return boxed(GainMaps.Values()) },
			shipped: def.GainMap,
		},
		{
			option:  "demosaic",
			list:    Demosaics.List,
			names:   func() []string { return names(Demosaics) },
			parse:   func(s string) (any, error) { v, err := Demosaics.Parse(s); return v, err },
			values:  func() []any { return boxed(Demosaics.Values()) },
			shipped: def.Demosaic,
		},
		{
			option:  "lens",
			list:    Lenses.List,
			names:   func() []string { return names(Lenses) },
			parse:   func(s string) (any, error) { v, err := Lenses.Parse(s); return v, err },
			values:  func() []any { return boxed(Lenses.Values()) },
			shipped: def.Lens,
		},
		{
			option:  "source-space",
			list:    Spaces.List,
			names:   func() []string { return names(Spaces) },
			parse:   func(s string) (any, error) { v, err := Spaces.Parse(s); return v, err },
			values:  func() []any { return boxed(Spaces.Values()) },
			shipped: def.SourceSpace,
		},
	}
}

// TestSpacesSpellsEveryColorSpaceAsItPrints is what replaces the literal table the other
// four have: the derivation is only safe while every entry's spelling is the value's own
// String(), and while SpaceAuto — which arw2uhdr.Spaces() omits — is still reachable.
func TestSpacesSpellsEveryColorSpaceAsItPrints(t *testing.T) {
	want := append([]arw2uhdr.ColorSpace{arw2uhdr.SpaceAuto}, arw2uhdr.Spaces()...)
	got := Spaces.Values()
	if len(got) != len(want) {
		t.Fatalf("--source-space covers %v, want %v", got, want)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("--source-space value %d is %v, want %v", i, got[i], v)
		}
		if name := Spaces.Name(v); name != v.String() {
			t.Errorf("--source-space spells %v as %q, but the type prints it as %q", v, name, v.String())
		}
	}
}

func names[T comparable](n Names[T]) []string {
	out := make([]string, 0, len(n.pairs))
	for _, v := range n.Values() {
		out = append(out, n.Name(v))
	}
	return out
}

func boxed[T comparable](vs []T) []any {
	out := make([]any, 0, len(vs))
	for _, v := range vs {
		out = append(out, v)
	}
	return out
}

// TestTablesLeadWithTheShippedDefault pins the ordering the help text depends on. Every
// flag derives its default from Name(DefaultOptions().X) rather than a literal, so the
// spelling can never disagree with the value; listing that spelling first is what makes
// "raw | highlight | develop" readable as "the first one is what you get".
func TestTablesLeadWithTheShippedDefault(t *testing.T) {
	for _, tb := range tables() {
		vals := tb.values()
		if len(vals) == 0 {
			t.Errorf("--%s: empty table", tb.option)
			continue
		}
		if vals[0] != tb.shipped {
			t.Errorf("--%s: table leads with %v, but DefaultOptions() selects %v",
				tb.option, vals[0], tb.shipped)
		}
		// The default must also be spellable at all: a flag whose default string does
		// not parse back to the default value would reject its own default.
		got, err := tb.parse(tb.names()[0])
		if err != nil {
			t.Errorf("--%s: default spelling %q does not parse: %v", tb.option, tb.names()[0], err)
			continue
		}
		if got != tb.shipped {
			t.Errorf("--%s: default spelling %q parses to %v, want %v",
				tb.option, tb.names()[0], got, tb.shipped)
		}
	}
}

func TestNamesRoundTrip(t *testing.T) {
	for _, tb := range tables() {
		for i, v := range tb.values() {
			name := tb.names()[i]
			if name == "" {
				t.Errorf("--%s: value %v has no spelling", tb.option, v)
				continue
			}
			got, err := tb.parse(name)
			if err != nil {
				t.Errorf("--%s: Parse(%q): %v", tb.option, name, err)
				continue
			}
			if got != v {
				t.Errorf("--%s: Parse(Name(%v)) = %v", tb.option, v, got)
			}
		}
	}
}

// Distinct spellings for distinct values, and no value listed twice: a copy/paste slip
// that gave two modes the same spelling would make one of them unreachable from the
// command line while the help text still advertised it.
func TestNamesAreUniqueBothWays(t *testing.T) {
	for _, tb := range tables() {
		seenName := map[string]bool{}
		for _, n := range tb.names() {
			if seenName[n] {
				t.Errorf("--%s: spelling %q listed twice", tb.option, n)
			}
			seenName[n] = true
		}
		seenVal := map[any]bool{}
		for _, v := range tb.values() {
			if seenVal[v] {
				t.Errorf("--%s: value %v listed twice", tb.option, v)
			}
			seenVal[v] = true
		}
	}
}

// The library's enums are iota-based and contiguous from zero. Checking the table covers
// exactly that range is the closest Go gets to "every constant has a spelling" without
// code generation: it catches a table that lost an entry or gained a bogus one, though a
// brand-new constant appended to the library would still slip past.
func TestTablesCoverTheContiguousEnumRange(t *testing.T) {
	check := func(option string, got []int) {
		t.Helper()
		seen := map[int]bool{}
		for _, v := range got {
			seen[v] = true
		}
		for i := range got {
			if !seen[i] {
				t.Errorf("--%s: enum value %d has no spelling (table covers %v)", option, i, got)
			}
		}
	}
	check("hdr-mode", ints(Modes.Values()))
	check("gainmap", ints(GainMaps.Values()))
	check("demosaic", ints(Demosaics.Values()))
	check("lens", ints(Lenses.Values()))
}

func ints[T ~int](vs []T) []int {
	out := make([]int, 0, len(vs))
	for _, v := range vs {
		out = append(out, int(v))
	}
	return out
}

func TestListMatchesTheNames(t *testing.T) {
	for _, tb := range tables() {
		if want := strings.Join(tb.names(), " | "); tb.list() != want {
			t.Errorf("--%s: List() = %q, want %q", tb.option, tb.list(), want)
		}
	}
}

// A rejected value has to say what was wrong AND what would have worked; the alternatives
// are the whole reason the table is the error's source rather than a hand-written string.
func TestParseRejectsUnknownAndExplains(t *testing.T) {
	for _, tb := range tables() {
		for _, bad := range []string{"", "nope", strings.ToUpper(tb.names()[0]), tb.names()[0] + " "} {
			_, err := tb.parse(bad)
			if err == nil {
				t.Errorf("--%s: Parse(%q) accepted; the match must be exact", tb.option, bad)
				continue
			}
			msg := err.Error()
			if !strings.Contains(msg, tb.list()) {
				t.Errorf("--%s: Parse(%q) error %q does not list the alternatives %q",
					tb.option, bad, msg, tb.list())
			}
			if !strings.Contains(msg, `"`+bad+`"`) {
				t.Errorf("--%s: Parse(%q) error %q does not quote the rejected value",
					tb.option, bad, msg)
			}
		}
	}
}

func TestNameOfUnknownValueIsEmpty(t *testing.T) {
	if got := Modes.Name(arw2uhdr.HDRMode(99)); got != "" {
		t.Errorf("Name(99) = %q, want \"\"", got)
	}
	if got := Demosaics.Name(arw2uhdr.Demosaic(-1)); got != "" {
		t.Errorf("Name(-1) = %q, want \"\"", got)
	}
}
