package screenview

import (
	"encoding/binary"
	"errors"

	"deskferry/internal/flac"
)

// flacBlock is the FLAC block size: 20 ms at 48 kHz, so the lossless tier
// adds no more delay than the others.
const flacBlock = 960

// flacTierEncoder encodes the lossless tier: a config record, then one
// record per FLAC frame.
type flacTierEncoder struct {
	encoder *flac.Encoder
	pending []int16
}

func newFLACTierEncoder(tier AudioTier) (AudioTierEncoder, error) {
	encoder, err := flac.NewEncoder(tier.Rate, tier.Channels, flacBlock)
	if err != nil {
		return nil, err
	}
	return &flacTierEncoder{encoder: encoder}, nil
}

func (e *flacTierEncoder) Start() [][]byte {
	return [][]byte{append([]byte{AudioTagFLACConfig}, e.encoder.Header()...)}
}

func (e *flacTierEncoder) Encode(pcm []byte) ([][]byte, error) {
	for i := 0; i+1 < len(pcm); i += 2 {
		e.pending = append(e.pending, int16(binary.LittleEndian.Uint16(pcm[i:])))
	}
	var records [][]byte
	block := flacBlock * 2
	for len(e.pending) >= block {
		frame, err := e.encoder.AppendFrame([]byte{AudioTagFLAC}, e.pending[:block])
		if err != nil {
			return records, err
		}
		records = append(records, frame)
		e.pending = e.pending[block:]
	}
	if len(e.pending) == 0 {
		e.pending = nil
	}
	return records, nil
}

func (e *flacTierEncoder) Close() {}

// FLACStreamDecoder decodes the lossless tier for AudioReceiver.
type FLACStreamDecoder struct {
	decoder *flac.Decoder
	rate    int
	chans   int
}

// NewFLACStreamDecoder opens a decoder from a FLAC config record's data.
func NewFLACStreamDecoder(config []byte) (*FLACStreamDecoder, error) {
	decoder, err := flac.NewDecoder(config)
	if err != nil {
		return nil, err
	}
	info := decoder.Info()
	return &FLACStreamDecoder{decoder: decoder, rate: info.SampleRate, chans: info.Channels}, nil
}

// Decode decodes one FLAC frame; config records yield nothing.
func (d *FLACStreamDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	switch tag {
	case AudioTagFLACConfig:
		return nil, d.rate, d.chans, nil
	case AudioTagFLAC:
		samples, err := d.decoder.Decode(data)
		if err != nil {
			return nil, 0, 0, err
		}
		return samplesToBytes(samples), d.rate, d.chans, nil
	}
	return nil, 0, 0, errAudioFormat(tag)
}

func (d *FLACStreamDecoder) Close() {}

// ADTSFormat reads the sample rate and channels from an ADTS header.
func ADTSFormat(adts []byte) (rate, channels int, err error) {
	if len(adts) < 7 || adts[0] != 0xFF || adts[1]&0xF0 != 0xF0 {
		return 0, 0, errors.New("not an ADTS frame")
	}
	rates := []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
	index := int(adts[2]>>2) & 0x0F
	if index >= len(rates) {
		return 0, 0, errors.New("unknown ADTS sample rate")
	}
	channels = int(adts[2]&1)<<2 | int(adts[3]>>6)
	if channels == 0 {
		return 0, 0, errors.New("ADTS frame without a channel layout")
	}
	return rates[index], channels, nil
}
