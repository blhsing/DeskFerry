//go:build windows

package screenview

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A screen session's clipboard channel reaches its capture helper over two
// one-way local pipes named after the session's clipboard token: the Work
// agent writes what the viewer sends into "-up" and reads what the helper
// sends from "-down". Two pipes, because one synchronous pipe handle cannot
// read and write at the same time. Only LocalSystem and the helper's own
// account may open them, and remote clients are refused.

func clipboardPipeName(token, direction string) string {
	return `\\.\pipe\DeskFerryClipboard-` + token + "-" + direction
}

const (
	pipeRejectRemoteClients = 0x00000008
	pipeUnlimitedInstances  = 255
)

func clipboardPipeSecurity() (*windows.SecurityAttributes, error) {
	sddl := "D:P(A;;GA;;;SY)"
	if token := windows.GetCurrentProcessToken(); token != 0 {
		if user, err := token.GetTokenUser(); err == nil {
			if sid := user.User.Sid.String(); sid != "S-1-5-18" {
				sddl += "(A;;GA;;;" + sid + ")"
			}
		}
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, nil
}

func createClipboardPipe(name string, inbound bool, sa *windows.SecurityAttributes) (windows.Handle, error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	access := uint32(windows.PIPE_ACCESS_OUTBOUND)
	if inbound {
		access = windows.PIPE_ACCESS_INBOUND
	}
	return windows.CreateNamedPipe(path, access, windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|pipeRejectRemoteClients,
		pipeUnlimitedInstances, 1<<20, 1<<20, 0, sa)
}

type pipePair struct {
	up, down *os.File
	once     sync.Once
}

func (p *pipePair) Read(b []byte) (int, error)  { return p.up.Read(b) }
func (p *pipePair) Write(b []byte) (int, error) { return p.down.Write(b) }
func (p *pipePair) Close() error {
	p.once.Do(func() {
		_ = windows.DisconnectNamedPipe(windows.Handle(p.up.Fd()))
		_ = windows.DisconnectNamedPipe(windows.Handle(p.down.Fd()))
		p.up.Close()
		p.down.Close()
	})
	return nil
}

// ListenClipboardPipes serves a screen session's clipboard channel on its
// local pipes, calling serve for each connection, until stop is called.
func ListenClipboardPipes(token string, serve func(io.ReadWriteCloser)) (stop func(), err error) {
	sa, err := clipboardPipeSecurity()
	if err != nil {
		return nil, err
	}
	upName, downName := clipboardPipeName(token, "up"), clipboardPipeName(token, "down")
	var stopped atomic.Bool
	create := func() (*pipePair, error) {
		up, err := createClipboardPipe(upName, true, sa)
		if err != nil {
			return nil, err
		}
		down, err := createClipboardPipe(downName, false, sa)
		if err != nil {
			windows.CloseHandle(up)
			return nil, err
		}
		return &pipePair{up: os.NewFile(uintptr(up), upName), down: os.NewFile(uintptr(down), downName)}, nil
	}
	first, err := create()
	if err != nil {
		return nil, fmt.Errorf("create the clipboard pipes: %w", err)
	}
	var mu sync.Mutex
	var waiting *pipePair = first
	go func() {
		pair := first
		for !stopped.Load() {
			upErr := windows.ConnectNamedPipe(windows.Handle(pair.up.Fd()), nil)
			downErr := error(nil)
			if upErr == nil || errors.Is(upErr, windows.ERROR_PIPE_CONNECTED) {
				downErr = windows.ConnectNamedPipe(windows.Handle(pair.down.Fd()), nil)
			}
			if stopped.Load() {
				pair.Close()
				return
			}
			if (upErr != nil && !errors.Is(upErr, windows.ERROR_PIPE_CONNECTED)) || (downErr != nil && !errors.Is(downErr, windows.ERROR_PIPE_CONNECTED)) {
				pair.Close()
			} else {
				go serve(pair)
			}
			next, err := create()
			if err != nil {
				return
			}
			mu.Lock()
			pair, waiting = next, next
			mu.Unlock()
		}
	}()
	return func() {
		if stopped.Swap(true) {
			return
		}
		// Wake the pending ConnectNamedPipe calls by connecting to them.
		for _, name := range []string{upName, downName} {
			if conn, err := openClipboardPipe(name, name == upName, 200*time.Millisecond); err == nil {
				windows.CloseHandle(conn)
			}
		}
		mu.Lock()
		pair := waiting
		mu.Unlock()
		if pair != nil {
			pair.Close()
		}
	}, nil
}

func openClipboardPipe(name string, write bool, wait time.Duration) (windows.Handle, error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	access := uint32(windows.GENERIC_READ)
	if write {
		access = windows.GENERIC_WRITE
	}
	deadline := time.Now().Add(wait)
	for {
		handle, err := windows.CreateFile(path, access, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err == nil {
			return handle, nil
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || time.Now().After(deadline) {
			return 0, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

type clientPipePair struct {
	up, down *os.File
}

func (p *clientPipePair) Read(b []byte) (int, error)  { return p.down.Read(b) }
func (p *clientPipePair) Write(b []byte) (int, error) { return p.up.Write(b) }
func (p *clientPipePair) Close() error {
	p.up.Close()
	p.down.Close()
	return nil
}

// DialClipboardPipes connects the Work agent to a screen session's clipboard
// channel by its token.
func DialClipboardPipes(token string) (io.ReadWriteCloser, error) {
	if !validClipboardToken(token) || strings.ContainsAny(token, `\/`) {
		return nil, errors.New("invalid clipboard token")
	}
	up, err := openClipboardPipe(clipboardPipeName(token, "up"), true, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("the screen session for this clipboard channel is gone: %w", err)
	}
	down, err := openClipboardPipe(clipboardPipeName(token, "down"), false, 3*time.Second)
	if err != nil {
		windows.CloseHandle(up)
		return nil, fmt.Errorf("open the clipboard channel: %w", err)
	}
	return &clientPipePair{up: os.NewFile(uintptr(up), "clipboard-up"), down: os.NewFile(uintptr(down), "clipboard-down")}, nil
}
