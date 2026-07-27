package ultrahdr

// scanSegments walks a JPEG's marker chain from SOI and calls fn for every length-prefixed
// marker segment, passing the marker byte and the whole segment (FF, marker, length, payload).
// It stops early when fn returns false, and stops on its own at SOS or EOI — everything a
// caller here cares about (APP1/APP2 metadata) is required to precede the scan.
//
// Malformed input ends the walk rather than raising: the callers are inspectors, and a file
// that cannot be walked simply has no segments to report.
func scanSegments(jpg []byte, fn func(marker byte, seg []byte) bool) {
	if len(jpg) < 4 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		return
	}
	i := 2
	for i+1 < len(jpg) {
		if jpg[i] != 0xFF {
			return
		}
		marker := jpg[i+1]
		switch {
		case marker == 0xFF: // fill byte
			i++
			continue
		case marker == 0xD9, marker == 0xDA: // EOI, or the start of the scan
			return
		case marker == 0x01, marker >= 0xD0 && marker <= 0xD7: // standalone, no payload
			i += 2
			continue
		}
		if i+4 > len(jpg) {
			return
		}
		n := int(jpg[i+2])<<8 | int(jpg[i+3])
		if n < 2 || i+2+n > len(jpg) {
			return
		}
		if !fn(marker, jpg[i:i+2+n]) {
			return
		}
		i += 2 + n
	}
}

// findXMPPacket returns the XMP packet from a JPEG's APP1 segment, or nil.
func findXMPPacket(jpg []byte) []byte {
	var packet []byte
	scanSegments(jpg, func(marker byte, seg []byte) bool {
		if isXMPSeg(seg, marker) {
			packet = seg[4+len(xmpHeader):]
			return false
		}
		return true
	})
	return packet
}
