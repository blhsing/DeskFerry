package flac

import (
	"errors"
	"fmt"
)

// Decoder decodes 16-bit, 1- or 2-channel FLAC frames: any subframe type
// (constant, verbatim, fixed, LPC), wasted bits, any channel assignment and
// fixed or variable blocking. It is not safe for concurrent use.
type Decoder struct {
	info    StreamInfo
	signals [2][]int32
}

// NewDecoder parses a stream header ("fLaC" and its metadata blocks).
func NewDecoder(header []byte) (*Decoder, error) {
	info, _, err := ParseHeader(header)
	if err != nil {
		return nil, err
	}
	if err := checkFormat(info.SampleRate, info.Channels); err != nil {
		return nil, err
	}
	if info.BitsPerSample != bitsPerSample {
		return nil, fmt.Errorf("flac: %d bits per sample unsupported (16 only)", info.BitsPerSample)
	}
	return &Decoder{info: info}, nil
}

// Info returns the stream's STREAMINFO.
func (d *Decoder) Info() StreamInfo { return d.info }

// Decode decodes one complete frame to interleaved PCM.
func (d *Decoder) Decode(frame []byte) ([]int16, error) {
	return d.AppendDecode(nil, frame)
}

// AppendDecode is Decode appending the samples to dst.
func (d *Decoder) AppendDecode(dst []int16, frame []byte) ([]int16, error) {
	if len(frame) < 6 || frame[0] != 0xFF || frame[1]&0xFE != 0xF8 {
		return dst, errors.New("flac: missing frame sync code")
	}
	blockCode, rateCode := frame[2]>>4, frame[2]&0xF
	assignment, sizeCode := frame[3]>>4, frame[3]>>1&7
	if frame[3]&1 != 0 {
		return dst, errors.New("flac: reserved frame header bit set")
	}
	pos := 4
	// Frame or sample number, in extended UTF-8; only its length matters.
	lead := frame[pos]
	extra := 0
	for lead&(0x80>>extra) != 0 {
		extra++
	}
	if extra == 1 || extra > 7 {
		return dst, errors.New("flac: bad frame number")
	}
	if extra > 1 {
		extra--
	}
	pos += 1 + extra
	readField := func(size int) (int, error) {
		if len(frame) < pos+size {
			return 0, errShortFrame
		}
		v := 0
		for _, b := range frame[pos : pos+size] {
			v = v<<8 | int(b)
		}
		pos += size
		return v, nil
	}
	var blockSize int
	var err error
	switch {
	case blockCode == 0:
		return dst, errors.New("flac: reserved block size code")
	case blockCode == 1:
		blockSize = 192
	case blockCode <= 5:
		blockSize = 576 << (blockCode - 2)
	case blockCode == 6:
		blockSize, err = readField(1)
		blockSize++
	case blockCode == 7:
		blockSize, err = readField(2)
		blockSize++
	default:
		blockSize = 256 << (blockCode - 8)
	}
	if err != nil {
		return dst, err
	}
	switch rateCode {
	case 0xC:
		_, err = readField(1)
	case 0xD, 0xE:
		_, err = readField(2)
	case 0xF:
		err = errors.New("flac: invalid sample rate code")
	}
	if err != nil {
		return dst, err
	}
	if len(frame) < pos+1 {
		return dst, errShortFrame
	}
	if crc8(frame[:pos]) != frame[pos] {
		return dst, errors.New("flac: frame header CRC mismatch")
	}
	pos++
	switch sizeCode {
	case 0:
	case 4:
	default:
		return dst, fmt.Errorf("flac: sample size code %d unsupported (16-bit only)", sizeCode)
	}
	channels := int(assignment) + 1
	if assignment >= 8 {
		if assignment > 10 {
			return dst, errors.New("flac: reserved channel assignment")
		}
		channels = 2
	}
	if channels != d.info.Channels {
		return dst, fmt.Errorf("flac: frame has %d channels, stream %d", channels, d.info.Channels)
	}

	r := bitReader{data: frame[pos:]}
	for c := range channels {
		if cap(d.signals[c]) < blockSize {
			d.signals[c] = make([]int32, blockSize)
		}
		d.signals[c] = d.signals[c][:blockSize]
		width := uint(bitsPerSample)
		if (assignment == 8 && c == 1) || (assignment == 9 && c == 0) || (assignment == 10 && c == 1) {
			width++
		}
		if err := decodeSubframe(&r, d.signals[c], width); err != nil {
			return dst, fmt.Errorf("flac: channel %d: %w", c, err)
		}
	}
	end := pos + r.alignedOffset()
	if len(frame) < end+2 {
		return dst, errShortFrame
	}
	if sum := crc16(frame[:end]); frame[end] != byte(sum>>8) || frame[end+1] != byte(sum) {
		return dst, errors.New("flac: frame CRC mismatch")
	}

	a := d.signals[0]
	if channels == 1 {
		for _, v := range a {
			dst = append(dst, int16(v))
		}
		return dst, nil
	}
	b := d.signals[1]
	for i := range blockSize {
		left, right := a[i], b[i]
		switch assignment {
		case 8: // left, side
			right = left - b[i]
		case 9: // side, right
			left = a[i] + right
		case 10: // mid, side
			mid := a[i]<<1 | b[i]&1
			left = (mid + b[i]) >> 1
			right = (mid - b[i]) >> 1
		}
		dst = append(dst, int16(left), int16(right))
	}
	return dst, nil
}

func decodeSubframe(r *bitReader, x []int32, width uint) error {
	header, err := r.readBits(8)
	if err != nil {
		return err
	}
	if header&0x80 != 0 {
		return errors.New("subframe padding bit set")
	}
	kind := header >> 1 & 0x3F
	wasted := uint(0)
	if header&1 != 0 {
		count, err := r.readUnary()
		if err != nil {
			return err
		}
		wasted = uint(count) + 1
		if wasted >= width {
			return errors.New("too many wasted bits")
		}
		width -= wasted
	}
	n := len(x)
	switch {
	case kind == 0:
		v, err := r.readSigned(width)
		if err != nil {
			return err
		}
		for i := range x {
			x[i] = v
		}
	case kind == 1:
		for i := range x {
			if x[i], err = r.readSigned(width); err != nil {
				return err
			}
		}
	case kind >= 8 && kind <= 12:
		order := int(kind - 8)
		if order > n {
			return errors.New("predictor order exceeds block size")
		}
		for i := range order {
			if x[i], err = r.readSigned(width); err != nil {
				return err
			}
		}
		if err := decodeResidual(r, x, order); err != nil {
			return err
		}
		switch order {
		case 1:
			for i := 1; i < n; i++ {
				x[i] += x[i-1]
			}
		case 2:
			for i := 2; i < n; i++ {
				x[i] += 2*x[i-1] - x[i-2]
			}
		case 3:
			for i := 3; i < n; i++ {
				x[i] += 3*x[i-1] - 3*x[i-2] + x[i-3]
			}
		case 4:
			for i := 4; i < n; i++ {
				x[i] += 4*x[i-1] - 6*x[i-2] + 4*x[i-3] - x[i-4]
			}
		}
	case kind >= 32:
		order := int(kind-32) + 1
		if order > n {
			return errors.New("predictor order exceeds block size")
		}
		for i := range order {
			if x[i], err = r.readSigned(width); err != nil {
				return err
			}
		}
		precision, err := r.readBits(4)
		if err != nil {
			return err
		}
		if precision == 15 {
			return errors.New("invalid LPC precision")
		}
		shift, err := r.readSigned(5)
		if err != nil {
			return err
		}
		if shift < 0 {
			return errors.New("negative LPC shift")
		}
		var coefs [32]int64
		for j := range order {
			c, err := r.readSigned(uint(precision) + 1)
			if err != nil {
				return err
			}
			coefs[j] = int64(c)
		}
		if err := decodeResidual(r, x, order); err != nil {
			return err
		}
		for i := order; i < n; i++ {
			var sum int64
			for j := range order {
				sum += coefs[j] * int64(x[i-j-1])
			}
			x[i] += int32(sum >> shift)
		}
	default:
		return fmt.Errorf("reserved subframe type %d", kind)
	}
	if wasted > 0 {
		for i := range x {
			x[i] <<= wasted
		}
	}
	return nil
}

// decodeResidual reads the residual section into x[order:].
func decodeResidual(r *bitReader, x []int32, order int) error {
	method, err := r.readBits(2)
	if err != nil {
		return err
	}
	if method > 1 {
		return errors.New("reserved residual coding method")
	}
	paramBits, escape := uint(4), uint32(15)
	if method == 1 {
		paramBits, escape = 5, 31
	}
	porder, err := r.readBits(4)
	if err != nil {
		return err
	}
	n := len(x)
	parts := 1 << porder
	if n%parts != 0 {
		return errors.New("block size not divisible by partition count")
	}
	size := n / parts
	if size < order {
		return errors.New("partition smaller than predictor order")
	}
	i := order
	for j := range parts {
		end := (j + 1) * size
		k, err := r.readBits(paramBits)
		if err != nil {
			return err
		}
		if k == escape {
			raw, err := r.readBits(5)
			if err != nil {
				return err
			}
			for ; i < end; i++ {
				if x[i], err = r.readSigned(uint(raw)); err != nil {
					return err
				}
			}
			continue
		}
		for ; i < end; i++ {
			q, err := r.readUnary()
			if err != nil {
				return err
			}
			low, err := r.readBits(uint(k))
			if err != nil {
				return err
			}
			u := q<<k | low
			x[i] = int32(u>>1) ^ -int32(u&1)
		}
	}
	return nil
}
