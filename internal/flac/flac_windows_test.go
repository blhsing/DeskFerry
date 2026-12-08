//go:build windows

package flac

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Conformance against Windows' inbox Media Foundation FLAC decoder. The COM
// plumbing is a minimal copy of internal/mfcodec's, kept here so this
// package stays free of Windows dependencies.

var (
	mfTestPlat            = windows.NewLazySystemDLL("mfplat.dll")
	mfTestOle32           = windows.NewLazySystemDLL("ole32.dll")
	procMFTestStartup     = mfTestPlat.NewProc("MFStartup")
	procMFTestShutdown    = mfTestPlat.NewProc("MFShutdown")
	procMFTestMediaType   = mfTestPlat.NewProc("MFCreateMediaType")
	procMFTestSample      = mfTestPlat.NewProc("MFCreateSample")
	procMFTestMemoryBuf   = mfTestPlat.NewProc("MFCreateMemoryBuffer")
	procMFTestCoInit      = mfTestOle32.NewProc("CoInitializeEx")
	procMFTestCoUninit    = mfTestOle32.NewProc("CoUninitialize")
	procMFTestCoCreate    = mfTestOle32.NewProc("CoCreateInstance")
	mfTestClsidFLACDec    = mfTestGUID("{6B0B3E6B-A2C5-4514-8055-AFE8A95242D9}")
	mfTestIIDTransform    = mfTestGUID("{bf94c121-5b05-4e6f-8000-ba598961414d}")
	mfTestMajorType       = mfTestGUID("{48eba18e-f8c9-4687-bf11-0a74c9f96a8f}")
	mfTestSubtype         = mfTestGUID("{f7e34c9a-42e8-4714-b74b-cb29d72c35e5}")
	mfTestMediaTypeAudio  = mfTestGUID("{73647561-0000-0010-8000-00AA00389B71}")
	mfTestAudioFormatFLAC = mfTestGUID("{0000F1AC-0000-0010-8000-00AA00389B71}")
	mfTestAudioFormatPCM  = mfTestGUID("{00000001-0000-0010-8000-00AA00389B71}")
	mfTestAudioChannels   = mfTestGUID("{37e48bf5-645e-4c5b-89de-ada9e29b696a}")
	mfTestAudioRate       = mfTestGUID("{5faeeae7-0290-4c31-9e8a-c534f68d9dba}")
	mfTestAudioBits       = mfTestGUID("{f2deb57f-40fa-4764-aa33-ed4f2d1ff669}")
)

const (
	mfTestVersion          = 0x00020070
	mfTestHrNeedMoreInput  = 0xC00D6D72
	mfTestHrStreamChange   = 0xC00D6D61
	mfTestHrNotAccepting   = 0xC00D36B5
	mfTestProvidesSamples  = 0x100 | 0x200 // PROVIDES_SAMPLES | CAN_PROVIDE_SAMPLES
	mfTestMsgDrain         = 0x1
	mfTestMsgBeginStream   = 0x10000000
	mfTestMsgEndStreaming  = 0x10000001
	mfTestMsgStartOfStream = 0x10000003
)

func mfTestGUID(text string) windows.GUID {
	guid, err := windows.GUIDFromString(text)
	if err != nil {
		panic(err)
	}
	return guid
}

type mfTestCOM struct{ vtbl *[64]uintptr }

//go:uintptrescapes
func (o *mfTestCOM) call(index int, args ...uintptr) uintptr {
	result, _, _ := syscall.SyscallN(o.vtbl[index], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return result
}

func (o *mfTestCOM) release() {
	if o != nil {
		o.call(2)
	}
}

func mfFailed(hr uintptr) bool { return int32(hr) < 0 }

func mfErr(op string, hr uintptr) error { return fmt.Errorf("%s: HRESULT 0x%08X", op, uint32(hr)) }

// IMFAttributes, IMFTransform, IMFSample and IMFMediaBuffer vtable slots.
const (
	attrGetUINT32            = 7
	attrGetGUID              = 10
	attrSetUINT32            = 21
	attrSetGUID              = 24
	mftGetOutputStreamInfo   = 7
	mftGetOutputAvailType    = 14
	mftSetInputType          = 15
	mftSetOutputType         = 16
	mftProcessMessage        = 23
	mftProcessInput          = 24
	mftProcessOutput         = 25
	sampleSetSampleTime      = 36
	sampleSetSampleDuration  = 38
	sampleConvertToContigous = 41
	sampleAddBuffer          = 42
	bufferLock               = 3
	bufferUnlock             = 4
	bufferSetCurrentLength   = 6
)

func mfSetGUID(o *mfTestCOM, key, value windows.GUID) {
	o.call(attrSetGUID, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&value)))
}

func mfSetUINT32(o *mfTestCOM, key windows.GUID, value uint32) {
	o.call(attrSetUINT32, uintptr(unsafe.Pointer(&key)), uintptr(value))
}

func mfGetGUID(o *mfTestCOM, key windows.GUID) windows.GUID {
	var value windows.GUID
	o.call(attrGetGUID, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&value)))
	return value
}

func mfGetUINT32(o *mfTestCOM, key windows.GUID) uint32 {
	var value uint32
	o.call(attrGetUINT32, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&value)))
	return value
}

// mfSample wraps data (or an empty buffer of size bytes) in an IMFSample.
func mfSample(data []byte, size int, time, duration int64) (*mfTestCOM, error) {
	if data != nil {
		size = len(data)
	}
	var buffer *mfTestCOM
	if hr, _, _ := procMFTestMemoryBuf.Call(uintptr(size), uintptr(unsafe.Pointer(&buffer))); mfFailed(hr) {
		return nil, mfErr("MFCreateMemoryBuffer", hr)
	}
	defer buffer.release()
	if data != nil {
		var pointer *byte
		if hr := buffer.call(bufferLock, uintptr(unsafe.Pointer(&pointer)), 0, 0); mfFailed(hr) {
			return nil, mfErr("Lock", hr)
		}
		copy(unsafe.Slice(pointer, len(data)), data)
		buffer.call(bufferUnlock)
		buffer.call(bufferSetCurrentLength, uintptr(len(data)))
	}
	var sample *mfTestCOM
	if hr, _, _ := procMFTestSample.Call(uintptr(unsafe.Pointer(&sample))); mfFailed(hr) {
		return nil, mfErr("MFCreateSample", hr)
	}
	sample.call(sampleAddBuffer, uintptr(unsafe.Pointer(buffer)))
	sample.call(sampleSetSampleTime, uintptr(time))
	sample.call(sampleSetSampleDuration, uintptr(duration))
	return sample, nil
}

func mfSampleBytes(sample *mfTestCOM) ([]byte, error) {
	var buffer *mfTestCOM
	if hr := sample.call(sampleConvertToContigous, uintptr(unsafe.Pointer(&buffer))); mfFailed(hr) {
		return nil, mfErr("ConvertToContiguousBuffer", hr)
	}
	defer buffer.release()
	var pointer *byte
	var maxLength, length uint32
	if hr := buffer.call(bufferLock, uintptr(unsafe.Pointer(&pointer)), uintptr(unsafe.Pointer(&maxLength)), uintptr(unsafe.Pointer(&length))); mfFailed(hr) {
		return nil, mfErr("Lock", hr)
	}
	defer buffer.call(bufferUnlock)
	if pointer == nil || length == 0 {
		return nil, nil
	}
	return append([]byte(nil), unsafe.Slice(pointer, int(length))...), nil
}

// mfWorker runs calls on one COM-initialized OS thread, with a timeout so a
// hung decoder fails the test instead of blocking it.
type mfWorker struct{ calls chan func() }

func newMFWorker(t *testing.T) *mfWorker {
	w := &mfWorker{calls: make(chan func())}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		procMFTestCoInit.Call(0, 0) // COINIT_MULTITHREADED
		if hr, _, _ := procMFTestStartup.Call(mfTestVersion, 0); mfFailed(hr) {
			ready <- mfErr("MFStartup", hr)
			return
		}
		ready <- nil
		for call := range w.calls {
			call()
		}
		procMFTestShutdown.Call()
		procMFTestCoUninit.Call()
		runtime.UnlockOSThread()
	}()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *mfWorker) do(timeout time.Duration, fn func() error) error {
	done := make(chan error, 1)
	select {
	case w.calls <- func() { done <- fn() }:
	case <-time.After(timeout):
		return errors.New("media foundation thread is stuck")
	}
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return fmt.Errorf("media foundation call did not return within %v", timeout)
	}
}

type mfFLACDecoder struct {
	mft             *mfTestCOM
	providesSamples bool
	outputSize      int
	time            int64
}

func openMFFLACDecoder(rate, channels int) (*mfFLACDecoder, error) {
	var mft *mfTestCOM
	if hr, _, _ := procMFTestCoCreate.Call(uintptr(unsafe.Pointer(&mfTestClsidFLACDec)), 0, 1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&mfTestIIDTransform)), uintptr(unsafe.Pointer(&mft))); mfFailed(hr) {
		return nil, mfErr("create the FLAC decoder", hr)
	}
	d := &mfFLACDecoder{mft: mft}
	var input *mfTestCOM
	if hr, _, _ := procMFTestMediaType.Call(uintptr(unsafe.Pointer(&input))); mfFailed(hr) {
		return nil, mfErr("MFCreateMediaType", hr)
	}
	defer input.release()
	mfSetGUID(input, mfTestMajorType, mfTestMediaTypeAudio)
	mfSetGUID(input, mfTestSubtype, mfTestAudioFormatFLAC)
	mfSetUINT32(input, mfTestAudioRate, uint32(rate))
	mfSetUINT32(input, mfTestAudioChannels, uint32(channels))
	mfSetUINT32(input, mfTestAudioBits, 16)
	if hr := mft.call(mftSetInputType, 0, uintptr(unsafe.Pointer(input)), 0); mfFailed(hr) {
		return nil, mfErr("SetInputType", hr)
	}
	if err := d.setPCMOutput(); err != nil {
		return nil, err
	}
	mft.call(mftProcessMessage, mfTestMsgBeginStream, 0)
	mft.call(mftProcessMessage, mfTestMsgStartOfStream, 0)
	return d, nil
}

func (d *mfFLACDecoder) setPCMOutput() error {
	for index := 0; ; index++ {
		var mediaType *mfTestCOM
		if hr := d.mft.call(mftGetOutputAvailType, 0, uintptr(index), uintptr(unsafe.Pointer(&mediaType))); mfFailed(hr) {
			return mfErr("no 16-bit PCM output type", hr)
		}
		ok := mfGetGUID(mediaType, mfTestSubtype) == mfTestAudioFormatPCM && mfGetUINT32(mediaType, mfTestAudioBits) == 16
		if ok {
			hr := d.mft.call(mftSetOutputType, 0, uintptr(unsafe.Pointer(mediaType)), 0)
			mediaType.release()
			if mfFailed(hr) {
				return mfErr("SetOutputType", hr)
			}
			break
		}
		mediaType.release()
	}
	var info struct{ Flags, Size, Alignment uint32 }
	if hr := d.mft.call(mftGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&info))); !mfFailed(hr) {
		d.providesSamples = info.Flags&mfTestProvidesSamples != 0
		d.outputSize = int(info.Size)
	}
	return nil
}

// collect returns all output that is ready.
func (d *mfFLACDecoder) collect() ([]byte, error) {
	var out []byte
	for {
		var buffer struct {
			StreamID uint32
			_        uint32
			Sample   *mfTestCOM
			Status   uint32
			_        uint32
			Events   *mfTestCOM
		}
		if !d.providesSamples {
			sample, err := mfSample(nil, max(d.outputSize, 256<<10), 0, 0)
			if err != nil {
				return out, err
			}
			buffer.Sample = sample
		}
		var status uint32
		hr := d.mft.call(mftProcessOutput, 0, 1, uintptr(unsafe.Pointer(&buffer)), uintptr(unsafe.Pointer(&status)))
		buffer.Events.release()
		switch {
		case uint32(hr) == mfTestHrNeedMoreInput:
			buffer.Sample.release()
			return out, nil
		case uint32(hr) == mfTestHrStreamChange:
			buffer.Sample.release()
			if err := d.setPCMOutput(); err != nil {
				return out, err
			}
			continue
		case mfFailed(hr):
			buffer.Sample.release()
			return out, mfErr("ProcessOutput", hr)
		case buffer.Sample == nil:
			return out, nil
		}
		pcm, err := mfSampleBytes(buffer.Sample)
		buffer.Sample.release()
		if err != nil {
			return out, err
		}
		out = append(out, pcm...)
	}
}

// feed gives the decoder one input sample and returns the output it made.
func (d *mfFLACDecoder) feed(data []byte, duration int64) ([]byte, error) {
	sample, err := mfSample(data, 0, d.time, duration)
	if err != nil {
		return nil, err
	}
	defer sample.release()
	d.time += duration
	var out []byte
	for range 3 {
		hr := d.mft.call(mftProcessInput, 0, uintptr(unsafe.Pointer(sample)), 0)
		if uint32(hr) == mfTestHrNotAccepting {
			more, err := d.collect()
			out = append(out, more...)
			if err != nil {
				return out, err
			}
			continue
		}
		if mfFailed(hr) {
			return out, mfErr("ProcessInput", hr)
		}
		more, err := d.collect()
		return append(out, more...), err
	}
	return out, errors.New("decoder kept refusing input")
}

func (d *mfFLACDecoder) drain() ([]byte, error) {
	d.mft.call(mftProcessMessage, mfTestMsgDrain, 0)
	return d.collect()
}

func (d *mfFLACDecoder) close() {
	d.mft.call(mftProcessMessage, mfTestMsgEndStreaming, 0)
	d.mft.release()
}

func TestMediaFoundationConformance(t *testing.T) {
	cases := []struct {
		name                      string
		rate, channels, blockSize int
		frames                    int
		rice2                     bool
	}{
		{"48k stereo 960", 48000, 2, 960, 400, false},
		{"48k mono 960", 48000, 1, 960, 200, false},
		{"44.1k stereo 4096", 44100, 2, 4096, 60, false},
		{"22.05k stereo 960", 22050, 2, 960, 100, false},
		{"48k stereo 960 forced RICE2", 48000, 2, 960, 100, true},
	}
	rng := newTestRand(5)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pcm := randomStream(rng, tc.frames, tc.blockSize, tc.channels)
			header, frames := encodeStream(t, tc.rate, tc.channels, tc.blockSize, pcm)
			if tc.rice2 {
				header, frames = encodeForcedRice2(t, tc.rate, tc.channels, tc.blockSize, pcm)
			}

			worker := newMFWorker(t)
			defer close(worker.calls)
			const timeout = 10 * time.Second
			var dec *mfFLACDecoder
			if err := worker.do(timeout, func() (err error) {
				dec, err = openMFFLACDecoder(tc.rate, tc.channels)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			defer worker.do(timeout, func() error { dec.close(); return nil })
			var out []byte
			// The stream header goes in-band, as the first input sample.
			if err := worker.do(timeout, func() error {
				more, err := dec.feed(header, 0)
				out = append(out, more...)
				return err
			}); err != nil {
				t.Fatalf("header: %v", err)
			}
			duration := int64(tc.blockSize) * 10_000_000 / int64(tc.rate)
			for i, frame := range frames {
				if err := worker.do(timeout, func() error {
					more, err := dec.feed(frame, duration)
					out = append(out, more...)
					return err
				}); err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
			}
			if err := worker.do(timeout, func() error {
				more, err := dec.drain()
				out = append(out, more...)
				return err
			}); err != nil {
				t.Fatalf("drain: %v", err)
			}
			got := make([]int16, len(out)/2)
			for i := range got {
				got[i] = int16(uint16(out[2*i]) | uint16(out[2*i+1])<<8)
			}
			for i := range min(len(got), len(pcm)) {
				if got[i] != pcm[i] {
					t.Fatalf("sample %d (frame %d, channel %d): Media Foundation decoded %d, want %d",
						i, i/(tc.blockSize*tc.channels), i%tc.channels, got[i], pcm[i])
				}
			}
			if len(got) != len(pcm) {
				t.Fatalf("Media Foundation decoded %d samples, want %d", len(got), len(pcm))
			}
			t.Logf("%d frames bit-exact through the Media Foundation FLAC decoder", len(frames))
		})
	}
}
