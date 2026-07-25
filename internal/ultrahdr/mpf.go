package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// MP Index IFD tags and record size from CIPA DC-007.
const (
	tagNumberOfImages = 0xB001
	tagMPEntry        = 0xB002
	mpEntrySize       = 16
)

// mpEntry is one MP Entry record. Bytes 0..3 are individual-image attributes and bytes
// 12..15 are dependency indexes; neither is needed to locate an image.
type mpEntry struct {
	size   uint32 // bytes of the individual image
	offset uint32 // relative to the MP Endian field; 0 for the first image
}

// findMPFSegment walks the JPEG marker chain — never the entropy-coded data — and returns
// the MP Endian block of the first APP2 segment whose payload begins with "MPF\0", plus
// that block's absolute offset in data. MP offsets are relative to the MP Endian field, so
// the returned slice is exactly the address space the index uses, bounded by the segment
// rather than by the file.
func findMPFSegment(data []byte) (mp []byte, mpAbs int, err error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, 0, errors.New("not a JPEG")
	}
	for i := 2; i+1 < len(data); {
		if data[i] != 0xFF {
			break
		}
		marker := data[i+1]
		switch {
		case marker == 0xFF: // fill byte
			i++
			continue
		case marker == 0xD8, marker == 0x01, marker >= 0xD0 && marker <= 0xD7:
			i += 2 // markers with no payload
			continue
		case marker == 0xDA, marker == 0xD9:
			// Scan or end of image: the header chain is over and MPF must live in it.
			return nil, 0, errors.New("missing MPF APP2 segment")
		}
		if i+4 > len(data) {
			break
		}
		n := int(data[i+2])<<8 | int(data[i+3])
		if n < 2 || i+2+n > len(data) {
			return nil, 0, fmt.Errorf("truncated marker segment FF%02X at offset %d", marker, i)
		}
		payload := data[i+4 : i+2+n]
		if marker == 0xE2 && bytes.HasPrefix(payload, []byte("MPF\x00")) {
			return payload[4:], i + 8, nil
		}
		i += 2 + n
	}
	return nil, 0, errors.New("missing MPF APP2 segment")
}

// parseMPIndex parses the MP Index IFD out of an MP Endian block, honouring the block's
// own byte order and its declared tag, entry and image counts. Every read is bounds
// checked against the block — that is, against the enclosing APP2 segment — so a segment
// that does not contain its own MP Entry data is rejected rather than read past.
func parseMPIndex(mp []byte) ([]mpEntry, error) {
	if len(mp) < 8 {
		return nil, fmt.Errorf("MPF endian block is %d bytes, too short for a TIFF header", len(mp))
	}
	var bo binary.ByteOrder
	switch {
	case mp[0] == 'M' && mp[1] == 'M':
		bo = binary.BigEndian
	case mp[0] == 'I' && mp[1] == 'I':
		bo = binary.LittleEndian
	default:
		return nil, fmt.Errorf("bad MP endian field %q", mp[:2])
	}
	if magic := bo.Uint16(mp[2:]); magic != 0x002A {
		return nil, fmt.Errorf("bad MPF TIFF magic 0x%04X", magic)
	}
	lim := uint64(len(mp))
	ifdOff := uint64(bo.Uint32(mp[4:]))
	if ifdOff+2 > lim {
		return nil, fmt.Errorf("MP index IFD at %d is outside the %d-byte APP2 segment", ifdOff, lim)
	}
	nTags := uint64(bo.Uint16(mp[ifdOff:]))
	if ifdOff+2+nTags*12+4 > lim {
		return nil, fmt.Errorf("MP index IFD of %d tags overruns the %d-byte APP2 segment", nTags, lim)
	}

	var numImages, entryOff, nEntries uint64
	var haveNum, haveEntries bool
	for k := uint64(0); k < nTags; k++ {
		e := mp[ifdOff+2+k*12:]
		tag, typ, count := bo.Uint16(e), bo.Uint16(e[2:]), uint64(bo.Uint32(e[4:]))
		switch tag {
		case tagNumberOfImages:
			// A single SHORT or LONG fits in the 4 value bytes.
			switch {
			case typ == 3 && count == 1:
				numImages, haveNum = uint64(bo.Uint16(e[8:])), true
			case typ == 4 && count == 1:
				numImages, haveNum = uint64(bo.Uint32(e[8:])), true
			}
		case tagMPEntry:
			if count < mpEntrySize || count%mpEntrySize != 0 {
				return nil, fmt.Errorf("MP entry tag declares %d bytes, not a multiple of %d", count, mpEntrySize)
			}
			entryOff, nEntries, haveEntries = uint64(bo.Uint32(e[8:])), count/mpEntrySize, true
		}
	}
	if !haveEntries {
		return nil, errors.New("MPF index carries no MP Entry tag")
	}
	if entryOff+nEntries*mpEntrySize > lim {
		return nil, fmt.Errorf("MP entry data (%d bytes at %d) is outside the %d-byte APP2 segment",
			nEntries*mpEntrySize, entryOff, lim)
	}
	// Both counts are the file's own claims; believe the smaller one.
	if haveNum && numImages < nEntries {
		nEntries = numImages
	}
	out := make([]mpEntry, nEntries)
	for k := range out {
		b := mp[entryOff+uint64(k)*mpEntrySize:]
		out[k] = mpEntry{size: bo.Uint32(b[4:]), offset: bo.Uint32(b[8:])}
	}
	return out, nil
}

// mpfFields records byte offsets (within the MPF APP2 segment) of the MP Endian field and the
// per-image size/offset fields that must be patched once final lengths are known.
type mpfFields struct {
	endianOff                            int
	size0Off, off0Off, size1Off, off1Off int
}

// buildMPF constructs a two-image MPF (Multi-Picture Format) APP2 segment with placeholder
// sizes/offsets, big-endian, per CIPA DC-007. Layout (byte offsets within the segment):
//
//	0   FFE2                marker
//	2   length (=88)
//	4   "MPF\0"
//	8   MP Endian field: "MM" 002A  IFD-offset=8     <- offsets are relative to here
//	16  MP Index IFD: count=3
//	18  entry MPFVersion   (0xB000)
//	30  entry NumberImages (0xB001)=2
//	42  entry MPEntry      (0xB002) -> value offset 50
//	54  next-IFD = 0
//	58  MPEntry[0]: attr,size,offset,dep(2+2)
//	74  MPEntry[1]: attr,size,offset,dep(2+2)
func buildMPF() ([]byte, mpfFields) {
	const (
		endianOff  = 8
		ifdOff     = 16
		mpEntryOff = 58
	)
	seg := make([]byte, 90)
	seg[0], seg[1] = 0xFF, 0xE2
	binary.BigEndian.PutUint16(seg[2:], 88) // length = 90 - 2
	copy(seg[4:], "MPF\x00")

	// MP Endian + TIFF header (big-endian).
	copy(seg[8:], []byte{'M', 'M'})
	binary.BigEndian.PutUint16(seg[10:], 0x002A)
	binary.BigEndian.PutUint32(seg[12:], 8) // first IFD at endian+8

	// MP Index IFD.
	binary.BigEndian.PutUint16(seg[ifdOff:], 3) // 3 entries
	// entry MPFVersion: tag 0xB000 type UNDEFINED(7) count 4 value "0100"
	e := ifdOff + 2
	binary.BigEndian.PutUint16(seg[e:], 0xB000)
	binary.BigEndian.PutUint16(seg[e+2:], 7)
	binary.BigEndian.PutUint32(seg[e+4:], 4)
	copy(seg[e+8:], "0100")
	// entry NumberOfImages: tag 0xB001 type LONG(4) count 1 value 2
	e += 12
	binary.BigEndian.PutUint16(seg[e:], 0xB001)
	binary.BigEndian.PutUint16(seg[e+2:], 4)
	binary.BigEndian.PutUint32(seg[e+4:], 1)
	binary.BigEndian.PutUint32(seg[e+8:], 2)
	// entry MPEntry: tag 0xB002 type UNDEFINED(7) count 32 value=offset(50 rel to endian)
	e += 12
	binary.BigEndian.PutUint16(seg[e:], 0xB002)
	binary.BigEndian.PutUint16(seg[e+2:], 7)
	binary.BigEndian.PutUint32(seg[e+4:], 32)
	binary.BigEndian.PutUint32(seg[e+8:], uint32(mpEntryOff-endianOff)) // = 50
	// next-IFD offset = 0
	binary.BigEndian.PutUint32(seg[54:], 0)

	// MPEntry[0] (primary): representative + MP type "Baseline MP Primary Image".
	binary.BigEndian.PutUint32(seg[mpEntryOff+0:], 0x20030000)
	// size/offset patched later.
	// dependent entries = 0 (already zero).
	// MPEntry[1] (gain map): type undefined.
	binary.BigEndian.PutUint32(seg[mpEntryOff+16+0:], 0x00000000)

	f := mpfFields{
		endianOff: endianOff,
		size0Off:  mpEntryOff + 4,
		off0Off:   mpEntryOff + 8,
		size1Off:  mpEntryOff + 16 + 4,
		off1Off:   mpEntryOff + 16 + 8,
	}
	return seg, f
}
