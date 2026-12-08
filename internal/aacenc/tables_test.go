package aacenc

import (
	"math"
	"testing"
)

// checkPrefixCode verifies a Huffman code is prefix-free and complete
// (Kraft sum exactly 1).
func checkPrefixCode(t *testing.T, name string, codes []uint32, bits []uint8) {
	t.Helper()
	kraft := 0.0
	for i := range codes {
		if codes[i]>>bits[i] != 0 {
			t.Fatalf("%s: code %d (%#x) wider than %d bits", name, i, codes[i], bits[i])
		}
		kraft += math.Ldexp(1, -int(bits[i]))
		for j := range codes {
			if i == j || bits[j] < bits[i] {
				continue
			}
			if codes[j]>>(bits[j]-bits[i]) == codes[i] {
				t.Fatalf("%s: code %d is a prefix of code %d", name, i, j)
			}
		}
	}
	if math.Abs(kraft-1) > 1e-12 {
		t.Fatalf("%s: Kraft sum %v, want 1", name, kraft)
	}
}

func TestHuffmanTables(t *testing.T) {
	checkPrefixCode(t, "scalefactor", scalefactorCodes[:], scalefactorBits[:])
	if scalefactorBits[sfDelta] != 1 {
		t.Fatal("scalefactor delta 0 should be the 1-bit code")
	}
	sizes := []int{81, 81, 81, 81, 81, 81, 64, 64, 169, 169, 289}
	for i, cb := range spectrumCodebooks {
		if len(cb.Codes) != sizes[i] || len(cb.Bits) != sizes[i] {
			t.Fatalf("codebook %d has %d/%d entries, want %d", i+1, len(cb.Codes), len(cb.Bits), sizes[i])
		}
		codes := make([]uint32, len(cb.Codes))
		for j, c := range cb.Codes {
			codes[j] = uint32(c)
		}
		checkPrefixCode(t, "codebook", codes, cb.Bits)
	}
}

func TestBandTables(t *testing.T) {
	for i := range swbOffsetLong {
		long, short := swbOffsetLong[i], swbOffsetShort[i]
		if len(long) != numSWBLong[i]+1 || long[len(long)-1] != 1024 {
			t.Fatalf("index %d: bad long band table", i)
		}
		if len(short) != numSWBShort[i]+1 || short[len(short)-1] != 128 {
			t.Fatalf("index %d: bad short band table", i)
		}
		for j := 1; j < len(long); j++ {
			if long[j] <= long[j-1] || (long[j]-long[j-1])%4 != 0 {
				t.Fatalf("index %d: long band %d not increasing in steps of 4", i, j)
			}
		}
		for j := 1; j < len(short); j++ {
			if short[j] <= short[j-1] || (short[j]-short[j-1])%4 != 0 {
				t.Fatalf("index %d: short band %d not increasing in steps of 4", i, j)
			}
		}
	}
}

// Escape coding round trip: the bits writeBand emits match bandBits.
func TestBandBitsMatchWriter(t *testing.T) {
	q := []int32{0, 1, -1, 2, 15, -16, 17, 8191, -8191, 300, 0, 0, 3, -4, 12, -7}
	for book := 1; book <= escHCB; book++ {
		lav := spectrumCodebooks[book-1].LAV
		if book == escHCB {
			lav = maxQuant
		}
		vals := make([]int32, len(q))
		for i, v := range q {
			vals[i] = int32(max(-lav, min(lav, int(v))))
			if !spectrumCodebooks[book-1].Signed && book != escHCB {
				vals[i] = int32(max(-lav, min(lav, int(v))))
			}
		}
		var w bitWriter
		writeBand(&w, book, vals)
		if got, want := w.bits(), bandBits(book, vals); got != want {
			t.Fatalf("book %d: wrote %d bits, counted %d", book, got, want)
		}
	}
}
