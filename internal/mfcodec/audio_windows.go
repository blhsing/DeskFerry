//go:build windows

package mfcodec

import (
	"errors"
	"fmt"
	"unsafe"
)

// AAC-LC with Media Foundation's built-in encoder and decoder. Frames travel
// as ADTS (a 7-byte header per frame carrying rate and channels), which every
// viewer can decode: Media Foundation, WebCodecs and Android MediaCodec.

var (
	mfMediaTypeAudio      = mustGUID("{73647561-0000-0010-8000-00AA00389B71}")
	mfAudioFormatPCM      = mustGUID("{00000001-0000-0010-8000-00AA00389B71}")
	mfAudioFormatAAC      = mustGUID("{00001610-0000-0010-8000-00AA00389B71}")
	mfMTAudioChannels     = mustGUID("{37e48bf5-645e-4c5b-89de-ada9e29b696a}")
	mfMTAudioRate         = mustGUID("{5faeeae7-0290-4c31-9e8a-c534f68d9dba}")
	mfMTAudioBits         = mustGUID("{f2deb57f-40fa-4764-aa33-ed4f2d1ff669}")
	mfMTAudioAvgBytes     = mustGUID("{1aab75c8-cfef-451c-ab95-ac034b8e1731}")
	mfMTAudioBlockAlign   = mustGUID("{322de230-9eeb-43bd-ab7a-ff412251541d}")
	mfMTAACPayloadType    = mustGUID("{bfbabe79-7434-4d1c-94f0-72a3b9e17188}")
	mfMTAACProfileLevel   = mustGUID("{7632f0e6-9538-4d61-acda-ea29c8c14456}")
	mfMTUserData          = mustGUID("{b6bc765f-4c3b-40a4-bd51-2535b66fe09d}")
	clsidAACEncoder       = mustGUID("{93AF0C51-2275-45d2-A35B-F2BA21CAED00}")
	clsidAACDecoder       = mustGUID("{32d186a7-218f-4c75-8876-dd77273a8999}")
	errUnsupportedAACRate = errors.New("AAC supports 44100 and 48000 Hz here")
)

const attrSetBlob = 26

func setBlob(o *comObject, key GUID, value []byte) error {
	if hr := o.call(attrSetBlob, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&value[0])), uintptr(len(value))); failed(hr) {
		return hrError("SetBlob", hr)
	}
	return nil
}

// adtsRateIndex is the ADTS sampling-frequency index.
func adtsRateIndex(rate int) (int, error) {
	switch rate {
	case 48000:
		return 3, nil
	case 44100:
		return 4, nil
	}
	return 0, errUnsupportedAACRate
}

// ADTSHeader returns the 7-byte header for one raw AAC-LC frame.
func ADTSHeader(rate, channels, payload int) ([]byte, error) {
	index, err := adtsRateIndex(rate)
	if err != nil {
		return nil, err
	}
	length := payload + 7
	return []byte{
		0xFF,
		0xF1,                                // MPEG-4, layer 0, no CRC
		byte(1<<6 | index<<2 | channels>>2), // profile LC (object type 2 - 1)
		byte((channels&3)<<6 | length>>11),
		byte(length >> 3),
		byte((length&7)<<5 | 0x1F),
		0xFC,
	}, nil
}

func audioType(subtype GUID, rate, channels int) (*comObject, error) {
	mediaType, err := newMediaType()
	if err != nil {
		return nil, err
	}
	_ = setGUID(mediaType, mfMTMajorType, mfMediaTypeAudio)
	_ = setGUID(mediaType, mfMTSubtype, subtype)
	_ = setUINT32(mediaType, mfMTAudioRate, uint32(rate))
	_ = setUINT32(mediaType, mfMTAudioChannels, uint32(channels))
	_ = setUINT32(mediaType, mfMTAudioBits, 16)
	return mediaType, nil
}

// AACEncoder encodes 16-bit PCM to ADTS AAC-LC frames.
type AACEncoder struct {
	thread   *thread
	t        *transform
	rate     int
	channels int
	time     int64
}

// NewAACEncoder opens the encoder for rate (44100 or 48000) and 1 or 2
// channels at bitrate bits per second (96000, 128000, 160000 or 192000).
func NewAACEncoder(rate, channels, bitrate int) (*AACEncoder, error) {
	if _, err := adtsRateIndex(rate); err != nil {
		return nil, err
	}
	worker, err := newThread()
	if err != nil {
		return nil, err
	}
	e := &AACEncoder{thread: worker, rate: rate, channels: channels}
	var openErr error
	worker.do(func() { openErr = e.open(bitrate) })
	if openErr != nil {
		worker.stop()
		return nil, openErr
	}
	return e, nil
}

func (e *AACEncoder) open(bitrate int) error {
	var mft *comObject
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidAACEncoder)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&mft))); failed(hr) {
		return hrError("create the AAC encoder", hr)
	}
	e.t = newTransform(mft)
	e.t.outputFloor = 8 << 10
	output, err := audioType(mfAudioFormatAAC, e.rate, e.channels)
	if err != nil {
		return err
	}
	defer output.Release()
	_ = setUINT32(output, mfMTAudioAvgBytes, uint32(bitrate/8))
	_ = setUINT32(output, mfMTAACPayloadType, 0) // raw frames; ADTS headers are added here
	_ = setUINT32(output, mfMTAACProfileLevel, 0x29)
	if hr := mft.call(mftSetOutputType, 0, uintptr(unsafe.Pointer(output)), 0); failed(hr) {
		return hrError("AAC encoder SetOutputType", hr)
	}
	input, err := audioType(mfAudioFormatPCM, e.rate, e.channels)
	if err != nil {
		return err
	}
	defer input.Release()
	_ = setUINT32(input, mfMTAudioBlockAlign, uint32(2*e.channels))
	_ = setUINT32(input, mfMTAudioAvgBytes, uint32(2*e.channels*e.rate))
	if hr := mft.call(mftSetInputType, 0, uintptr(unsafe.Pointer(input)), 0); failed(hr) {
		return hrError("AAC encoder SetInputType", hr)
	}
	e.t.refreshOutputInfo()
	e.t.message(mftMessageNotifyBeginStreaming)
	e.t.message(mftMessageNotifyStartOfStream)
	return nil
}

// Encode feeds PCM and returns the ADTS frames that are ready (often none:
// the encoder needs 1024 samples per frame and has a short delay).
func (e *AACEncoder) Encode(pcm []byte) ([]byte, error) {
	var out []byte
	var err error
	if panicErr := e.thread.do(func() { out, err = e.encode(pcm) }); panicErr != nil {
		return nil, panicErr
	}
	return out, err
}

func (e *AACEncoder) encode(pcm []byte) ([]byte, error) {
	if len(pcm) == 0 {
		return nil, nil
	}
	frames := int64(len(pcm) / (2 * e.channels))
	duration := frames * 10_000_000 / int64(e.rate)
	sample, err := newSample(pcm, e.time, duration)
	if err != nil {
		return nil, err
	}
	defer sample.Release()
	e.time += duration
	var out []byte
	collect := func() error {
		for {
			result, err := e.t.processOutput()
			if errors.Is(err, errNeedMoreInput) {
				return nil
			}
			if err != nil {
				return err
			}
			raw, err := sampleBytes(result)
			result.Release()
			if err != nil {
				return err
			}
			if len(raw) == 0 {
				continue
			}
			header, err := ADTSHeader(e.rate, e.channels, len(raw))
			if err != nil {
				return err
			}
			out = append(out, header...)
			out = append(out, raw...)
		}
	}
	if err := e.t.feed(sample, collect); err != nil {
		return out, err
	}
	return out, collect()
}

// Close releases the encoder.
func (e *AACEncoder) Close() {
	e.thread.do(func() {
		if e.t != nil {
			e.t.release()
		}
	})
	e.thread.stop()
}

// AACDecoder decodes ADTS AAC to 16-bit PCM.
type AACDecoder struct {
	thread   *thread
	t        *transform
	rate     int
	channels int
}

// NewAACDecoder opens the decoder for a stream of rate and channels.
func NewAACDecoder(rate, channels int) (*AACDecoder, error) {
	worker, err := newThread()
	if err != nil {
		return nil, err
	}
	d := &AACDecoder{thread: worker, rate: rate, channels: channels}
	var openErr error
	worker.do(func() { openErr = d.open() })
	if openErr != nil {
		worker.stop()
		return nil, openErr
	}
	return d, nil
}

func (d *AACDecoder) open() error {
	var mft *comObject
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidAACDecoder)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&mft))); failed(hr) {
		return hrError("create the AAC decoder", hr)
	}
	d.t = newTransform(mft)
	d.t.outputFloor = 64 << 10
	input, err := audioType(mfAudioFormatAAC, d.rate, d.channels)
	if err != nil {
		return err
	}
	defer input.Release()
	_ = setUINT32(input, mfMTAACPayloadType, 1) // ADTS
	// HEAACWAVEINFO's tail: payload type 1 (ADTS), profile 0xFE (unknown).
	_ = setBlob(input, mfMTUserData, []byte{1, 0, 0xFE, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	if hr := mft.call(mftSetInputType, 0, uintptr(unsafe.Pointer(input)), 0); failed(hr) {
		return hrError("AAC decoder SetInputType", hr)
	}
	for index := 0; ; index++ {
		var mediaType *comObject
		if hr := mft.call(mftGetOutputAvailableType, 0, uintptr(index), uintptr(unsafe.Pointer(&mediaType))); failed(hr) {
			return hrError("AAC decoder has no 16-bit PCM output", hr)
		}
		subtype, _ := getGUID(mediaType, mfMTSubtype)
		bits, _ := getUINT32(mediaType, mfMTAudioBits)
		if subtype != mfAudioFormatPCM || bits != 16 {
			mediaType.Release()
			continue
		}
		hr := mft.call(mftSetOutputType, 0, uintptr(unsafe.Pointer(mediaType)), 0)
		mediaType.Release()
		if failed(hr) {
			return hrError("AAC decoder SetOutputType", hr)
		}
		break
	}
	d.t.refreshOutputInfo()
	d.t.message(mftMessageNotifyBeginStreaming)
	d.t.message(mftMessageNotifyStartOfStream)
	return nil
}

// Decode feeds ADTS frames and returns the PCM that is ready.
func (d *AACDecoder) Decode(adts []byte) ([]byte, error) {
	var out []byte
	var err error
	if panicErr := d.thread.do(func() { out, err = d.decode(adts) }); panicErr != nil {
		return nil, panicErr
	}
	return out, err
}

func (d *AACDecoder) decode(adts []byte) ([]byte, error) {
	if len(adts) == 0 {
		return nil, nil
	}
	sample, err := newSample(adts, 0, 0)
	if err != nil {
		return nil, err
	}
	defer sample.Release()
	var out []byte
	collect := func() error {
		for {
			result, err := d.t.processOutput()
			if errors.Is(err, errNeedMoreInput) {
				return nil
			}
			if errors.Is(err, errStreamChange) {
				if err := d.t.acceptOutputType(); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			pcm, err := sampleBytes(result)
			result.Release()
			if err != nil {
				return err
			}
			out = append(out, pcm...)
		}
	}
	if err := d.t.feed(sample, collect); err != nil {
		return out, fmt.Errorf("decode AAC: %w", err)
	}
	return out, collect()
}

// Close releases the decoder.
func (d *AACDecoder) Close() {
	d.thread.do(func() {
		if d.t != nil {
			d.t.release()
		}
	})
	d.thread.stop()
}
