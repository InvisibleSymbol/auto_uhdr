package opts

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/invis/arw2uhdr"
)

// The tests in equiv_test.go check that each resolver in stages.go agrees with the
// library's own, by running both. That catches a mirror that resolves a field WRONGLY. It
// cannot catch a mirror that resolves a field NOT AT ALL, because the two sides are only
// compared on the fields somebody thought to vary — and "not at all" is the failure that
// actually happened: gainmap.Options.AppliedStrength existed, mattered, and was set by
// neither the library nor the mirror, so every equivalence test passed while --strength
// cancelled itself out downstream (review finding C1).
//
// The test below closes that hole from the other side. It walks arw2uhdr.Options by
// reflection, perturbs one field at a time, and requires the perturbation to show up
// somewhere in the resolvers' combined output. A field that reaches no resolver has to be
// named in fieldsNotResolved with a reason, so adding an Options field is a decision
// somebody records rather than an omission nobody notices.
//
// It is a coverage check, not an equivalence check: it says a knob is connected to
// something, and equiv_test.go says it is connected to the right thing. Neither is
// sufficient alone. Both are needed because this package exists to be a duplicate.

// fieldsNotResolved lists the Options fields that deliberately do not appear in any
// Options-to-Options resolver, with the reason. Everything else must move at least one.
var fieldsNotResolved = map[string]string{
	"Register": "a stage-presence switch, not a tuning: the library turns it into a nil " +
		"or non-nil Converter.Registrar, and Register() carries only the tuning. A caller " +
		"driving internal/register directly has to test o.Register itself.",
	"SourceSpace": "resolved per file, not per Options: the base JPEG's space comes from " +
		"its ICC profile or EXIF and is delivered through Scene.BaseSpace, so there is no " +
		"value to put in a resolver's output before a file has been read.",
	"Logger": "not a pipeline setting. It reaches the stages through Scene.Log.",
}

// resolverSignature is every mirror resolver's output for o, rendered as text. Comparing
// signatures rather than individual fields means a field added to any internal option
// struct is covered the moment a resolver sets it, with nothing to update here.
func resolverSignature(o arw2uhdr.Options) string {
	return fmt.Sprintf("raw=%+v warp=%+v hdr=%+v gm=%+v enc=%+v reg=%+v fix=%+v",
		Raw(o), Warp(o), HDRBuild(o), GainMap(o), Encode(o), Register(o), BaseFix(o))
}

// perturb returns a value of the same type as v that differs from it, or ok=false if it
// has no rule for the type. The candidates are tried in order and the first one that both
// differs and leaves the Options valid is used, so the test never asserts on a
// configuration the library would reject.
func perturb(v reflect.Value) []reflect.Value {
	t := v.Type()
	mk := func(xs ...any) []reflect.Value {
		out := make([]reflect.Value, 0, len(xs))
		for _, x := range xs {
			c := reflect.ValueOf(x).Convert(t)
			if !c.Equal(v) {
				out = append(out, c)
			}
		}
		return out
	}
	switch t.Kind() {
	case reflect.Bool:
		return mk(!v.Bool())
	case reflect.Float64, reflect.Float32:
		return mk(v.Float()+0.25, v.Float()*0.5, 0.75, 0.25)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return mk(v.Int()-1, v.Int()+1, int64(2), int64(1), int64(0))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return mk(v.Uint()+1, uint64(1), uint64(0))
	case reflect.Struct:
		// A nested tuning struct: fill every field with the same distinctive number, so
		// one perturbation covers the whole struct. 7 is not a default of anything here.
		c := reflect.New(t).Elem()
		c.Set(v)
		for i := range t.NumField() {
			f := c.Field(i)
			if f.CanSet() && f.Kind() == reflect.Int {
				f.SetInt(7)
			}
		}
		return mk(c.Interface())
	default:
		return nil
	}
}

func TestEveryOptionsFieldReachesAResolver(t *testing.T) {
	base := arw2uhdr.DefaultOptions()
	if err := base.Validate(); err != nil {
		t.Fatalf("DefaultOptions is invalid: %v", err)
	}
	baseSig := resolverSignature(base)
	rt := reflect.TypeOf(base)

	seen := map[string]bool{}
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		seen[f.Name] = true
		t.Run(f.Name, func(t *testing.T) {
			cands := perturb(reflect.ValueOf(base).Field(i))
			if len(cands) == 0 {
				if _, ok := fieldsNotResolved[f.Name]; ok {
					t.Skipf("%s: %s", f.Name, fieldsNotResolved[f.Name])
				}
				t.Fatalf("no perturbation rule for %s %s: add one to perturb, or this "+
					"field is silently exempt from the coverage check", f.Name, f.Type)
			}

			var tried []string
			for _, c := range cands {
				o := base
				reflect.ValueOf(&o).Elem().Field(i).Set(c)
				if err := o.Validate(); err != nil {
					continue // not a configuration the library accepts; try the next
				}
				sig := resolverSignature(o)
				tried = append(tried, fmt.Sprintf("%v", c.Interface()))
				if sig != baseSig {
					if reason, ok := fieldsNotResolved[f.Name]; ok {
						t.Fatalf("%s is listed in fieldsNotResolved (%q) but setting it to "+
							"%v does move a resolver: remove it from the list",
							f.Name, reason, c.Interface())
					}
					return // connected
				}
			}
			if len(tried) == 0 {
				t.Fatalf("every perturbation of %s was rejected by Options.Validate; "+
					"perturb needs a legal candidate for %s", f.Name, f.Type)
			}
			if reason, ok := fieldsNotResolved[f.Name]; ok {
				t.Logf("%s: not resolved, as documented — %s", f.Name, reason)
				return
			}
			t.Fatalf("changing %s to any of %v leaves every resolver's output identical: "+
				"the mirror in stages.go does not carry this field, so a caller "+
				"configuring the pipeline through this package silently ignores it "+
				"(this is exactly how AppliedStrength was lost)", f.Name, tried)
		})
	}

	for name := range fieldsNotResolved {
		if !seen[name] {
			t.Errorf("fieldsNotResolved names %q, which is not a field of arw2uhdr.Options "+
				"any more: the exemption is stale", name)
		}
	}
}

// TestStrengthReachesTheGainMap is the C1 case written out, and it is not redundant with
// the coverage sweep above: Strength also reaches hdrbuild, so deleting the AppliedStrength
// assignment still moves the signature and the sweep still passes. Verified by doing exactly
// that — with the assignment removed the sweep is green and this test reports "Strength 0.5
// resolves to AppliedStrength 1". A per-field connectivity check cannot see a field that is
// under-connected, only one that is unconnected; this pins the value itself.

func TestStrengthReachesTheGainMap(t *testing.T) {
	for _, s := range []float64{0, 0.5, 1, 2.5} {
		o := arw2uhdr.DefaultOptions()
		o.Strength = s
		if got := GainMap(o).AppliedStrength; got != s {
			t.Errorf("Strength %v resolves to AppliedStrength %v, want %v: the renderer has "+
				"already multiplied every gain by Strength, so the declared capacity has to "+
				"be normalised by the same number or the dial cancels out at the display", s, got, s)
		}
		if got := HDRBuild(o).Strength; got != s {
			t.Errorf("Strength %v resolves to hdrbuild Strength %v, want %v", s, got, s)
		}
	}
}
