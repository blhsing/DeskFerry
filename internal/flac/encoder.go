package flac

import (
	"encoding/binary"
	"fmt"
	"math/bits"
)

const (
	maxFixedOrder     = 4
	maxPartitionOrder = 4
	maxPartitions     = 1 << maxPartitionOrder
	maxRiceParam      = 14 // RICE: 4-bit parameters, 15 escapes
	maxRice2Param     = 30 // RICE2: 5-bit parameters, 31 escapes
)

const (
	kindConstant = iota
	kindVerbatim
	kindFixed
)

// subframePlan is the cheapest encoding found for one channel signal.
type subframePlan struct {
	kind      int
	order     int
	bits      int // total subframe size in bits
	porder    int
	rice2     bool
	params    [maxPartitions]uint8
	escWidths [maxPartitions]uint8 // nonzero: escaped partition of this width
}

// Encoder encodes 16-bit interleaved PCM in fixed-size blocks. It is not
// safe for concurrent use.
type Encoder struct {
	rate, channels, blockSize int
	frame                     uint32

	rateCode   uint8
	rateExtra  []byte
	blockCode  uint8
	blockExtra []byte

	// signals holds left, right, side (left-right) and mid ((left+right)>>1);
	// a mono stream uses only the first.
	signals [4][]int32
	// residuals[c][o] is signal c's fixed-order-o residual (valid from o on);
	// residuals[c][0] is the signal itself.
	residuals [4][maxFixedOrder + 1][]int32
	plans     [4]subframePlan
	// assignment is the planned frame's channel assignment and chosen the
	// signal coded in each subframe (-1: none).
	assignment uint8
	chosen     [2]int
	trial      subframePlan
	sums       [maxPartitions][maxRice2Param + 1]uint64
	counts     [maxPartitions]int
	maxU       [maxPartitions]uint32
	folded     []uint32
	w          bitWriter
}

// NewEncoder returns an encoder for sampleRate Hz, 1 or 2 channels and
// blocks of blockSize samples per channel.
func NewEncoder(sampleRate, channels, blockSize int) (*Encoder, error) {
	if err := checkFormat(sampleRate, channels); err != nil {
		return nil, err
	}
	if blockSize < MinBlockSize || blockSize > MaxBlockSize {
		return nil, fmt.Errorf("flac: block size %d outside %d..%d", blockSize, MinBlockSize, MaxBlockSize)
	}
	e := &Encoder{rate: sampleRate, channels: channels, blockSize: blockSize}
	e.rateCode, e.rateExtra = sampleRateField(sampleRate)
	e.blockCode, e.blockExtra = blockSizeField(blockSize)
	e.folded = make([]uint32, blockSize)
	signals := 1
	if channels == 2 {
		signals = 4
	}
	for c := range signals {
		e.signals[c] = make([]int32, blockSize)
		e.residuals[c][0] = e.signals[c]
		for o := 1; o <= maxFixedOrder; o++ {
			e.residuals[c][o] = make([]int32, blockSize)
		}
	}
	return e, nil
}

// BlockSize returns the samples per channel in each frame.
func (e *Encoder) BlockSize() int { return e.blockSize }

// Header returns "fLaC" and a STREAMINFO block marked as the last metadata
// block. Total samples, frame sizes and the MD5 signature are 0 (unknown).
func (e *Encoder) Header() []byte {
	h := make([]byte, 4+4+34)
	copy(h, "fLaC")
	h[4] = 0x80 // last metadata block, type STREAMINFO
	h[7] = 34
	b := h[8:]
	binary.BigEndian.PutUint16(b[0:], uint16(e.blockSize))
	binary.BigEndian.PutUint16(b[2:], uint16(e.blockSize))
	packed := uint64(e.rate)<<44 | uint64(e.channels-1)<<41 | uint64(bitsPerSample-1)<<36
	binary.BigEndian.PutUint64(b[10:], packed)
	return h
}

// Encode encodes exactly BlockSize()*channels interleaved samples as one
// complete FLAC frame.
func (e *Encoder) Encode(pcm []int16) ([]byte, error) {
	return e.AppendFrame(nil, pcm)
}

// AppendFrame is Encode appending the frame to dst. With a dst of enough
// capacity it does not allocate.
func (e *Encoder) AppendFrame(dst []byte, pcm []int16) ([]byte, error) {
	n := e.blockSize
	if len(pcm) != n*e.channels {
		return dst, fmt.Errorf("flac: got %d samples, want %d", len(pcm), n*e.channels)
	}
	e.planFrame(pcm)
	return e.writeFrame(dst), nil
}

// planFrame loads one block and chooses the channel assignment and every
// subframe's coding.
func (e *Encoder) planFrame(pcm []int16) {
	n := e.blockSize
	assignment := uint8(0)
	chosen := [2]int{0, -1} // signal index per subframe
	if e.channels == 1 {
		left := e.signals[0]
		for i := range n {
			left[i] = int32(pcm[i])
		}
		e.analyze(0, bitsPerSample)
	} else {
		left, right, side, mid := e.signals[0], e.signals[1], e.signals[2], e.signals[3]
		for i := range n {
			l, r := int32(pcm[2*i]), int32(pcm[2*i+1])
			left[i], right[i] = l, r
			side[i] = l - r
			mid[i] = (l + r) >> 1
		}
		e.analyze(0, bitsPerSample)
		e.analyze(1, bitsPerSample)
		e.analyze(2, bitsPerSample+1)
		e.analyze(3, bitsPerSample)
		l, r, s, m := e.plans[0].bits, e.plans[1].bits, e.plans[2].bits, e.plans[3].bits
		assignment, chosen = 1, [2]int{0, 1} // independent
		best := l + r
		if l+s < best {
			best, assignment, chosen = l+s, 8, [2]int{0, 2}
		}
		if s+r < best {
			best, assignment, chosen = s+r, 9, [2]int{2, 1}
		}
		if m+s < best {
			assignment, chosen = 10, [2]int{3, 2}
		}
	}
	e.assignment, e.chosen = assignment, chosen
}

// writeFrame appends the planned frame to dst.
func (e *Encoder) writeFrame(dst []byte) []byte {
	assignment, chosen := e.assignment, e.chosen
	e.w = bitWriter{buf: dst}
	w := &e.w
	start := len(w.buf)
	// Sync code, fixed blocking; block size and rate codes; channel
	// assignment and sample size 16 bits (code 4).
	w.buf = append(w.buf, 0xFF, 0xF8, e.blockCode<<4|e.rateCode, assignment<<4|0x4<<1)
	w.buf = appendUTF8(w.buf, e.frame)
	w.buf = append(w.buf, e.blockExtra...)
	w.buf = append(w.buf, e.rateExtra...)
	w.buf = append(w.buf, crc8(w.buf[start:]))
	for _, c := range chosen {
		if c < 0 {
			break
		}
		width := uint(bitsPerSample)
		if c == 2 {
			width++ // the side channel needs one more bit
		}
		e.writeSubframe(c, width)
	}
	w.align()
	sum := crc16(w.buf[start:])
	w.buf = append(w.buf, byte(sum>>8), byte(sum))
	e.frame = (e.frame + 1) & 0x7FFFFFFF
	out := w.buf
	e.w.buf = nil
	return out
}

// appendUTF8 appends v in FLAC's extended UTF-8 coding (up to 31 bits).
func appendUTF8(dst []byte, v uint32) []byte {
	if v < 0x80 {
		return append(dst, byte(v))
	}
	extra := 1 // continuation bytes
	for limit := uint32(0x800); v >= limit && extra < 5; limit <<= 5 {
		extra++
	}
	dst = append(dst, byte(0xFF<<(7-extra))|byte(v>>(6*extra)))
	for i := extra - 1; i >= 0; i-- {
		dst = append(dst, 0x80|byte(v>>(6*i))&0x3F)
	}
	return dst
}

// analyze finds the cheapest subframe for signal c at width bits per sample.
func (e *Encoder) analyze(c int, width int) {
	x := e.signals[c]
	n := len(x)
	plan := &e.plans[c]
	constant := true
	for _, v := range x[1:] {
		if v != x[0] {
			constant = false
			break
		}
	}
	if constant {
		*plan = subframePlan{kind: kindConstant, bits: 8 + width}
		return
	}
	*plan = subframePlan{kind: kindVerbatim, bits: 8 + n*width}
	trial := &e.trial
	for order := 0; order <= maxFixedOrder && order < n; order++ {
		if order > 0 {
			prev, res := e.residuals[c][order-1], e.residuals[c][order]
			for i := order; i < n; i++ {
				res[i] = prev[i] - prev[i-1]
			}
		}
		trial.kind = kindFixed
		trial.order = order
		trial.bits = 8 + order*width + e.planResidual(trial, e.residuals[c][order], order)
		if trial.bits < plan.bits {
			*plan = *trial
		}
	}
}

// planResidual chooses the partition order, coding method and per-partition
// parameters that code res[order:] in the fewest bits, stores them in plan
// and returns that size including the residual section's header.
func (e *Encoder) planResidual(plan *subframePlan, res []int32, order int) int {
	n := len(res)
	top := 0
	for p := 1; p <= maxPartitionOrder; p++ {
		if n%(1<<p) != 0 || n>>p <= order {
			break
		}
		top = p
	}
	// Rice coding with parameter k costs count*(k+1) + sum(u>>k) bits for
	// the zigzag-folded residuals u. That cost is convex in k, and its
	// minimum lies between the smallest k with 3*count<<k > sum(u) and the
	// smallest k with count<<k >= sum(u). A coarser partition's mean lies
	// between its halves' means, so the union of the finest partitions'
	// windows holds every partition order's optimum; only that window of
	// sums is computed. RICE (parameters up to 14) also needs k = 14 when
	// the window lies above it.
	size := n >> top
	kLo, kHi := maxRice2Param, 0
	for j := range 1 << top {
		from, end := j*size, (j+1)*size
		if j == 0 {
			from = order
		}
		var orU uint32
		var total uint64
		folded := e.folded[from:end]
		for i, r := range res[from:end] {
			u := uint32(r<<1) ^ uint32(r>>31)
			folded[i] = u
			orU |= u
			total += uint64(u)
		}
		count := uint64(end - from)
		e.counts[j] = end - from
		e.maxU[j] = orU // has the same bit length as the largest value
		lo, hi := 0, 0
		for 3*count<<lo <= total {
			lo++
		}
		for count<<hi < total {
			hi++
		}
		kLo, kHi = min(kLo, lo), max(kHi, hi)
	}
	kHi = min(kHi, maxRice2Param)
	kLo = min(kLo, kHi)
	extra := kLo > maxRiceParam
	for j := range 1 << top {
		from, end := j*size, (j+1)*size
		if j == 0 {
			from = order
		}
		sums := &e.sums[j]
		for k := kLo; k <= kHi; k++ {
			sums[k] = 0
		}
		sums[maxRiceParam] = 0
		for _, u := range e.folded[from:end] {
			v := uint64(u >> kLo)
			for k := kLo; k <= kHi; k++ {
				sums[k] += v
				v >>= 1
			}
			if extra {
				sums[maxRiceParam] += uint64(u >> maxRiceParam)
			}
		}
	}
	best := -1
	var params, escWidths [2][maxPartitions]uint8
	for p := top; p >= 0; p-- {
		if p < top {
			// Merge pairs of partitions into the next coarser order.
			for j := range 1 << p {
				a, b := &e.sums[2*j], &e.sums[2*j+1]
				for k := kLo; k <= kHi; k++ {
					a[k] += b[k]
				}
				if extra {
					a[maxRiceParam] += b[maxRiceParam]
				}
				e.sums[j] = *a
				e.counts[j] = e.counts[2*j] + e.counts[2*j+1]
				e.maxU[j] = e.maxU[2*j] | e.maxU[2*j+1]
			}
		}
		totals := [2]int{6, 6} // coding method (2 bits) + partition order (4 bits)
		for j := range 1 << p {
			count := e.counts[j]
			escWidth := max(bits.Len32(e.maxU[j]), 1)
			escBits := 5 + count*escWidth
			bestK := [2]int{0, 0}
			bestCost := [2]int{-1, -1}
			try := func(k int) {
				cost := count*(k+1) + int(e.sums[j][k])
				for m, limit := range [2]int{maxRiceParam, maxRice2Param} {
					if k <= limit && (bestCost[m] < 0 || cost < bestCost[m]) {
						bestK[m], bestCost[m] = k, cost
					}
				}
			}
			for k := kLo; k <= kHi; k++ {
				try(k)
			}
			if extra {
				try(maxRiceParam)
			}
			for m, paramBits := range [2]int{4, 5} {
				params[m][j], escWidths[m][j] = uint8(bestK[m]), 0
				if bestCost[m] <= escBits {
					totals[m] += paramBits + bestCost[m]
				} else {
					escWidths[m][j] = uint8(escWidth)
					totals[m] += paramBits + escBits
				}
			}
		}
		for m := range totals {
			if best < 0 || totals[m] < best {
				best = totals[m]
				plan.porder, plan.rice2 = p, m == 1
				plan.params, plan.escWidths = params[m], escWidths[m]
			}
		}
	}
	return best
}

// writeSubframe writes signal c's planned subframe at width bits per sample.
func (e *Encoder) writeSubframe(c int, width uint) {
	w := &e.w
	plan := &e.plans[c]
	x := e.signals[c]
	switch plan.kind {
	case kindConstant:
		w.writeBits(0x00, 8)
		w.writeBits(uint64(uint32(x[0])), width)
	case kindVerbatim:
		w.writeBits(0x02, 8)
		for _, v := range x {
			w.writeBits(uint64(uint32(v)), width)
		}
	default:
		order := plan.order
		w.writeBits(uint64(0x08|order)<<1, 8)
		for _, v := range x[:order] {
			w.writeBits(uint64(uint32(v)), width)
		}
		res := e.residuals[c][order]
		paramBits, escape := uint(4), uint64(15)
		if plan.rice2 {
			w.writeBits(1, 2)
			paramBits, escape = 5, 31
		} else {
			w.writeBits(0, 2)
		}
		w.writeBits(uint64(plan.porder), 4)
		size := len(x) >> plan.porder
		for j := range 1 << plan.porder {
			from := j * size
			if j == 0 {
				from = order
			}
			part := res[from : (j+1)*size]
			if esc := uint(plan.escWidths[j]); esc != 0 {
				w.writeBits(escape, paramBits)
				w.writeBits(uint64(esc), 5)
				for _, r := range part {
					w.writeBits(uint64(uint32(r)), esc)
				}
				continue
			}
			k := uint(plan.params[j])
			w.writeBits(uint64(k), paramBits)
			for _, r := range part {
				w.writeRice(uint32(r<<1)^uint32(r>>31), k)
			}
		}
	}
}
