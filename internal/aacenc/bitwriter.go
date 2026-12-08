package aacenc

// bitWriter appends big-endian bit fields to a byte slice, as every AAC
// syntax element is written most significant bit first.
type bitWriter struct {
	buf   []byte
	acc   uint64 // pending bits, right-aligned
	nacc  uint   // number of pending bits in acc (< 8 after each write)
	total int    // bits written so far
}

// write appends the low n bits of v (n <= 32).
func (w *bitWriter) write(v uint32, n uint) {
	if n == 0 {
		return
	}
	w.acc = w.acc<<n | uint64(v)&(1<<n-1)
	w.nacc += n
	w.total += int(n)
	for w.nacc >= 8 {
		w.nacc -= 8
		w.buf = append(w.buf, byte(w.acc>>w.nacc))
	}
}

// bits returns the number of bits written.
func (w *bitWriter) bits() int { return w.total }

// align pads with zero bits to the next byte boundary.
func (w *bitWriter) align() {
	if w.nacc > 0 {
		w.write(0, 8-w.nacc)
	}
}

// bytes returns the written data; call align first.
func (w *bitWriter) bytes() []byte { return w.buf }

// reset empties the writer, keeping its buffer.
func (w *bitWriter) reset() {
	w.buf = w.buf[:0]
	w.acc, w.nacc, w.total = 0, 0, 0
}

// adtsHeaderBits is the size of an ADTS header without CRC.
const adtsHeaderBits = 56

// putADTSHeader writes the 7-byte ADTS header (MPEG-4, no CRC, AAC-LC) for
// a frame of frameBytes bytes including the header.
func putADTSHeader(dst []byte, rateIndex, channels, frameBytes int) {
	const fullness = 0x7FF // "variable rate" marker; decoders ignore it
	dst[0] = 0xFF
	dst[1] = 0xF1 // sync low nibble, ID 0 (MPEG-4), layer 00, protection_absent 1
	dst[2] = byte(1<<6 | rateIndex<<2 | channels>>2)
	dst[3] = byte((channels&3)<<6 | frameBytes>>11)
	dst[4] = byte(frameBytes >> 3)
	dst[5] = byte((frameBytes&7)<<5 | fullness>>6)
	dst[6] = byte((fullness&0x3F)<<2) | 0 // number_of_raw_data_blocks_in_frame - 1 = 0
}
