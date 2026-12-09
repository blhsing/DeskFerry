//go:build windows

package winaudio

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// iidIAudioEndpointVolume is the interface that mutes an output and sets its
// master volume.
var iidIAudioEndpointVolume = mustGUID("{5CDF2C82-841E-4546-9722-0CF74078229A}")

// IAudioEndpointVolume methods, after IUnknown's three.
const (
	endpointSetMasterScalar = 7
	endpointGetMasterScalar = 9
	endpointSetMute         = 14
	endpointGetMute         = 15
)

// endpointVolume runs fn with the default output's volume control.
func endpointVolume(fn func(volume *comObject) error) error {
	return endpointVolumeOf("", fn)
}

// endpointVolumeOf runs fn with the volume control of the output whose
// endpoint ID is id, or of the default output for "".
func endpointVolumeOf(id string, fn func(volume *comObject) error) error {
	var err error
	done := make(chan struct{})
	comThread(func() {
		defer close(done)
		e, openErr := enumerator()
		if openErr != nil {
			err = openErr
			return
		}
		defer e.release()
		var device *comObject
		if id == "" {
			var deviceErr error
			if device, deviceErr = defaultDevice(e, eRender); deviceErr != nil {
				err = deviceErr
				return
			}
		} else {
			name, nameErr := windows.UTF16PtrFromString(id)
			if nameErr != nil {
				err = nameErr
				return
			}
			// IMMDeviceEnumerator::GetDevice.
			if hr := e.call(5, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&device))); failed(hr) {
				err = hrError("find the audio output", hr)
				return
			}
		}
		defer device.release()
		var volume *comObject
		if hr := device.call(3, uintptr(unsafe.Pointer(&iidIAudioEndpointVolume)), clsctxAll, 0, uintptr(unsafe.Pointer(&volume))); failed(hr) {
			err = hrError("activate the output's volume control", hr)
			return
		}
		defer volume.release()
		err = fn(volume)
	})
	<-done
	return err
}

// OutputMuted reports whether the default output is muted.
func OutputMuted() (bool, error) {
	var muted int32
	err := endpointVolume(func(volume *comObject) error {
		if hr := volume.call(endpointGetMute, uintptr(unsafe.Pointer(&muted))); failed(hr) {
			return hrError("read the output's mute", hr)
		}
		return nil
	})
	return muted != 0, err
}

// SetOutputMuted mutes or unmutes the default output.
func SetOutputMuted(muted bool) error {
	value := uintptr(0)
	if muted {
		value = 1
	}
	return endpointVolume(func(volume *comObject) error {
		if hr := volume.call(endpointSetMute, value, 0); failed(hr) {
			return hrError("set the output's mute", hr)
		}
		return nil
	})
}

// OutputVolume returns the default output's master volume, 0 to 1.
func OutputVolume() (float32, error) {
	var level float32
	err := endpointVolume(func(volume *comObject) error {
		if hr := volume.call(endpointGetMasterScalar, uintptr(unsafe.Pointer(&level))); failed(hr) {
			return hrError("read the output's volume", hr)
		}
		return nil
	})
	return level, err
}

// SetOutputVolume sets the default output's master volume, 0 to 1.
func SetOutputVolume(level float32) error {
	return endpointVolume(func(volume *comObject) error {
		if hr := volume.call(endpointSetMasterScalar, uintptr(*(*uint32)(unsafe.Pointer(&level))), 0); failed(hr) {
			return hrError("set the output's volume", hr)
		}
		return nil
	})
}

// EndpointMuted reports whether the output with endpoint ID id is muted.
func EndpointMuted(id string) (bool, error) {
	var muted int32
	err := endpointVolumeOf(id, func(volume *comObject) error {
		if hr := volume.call(endpointGetMute, uintptr(unsafe.Pointer(&muted))); failed(hr) {
			return hrError("read the output's mute", hr)
		}
		return nil
	})
	return muted != 0, err
}

// SetEndpointMuted mutes or unmutes the output with endpoint ID id. Muting
// silences the speakers but not loopback capture of that output.
func SetEndpointMuted(id string, muted bool) error {
	value := uintptr(0)
	if muted {
		value = 1
	}
	return endpointVolumeOf(id, func(volume *comObject) error {
		if hr := volume.call(endpointSetMute, value, 0); failed(hr) {
			return hrError("set the output's mute", hr)
		}
		return nil
	})
}
