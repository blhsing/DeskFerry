package flac

import (
	"errors"
	"math/bits"
)

var errShortFrame = errors.New("flac: frame truncated")

// bitWriter appends MSB-first bit fields to a byte slice.
type bitWriter struct {
	buf []byte
	acc uint64 // pending bits are the low n bits
	n   uint
}

// writeBits writes the low n bits of v (n <= 32).
func (w *bitWriter) writeBits(v uint64, n uint) {
	if n == 0 {
		return
	}
	w.acc = w.acc<<n | v&(1<<n-1)
	w.n += n
	for w.n >= 8 {
		w.n -= 8
		w.buf = append(w.buf, byte(w.acc>>w.n))
	}
}

// writeRice writes u with Rice parameter k: u>>k zeros, a one, then the low
// k bits of u.
func (w *bitWriter) writeRice(u uint32, k uint) {
	q := uint(u >> k)
	if q+1+k <= 32 {
		w.writeBits(uint64(1)<<k|uint64(u)&(1<<k-1), q+1+k)
		return
	}
	for q >= 32 {
		w.writeBits(0, 32)
		q -= 32
	}
	w.writeBits(1, q+1)
	w.writeBits(uint64(u), k)
}

// align pads with zero bits to the next byte boundary.
func (w *bitWriter) align() {
	if w.n > 0 {
		w.writeBits(0, 8-w.n)
	}
}

// bitReader reads MSB-first bit fields from a byte slice.
type bitReader struct {
	data []byte
	pos  int // next byte to load
	acc  uint64
	n    uint // valid low bits in acc
}

func (r *bitReader) readBits(n uint) (uint32, error) {
	if n == 0 {
		return 0, nil
	}
	for r.n < n {
		if r.pos >= len(r.data) {
			return 0, errShortFrame
		}
		r.acc = r.acc<<8 | uint64(r.data[r.pos])
		r.pos++
		r.n += 8
	}
	r.n -= n
	return uint32(r.acc>>r.n) & uint32(1<<n-1), nil
}

func (r *bitReader) readSigned(n uint) (int32, error) {
	v, err := r.readBits(n)
	if err != nil || n == 0 {
		return 0, err
	}
	return int32(v<<(32-n)) >> (32 - n), nil
}

// readUnary counts zero bits up to and including the next one bit.
func (r *bitReader) readUnary() (uint32, error) {
	var count uint32
	for {
		if r.n == 0 {
			if r.pos >= len(r.data) {
				return 0, errShortFrame
			}
			r.acc = uint64(r.data[r.pos])
			r.pos++
			r.n = 8
		}
		avail := r.acc & (1<<r.n - 1)
		if avail == 0 {
			count += uint32(r.n)
			r.n = 0
			continue
		}
		length := uint(bits.Len64(avail))
		count += uint32(r.n - length)
		r.n = length - 1
		return count, nil
	}
}

// alignedOffset discards bits up to the next byte boundary and returns the
// number of whole bytes consumed.
func (r *bitReader) alignedOffset() int {
	r.n -= r.n % 8
	return r.pos - int(r.n/8)
}

var (
	crc8Table  [256]uint8
	crc16Table [256]uint16
)

func init() {
	for i := range 256 {
		c8 := uint8(i)
		c16 := uint16(i) << 8
		for range 8 {
			if c8&0x80 != 0 {
				c8 = c8<<1 ^ 0x07
			} else {
				c8 <<= 1
			}
			if c16&0x8000 != 0 {
				c16 = c16<<1 ^ 0x8005
			} else {
				c16 <<= 1
			}
		}
		crc8Table[i] = c8
		crc16Table[i] = c16
	}
}

func crc8(data []byte) uint8 {
	var c uint8
	for _, b := range data {
		c = crc8Table[c^b]
	}
	return c
}

func crc16(data []byte) uint16 {
	var c uint16
	for _, b := range data {
		c = c<<8 ^ crc16Table[byte(c>>8)^b]
	}
	return c
}
