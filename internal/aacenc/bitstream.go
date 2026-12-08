package aacenc

// Bitstream assembly (ISO/IEC 14496-3 4.4.2): one raw_data_block per ADTS
// frame holding a single_channel_element (mono) or a channel_pair_element
// with a common window (stereo), optional fill elements, and END.

const (
	idSCE = 0
	idCPE = 1
	idFIL = 6
	idEND = 7
)

// writeFrame writes the frame quantized by the rate loop, pads it if the
// reservoir is full, and returns it with its ADTS header.
func (e *Encoder) writeFrame() []byte {
	w := &e.bw
	w.reset()
	f := &e.fr
	if e.channels == 1 {
		w.write(idSCE, 3)
		w.write(0, 4) // element_instance_tag
		e.writeICS(e.ch[0], false)
	} else {
		w.write(idCPE, 3)
		w.write(0, 4)
		w.write(1, 1) // common_window
		e.writeICSInfo()
		w.write(uint32(f.msPresent), 2)
		if f.msPresent == 1 {
			for g := 0; g < f.ngroups; g++ {
				for s := 0; s < f.maxSfb; s++ {
					v := uint32(0)
					if f.ms[f.gstart[g]+s] {
						v = 1
					}
					w.write(v, 1)
				}
			}
		}
		e.writeICS(e.ch[0], true)
		e.writeICS(e.ch[1], true)
	}
	used := adtsHeaderBits + (w.bits()+3+7)&^7
	fill := e.rc.commit(used)
	if fill > 0 {
		writeFill(w, fill)
	}
	w.write(idEND, 3)
	w.align()
	payload := w.bytes()
	size := 7 + len(payload)
	// The fill elements' size is only approximately fill bytes; book the rest.
	e.rc.reservoir -= float64(size*8 - used - fill*8)
	out := make([]byte, size)
	putADTSHeader(out, e.rateIndex, e.channels, size)
	copy(out[7:], payload)
	return out
}

// writeICSInfo writes ics_info.
func (e *Encoder) writeICSInfo() {
	w := &e.bw
	f := &e.fr
	w.write(0, 1) // ics_reserved_bit
	w.write(uint32(f.seq), 2)
	w.write(uint32(e.shape), 1)
	if f.seq == eightShort {
		w.write(uint32(f.maxSfb), 4)
		// scale_factor_grouping: bit for window k (1..7) set when k
		// continues the group of window k-1.
		grouping, win := uint32(0), 0
		for g := 0; g < f.ngroups; g++ {
			for k := 0; k < f.glen[g]; k++ {
				if win > 0 {
					grouping <<= 1
					if k > 0 {
						grouping |= 1
					}
				}
				win++
			}
		}
		w.write(grouping, 7)
		return
	}
	w.write(uint32(f.maxSfb), 6)
	w.write(0, 1) // predictor_data_present
}

// writeICS writes an individual_channel_stream.
func (e *Encoder) writeICS(cs *chanState, common bool) {
	w := &e.bw
	f := &e.fr
	w.write(uint32(cs.gain), 8)
	if !common {
		e.writeICSInfo()
	}
	// section_data
	lenBits, escVal := f.lenFields()
	for g := 0; g < f.ngroups; g++ {
		for _, sec := range cs.sects[g] {
			w.write(uint32(sec.book), 4)
			writeSectionLen(w, sec.end-sec.start, lenBits, escVal)
		}
	}
	// scale_factor_data
	last := cs.gain
	for g := 0; g < f.ngroups; g++ {
		for s := 0; s < f.maxSfb; s++ {
			i := f.gstart[g] + s
			if cs.book[i] == zeroHCB {
				continue
			}
			d := cs.sf[i] - last + sfDelta
			w.write(scalefactorCodes[d], uint(scalefactorBits[d]))
			last = cs.sf[i]
		}
	}
	w.write(0, 1) // pulse_data_present
	w.write(0, 1) // tns_data_present
	w.write(0, 1) // gain_control_data_present
	// spectral_data
	for g := 0; g < f.ngroups; g++ {
		for _, sec := range cs.sects[g] {
			if sec.book == zeroHCB {
				continue
			}
			for s := sec.start; s < sec.end; s++ {
				b := f.bands[f.gstart[g]+s]
				writeBand(w, sec.book, cs.q[b.start:b.end])
			}
		}
	}
}

// writeFill writes fill elements totalling about n bytes. Each carries an
// EXT_FILL extension payload: a fill nibble and 0xA5 fill bytes.
func writeFill(w *bitWriter, n int) {
	for n > 0 {
		var count int
		if n-1 < 15 {
			count = n - 1 // 7 header bits + count bytes
			n -= count + 1
		} else {
			count = min(n-2, 15+255-1) // 15 header bits + count bytes
			n -= count + 2
		}
		w.write(idFIL, 3)
		if count < 15 {
			w.write(uint32(count), 4)
		} else {
			w.write(15, 4)
			w.write(uint32(count-15+1), 8)
		}
		if count > 0 {
			w.write(0, 4) // extension_type EXT_FILL
			w.write(0, 4) // fill_nibble
			for i := 1; i < count; i++ {
				w.write(0xA5, 8)
			}
		}
	}
}
