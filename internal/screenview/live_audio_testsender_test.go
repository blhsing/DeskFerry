package screenview

// testAudioSender streams test sound to an AudioReceiver as a Work PC's
// runAdaptiveAudio does: every stream stamped, a new stream given the last
// audioPreRoll frames first, and an old stream kept for overlap frames after
// a newer one starts.
type testAudioSender struct {
	add func(record []byte) error
	// before, when set, hears which stream the next record belongs to and
	// its stamp.
	before   func(id uint16, stamp int64)
	overlap  int
	position int64
	history  []byte
	nextID   uint16
	streams  []*testSenderStream
}

type testSenderStream struct {
	id      uint16
	encoder AudioTierEncoder
	stamper *audioStamper
	until   int64 // frame when an old stream stops, or -1
}

func newTestAudioSender(add func([]byte) error, overlap int) *testAudioSender {
	return &testAudioSender{add: add, overlap: overlap}
}

func (s *testAudioSender) send(stream *testSenderStream, records [][]byte) error {
	for _, record := range records {
		if len(record) < 2 {
			continue
		}
		stamp := stream.stamper.stamp(record)
		if s.before != nil {
			s.before(stream.id, stamp)
		}
		if err := s.add(taggedRecord(stream.id, stamp, record)); err != nil {
			return err
		}
	}
	return nil
}

// open starts a stream for tier with encoder and returns its id.
func (s *testAudioSender) open(tier AudioTier, encoder AudioTierEncoder) (uint16, error) {
	s.nextID++
	stream := &testSenderStream{id: s.nextID, encoder: encoder, until: -1,
		stamper: newAudioStamper(tier, encoder, s.position-int64(len(s.history)/4))}
	for _, old := range s.streams {
		if old.until < 0 {
			old.until = s.position + int64(s.overlap)
		}
	}
	s.streams = append(s.streams, stream)
	if err := s.send(stream, encoder.Start()); err != nil {
		return 0, err
	}
	if len(s.history) > 0 {
		records, err := encoder.Encode(s.history)
		if err != nil {
			return 0, err
		}
		if err := s.send(stream, records); err != nil {
			return 0, err
		}
	}
	return stream.id, nil
}

// push encodes the next chunk of 48 kHz stereo PCM on every live stream.
func (s *testAudioSender) push(pcm []byte) error {
	kept := s.streams[:0]
	for _, stream := range s.streams {
		if stream.until >= 0 && s.position >= stream.until {
			stream.encoder.Close()
			continue
		}
		kept = append(kept, stream)
		records, err := stream.encoder.Encode(pcm)
		if err != nil {
			return err
		}
		if err := s.send(stream, records); err != nil {
			return err
		}
	}
	s.streams = kept
	s.position += int64(len(pcm) / 4)
	s.history = append(s.history, pcm...)
	if extra := len(s.history) - audioPreRoll*4; extra > 0 {
		s.history = append(s.history[:0], s.history[extra:]...)
	}
	return nil
}

func (s *testAudioSender) close() {
	for _, stream := range s.streams {
		stream.encoder.Close()
	}
	s.streams = nil
}
