//go:build !cgo

// The stand-in for decode_cgo.go in a build without cgo. It exists so that the
// pure-Go half of this package — and everything downstream of it — still compiles and
// links for any GOOS/GOARCH; the functions that genuinely need LibRaw report
// [ErrNoCGO] at the moment they are called. See the package doc.

package raw

import (
	"fmt"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// Decode reports [ErrNoCGO]: developing a raw file needs LibRaw, which is reachable
// only through cgo, and this binary was built without it.
//
// The signature, and the whole exported surface of the package, are identical to the
// cgo build so that callers compile unchanged — o is accepted and ignored rather than
// dropped, so the two declarations are the same down to the parameter names. The error
// names the file so that a failure in a batch is attributable, and wraps ErrNoCGO so
// that a caller which wants to fall back or report a build-configuration problem
// rather than a bad input can tell the two apart with errors.Is.
func Decode(path string, o Opts) (*imaging.Image, *Meta, error) {
	_ = o // every field of o describes a LibRaw develop that cannot happen here
	return nil, nil, fmt.Errorf("decoding %s: %w", path, ErrNoCGO)
}
