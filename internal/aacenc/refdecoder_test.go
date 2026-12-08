package aacenc

import (
	"errors"
	"fmt"
	"math"
)

// refDecoder is a minimal AAC-LC decoder for this encoder's streams (SCE/CPE,
// long and short windows, mid/side, fill elements; no TNS, pulse, intensity
// or PNS), written straight from ISO/IEC 14496-3 to cross-check the
// bitstream writer independently of an external decoder.
type refDecoder struct {
	rateIndex, channels int
	overlap             [2][]float64
	prevShape           [2]int
	prevSeq             [2]int
}

type bitReader struct {
	data []byte
	pos  int
}

func (r *bitReader) read(n int) (uint32, error) {
	v := uint32(0)
	for i := 0; i < n; i++ {
		if r.pos >= len(r.data)*8 {
			return 0, errors.New("read past end of frame")
		}
		bit := r.data[r.pos/8] >> (7 - r.pos%8) & 1
		v = v<<1 | uint32(bit)
		r.pos++
	}
	return v, nil
}

func (r *bitReader) huff(codes []uint32, bits []uint8) (int, error) {
	code, n := uint32(0), uint8(0)
	for n < 20 {
		b, err := r.read(1)
		if err != nil {
			return 0, err
		}
		code = code<<1 | b
		n++
		for i := range codes {
			if bits[i] == n && codes[i] == code {
				return i, nil
			}
		}
	}
	return 0, errors.New("invalid Huffman code")
}

type refICS struct {
	seq, shape, maxSfb int
	glen               []int
	gain               int
	book               [][]int // [group][sfb]
	sf                 [][]int
	spec               [1024]float64 // window-major (de-interleaved)
}

func newRefDecoder(rateIndex, channels int) *refDecoder {
	d := &refDecoder{rateIndex: rateIndex, channels: channels}
	for c := range d.overlap {
		d.overlap[c] = make([]float64, 1024)
	}
	return d
}

// decode returns 1024 interleaved samples per channel for one ADTS frame.
func (d *refDecoder) decode(frame []byte) ([]float64, error) {
	if len(frame) < 7 || frame[0] != 0xFF || frame[1]&0xF0 != 0xF0 {
		return nil, errors.New("bad ADTS header")
	}
	r := &bitReader{data: frame[7:]}
	var ics [2]*refICS
	var ms [][]bool
	for {
		id, err := r.read(3)
		if err != nil {
			return nil, err
		}
		switch id {
		case idSCE:
			r.read(4)
			ics[0] = &refICS{}
			if err := d.readICS(r, ics[0], false); err != nil {
				return nil, fmt.Errorf("SCE: %w", err)
			}
		case idCPE:
			r.read(4)
			common, _ := r.read(1)
			if common != 1 {
				return nil, errors.New("CPE without common window")
			}
			info := &refICS{}
			if err := d.readICSInfo(r, info); err != nil {
				return nil, err
			}
			msPresent, _ := r.read(2)
			ms = make([][]bool, len(info.glen))
			for g := range ms {
				ms[g] = make([]bool, info.maxSfb)
				for s := range ms[g] {
					switch msPresent {
					case 1:
						v, _ := r.read(1)
						ms[g][s] = v == 1
					case 2:
						ms[g][s] = true
					}
				}
			}
			for c := 0; c < 2; c++ {
				x := *info
				ics[c] = &x
				if err := d.readICS(r, ics[c], true); err != nil {
					return nil, fmt.Errorf("CPE channel %d: %w", c, err)
				}
			}
		case idFIL:
			count, _ := r.read(4)
			if count == 15 {
				esc, _ := r.read(8)
				count += esc - 1
			}
			for i := uint32(0); i < count; i++ {
				r.read(8)
			}
		case idEND:
			goto done
		default:
			return nil, fmt.Errorf("unexpected element %d", id)
		}
	}
done:
	if (len(frame)-7)*8-r.pos >= 8 {
		return nil, fmt.Errorf("%d bits left after END", (len(frame)-7)*8-r.pos)
	}
	if ms != nil {
		d.applyMS(ics[0], ics[1], ms)
	}
	out := make([]float64, 1024*d.channels)
	for c := 0; c < d.channels; c++ {
		pcm := d.synthesize(c, ics[c])
		for i, v := range pcm {
			out[i*d.channels+c] = v
		}
	}
	return out, nil
}

func (d *refDecoder) readICSInfo(r *bitReader, ics *refICS) error {
	if v, _ := r.read(1); v != 0 {
		return errors.New("ics_reserved_bit set")
	}
	seq, _ := r.read(2)
	shape, _ := r.read(1)
	ics.seq, ics.shape = int(seq), int(shape)
	if ics.seq == eightShort {
		m, _ := r.read(4)
		grouping, _ := r.read(7)
		ics.maxSfb = int(m)
		ics.glen = []int{1}
		for w := 1; w < 8; w++ {
			if grouping>>(7-w)&1 == 1 {
				ics.glen[len(ics.glen)-1]++
			} else {
				ics.glen = append(ics.glen, 1)
			}
		}
		if ics.maxSfb > len(swbOffsetShort[d.rateIndex])-1 {
			return errors.New("max_sfb too large")
		}
		return nil
	}
	m, _ := r.read(6)
	ics.maxSfb = int(m)
	ics.glen = []int{1}
	if p, _ := r.read(1); p != 0 {
		return errors.New("predictor data present")
	}
	if ics.maxSfb > len(swbOffsetLong[d.rateIndex])-1 {
		return errors.New("max_sfb too large")
	}
	return nil
}

func (d *refDecoder) readICS(r *bitReader, ics *refICS, common bool) error {
	gain, _ := r.read(8)
	ics.gain = int(gain)
	if !common {
		if err := d.readICSInfo(r, ics); err != nil {
			return err
		}
	}
	offsets := swbOffsetLong[d.rateIndex]
	lenBits, escVal := 5, uint32(31)
	if ics.seq == eightShort {
		offsets = swbOffsetShort[d.rateIndex]
		lenBits, escVal = 3, 7
	}
	ng := len(ics.glen)
	ics.book = make([][]int, ng)
	ics.sf = make([][]int, ng)
	for g := 0; g < ng; g++ {
		ics.book[g] = make([]int, ics.maxSfb)
		ics.sf[g] = make([]int, ics.maxSfb)
		for k := 0; k < ics.maxSfb; {
			book, _ := r.read(4)
			if book == 12 || book == 13 || book == 14 || book == 15 {
				return fmt.Errorf("reserved/intensity/noise codebook %d", book)
			}
			length := 0
			for {
				inc, err := r.read(lenBits)
				if err != nil {
					return err
				}
				length += int(inc)
				if inc != escVal {
					break
				}
			}
			if k+length > ics.maxSfb {
				return errors.New("section past max_sfb")
			}
			for i := 0; i < length; i++ {
				ics.book[g][k+i] = int(book)
			}
			k += length
		}
	}
	sf := ics.gain
	for g := 0; g < ng; g++ {
		for s := 0; s < ics.maxSfb; s++ {
			if ics.book[g][s] == zeroHCB {
				continue
			}
			idx, err := r.huff(scalefactorCodes[:], scalefactorBits[:])
			if err != nil {
				return err
			}
			sf += idx - sfDelta
			if sf < 0 || sf > 255 {
				return fmt.Errorf("scalefactor %d out of range", sf)
			}
			ics.sf[g][s] = sf
		}
	}
	for _, name := range []string{"pulse", "tns", "gain control"} {
		if v, _ := r.read(1); v != 0 {
			return fmt.Errorf("%s data present", name)
		}
	}
	// Spectral data, group-interleaved, then de-interleaved into windows.
	win := 0
	for g := 0; g < ng; g++ {
		for s := 0; s < ics.maxSfb; s++ {
			book := ics.book[g][s]
			width := int(offsets[s+1] - offsets[s])
			for k := 0; k < ics.glen[g]; k++ {
				base := (win+k)*128 + int(offsets[s])
				if ics.seq != eightShort {
					base = int(offsets[s])
				}
				if book == zeroHCB {
					continue
				}
				cb := &spectrumCodebooks[book-1]
				codes := make([]uint32, len(cb.Codes))
				for i, c := range cb.Codes {
					codes[i] = uint32(c)
				}
				for i := 0; i < width; i += cb.Dim {
					idx, err := r.huff(codes, cb.Bits)
					if err != nil {
						return err
					}
					vals := make([]int, cb.Dim)
					if cb.Dim == 4 {
						vals[0], vals[1], vals[2], vals[3] = idx/27, idx/9%3, idx/3%3, idx%3
					} else {
						mod := cb.LAV + 1
						if cb.Signed {
							mod = 9
						}
						vals[0], vals[1] = idx/mod, idx%mod
					}
					for j := range vals {
						if cb.Signed {
							if cb.Dim == 4 {
								vals[j]--
							} else {
								vals[j] -= 4
							}
						}
					}
					if !cb.Signed {
						for j := range vals {
							if vals[j] != 0 {
								if b, _ := r.read(1); b == 1 {
									vals[j] = -vals[j]
								}
							}
						}
					}
					if book == escHCB {
						for j := range vals {
							if a := iabs(vals[j]); a == escLimit {
								n := 0
								for {
									b, err := r.read(1)
									if err != nil {
										return err
									}
									if b == 0 {
										break
									}
									n++
								}
								word, _ := r.read(n + 4)
								v := 1<<(n+4) + int(word)
								if vals[j] < 0 {
									v = -v
								}
								vals[j] = v
							}
						}
					}
					gainF := math.Pow(2, 0.25*float64(ics.sf[g][s]-sfOffset))
					for j, v := range vals {
						a := math.Pow(math.Abs(float64(v)), 4.0/3) * gainF
						if v < 0 {
							a = -a
						}
						ics.spec[base+i+j] = a
					}
				}
			}
		}
		win += ics.glen[g]
	}
	return nil
}

func (d *refDecoder) applyMS(a, b *refICS, ms [][]bool) {
	offsets := swbOffsetLong[d.rateIndex]
	if a.seq == eightShort {
		offsets = swbOffsetShort[d.rateIndex]
	}
	win := 0
	for g, glen := range a.glen {
		for s := 0; s < a.maxSfb; s++ {
			if !ms[g][s] {
				continue
			}
			for k := 0; k < glen; k++ {
				base := (win + k) * 128
				if a.seq != eightShort {
					base = 0
				}
				for i := int(offsets[s]); i < int(offsets[s+1]); i++ {
					m, sd := a.spec[base+i], b.spec[base+i]
					a.spec[base+i], b.spec[base+i] = m+sd, m-sd
				}
			}
		}
		win += glen
	}
}

// synthesize runs the IMDCT, windowing and overlap-add for channel c.
func (d *refDecoder) synthesize(c int, ics *refICS) []float64 {
	windows := longWindows(ics.shape)
	out := make([]float64, 2048)
	if ics.seq == eightShort {
		for w := 0; w < 8; w++ {
			rec := directIMDCT(ics.spec[w*128 : (w+1)*128])
			for i := range rec {
				out[shortStart+128*w+i] += rec[i] * windows[eightShort][i]
			}
		}
	} else {
		rec := fastIMDCT(ics.spec[:])
		for i := range rec {
			out[i] = rec[i] * windows[ics.seq][i]
		}
	}
	pcm := make([]float64, 1024)
	for i := range pcm {
		pcm[i] = out[i] + d.overlap[c][i]
	}
	copy(d.overlap[c], out[1024:])
	return pcm
}

// fastIMDCT is the IMDCT via the cosine matrix computed once per size.
var imdctMatrix = map[int][]float64{}

func fastIMDCT(spec []float64) []float64 {
	m := len(spec)
	n := 2 * m
	mat, ok := imdctMatrix[m]
	if !ok {
		mat = make([]float64, n*m)
		n0 := (float64(n)/2 + 1) / 2
		for i := 0; i < n; i++ {
			for k := 0; k < m; k++ {
				mat[i*m+k] = math.Cos(2 * math.Pi / float64(n) * (float64(i) + n0) * (float64(k) + 0.5))
			}
		}
		imdctMatrix[m] = mat
	}
	out := make([]float64, n)
	for i := range out {
		s := 0.0
		row := mat[i*m : (i+1)*m]
		for k, v := range spec {
			if v != 0 {
				s += v * row[k]
			}
		}
		out[i] = 2 / float64(n) * s
	}
	return out
}
