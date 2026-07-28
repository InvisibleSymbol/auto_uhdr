package specmeasure

import (
	"context"
	"errors"
	"testing"

	arw2uhdr "github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/raw"
)

// mustScene loads one capture through the shipped decode -> lens -> register path, failing
// the test on anything that went wrong except the one thing that is not a defect: a binary
// built without cgo, which cannot develop a raw at all.
//
// internal/raw hides LibRaw behind //go:build cgo so the ten packages that do not import it stay pure Go
// and cross-compilable. The stub returns raw.ErrNoCGO, so `CGO_ENABLED=0 go test ./...`
// reached this package and reported six failures for an absent C library rather than a
// broken measurement — the same false alarm the "sample not present" skips already exist to
// avoid, arriving one layer further down.
//
// The check is on the returned error rather than a build tag on this file, which keeps it
// honest in both directions: it skips exactly when the decoder says it cannot run here, and
// a real decode failure in a cgo build stays fatal instead of being silently tagged away.
func mustScene(ctx context.Context, t *testing.T, name string, o arw2uhdr.Options) *scene {
	t.Helper()
	sc, err := loadScene(ctx, name, o)
	if errors.Is(err, raw.ErrNoCGO) {
		t.Skipf("real-data measurement: %v", err)
	}
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return sc
}
