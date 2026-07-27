package ultrahdr

import "errors"

// errNotJPEG is the first thing every entry point here checks for.
var errNotJPEG = errors.New("not a JPEG")

// Verify checks the structural validity of an Ultra HDR file: a valid primary JPEG carrying a
// GContainer XMP and an MPF index whose second image points at an appended gain-map JPEG with
// hdrgm metadata. Returns nil if the file looks like a well-formed Ultra HDR.
//
// Structural validity is not the same as being readable everywhere: a file can satisfy every
// check here and still be rejected by libultrahdr, because the hdrgm schema permits two
// spellings of the same property and libultrahdr reads only one of them. Use [VerifyReport]
// to find out which parsers will actually open the file.
func Verify(data []byte) error {
	_, err := VerifyReport(data)
	return err
}
