package screenview

// Every tagged audio record is stamped with the moment of the Work PC's sound
// its decoded output starts at, in 48 kHz frames, so a viewer switching
// between tiers lines the streams up by their stamps rather than by their
// sound. A stream's first decoded sample is its first input frame minus the
// encoder's delay; each record then advances by the samples it decodes to.

// audioPreRoll is how much of the sound before a switch a new stream is
// given first (100 ms), so its codec has warmed up by the switch point.
const audioPreRoll = 4800

// AudioDelayer is implemented by tier encoders whose decoded output is
// delayed: Delay48 is how many 48 kHz frames come out of a standard decoder
// before the first input frame (DeskFerry's AAC encoder's priming frame).
type AudioDelayer interface {
	Delay48() int
}

// AudioRecordCounter is implemented by tier encoders whose records are not
// FLAC frames or ADTS AAC: RecordFrames48 is how many 48 kHz frames a record
// decodes to. Tests' stand-in codecs use it.
type AudioRecordCounter interface {
	RecordFrames48(record []byte) int
}

// audioStamper stamps one stream's records.
type audioStamper struct {
	tier    AudioTier
	counter AudioRecordCounter
	next    int64
}

// newAudioStamper starts a stream whose first input frame is the Work PC's
// frame first.
func newAudioStamper(tier AudioTier, encoder AudioTierEncoder, first int64) *audioStamper {
	delay := 0
	if delayer, ok := encoder.(AudioDelayer); ok {
		delay = delayer.Delay48()
	}
	counter, _ := encoder.(AudioRecordCounter)
	return &audioStamper{tier: tier, counter: counter, next: first - int64(delay)}
}

// stamp returns record's stamp and advances past the sound it decodes to.
func (s *audioStamper) stamp(record []byte) int64 {
	stamp := s.next
	if s.counter != nil {
		s.next += int64(s.counter.RecordFrames48(record))
	} else {
		s.next += int64(recordFrames48(s.tier, record))
	}
	return stamp
}

// recordFrames48 is how many 48 kHz frames a record decodes to.
func recordFrames48(tier AudioTier, record []byte) int {
	if len(record) == 0 {
		return 0
	}
	samples := 0
	switch record[0] {
	case AudioTagFLAC:
		samples = flacBlock
	case AudioTagAAC:
		for data := record[1:]; len(data) >= 7; {
			n := int(data[3]&3)<<11 | int(data[4])<<3 | int(data[5])>>5
			if n < 7 || n > len(data) {
				break
			}
			samples += 1024
			data = data[n:]
		}
	}
	return samples * AudioOutputRate / tier.Rate
}
