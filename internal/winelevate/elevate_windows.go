//go:build windows

// Package winelevate runs a program with administrator rights through the
// normal UAC prompt and waits for it to finish.
package winelevate

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrDeclined means the person at the PC declined the UAC prompt.
var ErrDeclined = errors.New("the administrator approval (UAC prompt) was declined")

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
)

// shellExecuteInfo mirrors SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	size          uint32
	mask          uint32
	window        uintptr
	verb          *uint16
	file          *uint16
	parameters    *uint16
	directory     *uint16
	show          int32
	instApp       uintptr
	idList        uintptr
	class         *uint16
	keyClass      uintptr
	hotKey        uint32
	iconOrMonitor uintptr
	process       windows.Handle
}

var procShellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// IsElevated reports whether this process already has administrator rights.
func IsElevated() bool {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

// QuoteArgs joins arguments into a Windows command line.
func QuoteArgs(args []string) string {
	out := ""
	for index, arg := range args {
		if index > 0 {
			out += " "
		}
		out += syscall.EscapeArg(arg)
	}
	return out
}

// RunAndWait starts file with args through the "runas" verb, which shows the
// UAC prompt, waits until it exits or ctx ends, and returns its exit code.
func RunAndWait(ctx context.Context, file string, args []string, dir string) (uint32, error) {
	verb, _ := windows.UTF16PtrFromString("runas")
	filePtr, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return 0, err
	}
	params, err := windows.UTF16PtrFromString(QuoteArgs(args))
	if err != nil {
		return 0, err
	}
	var dirPtr *uint16
	if dir != "" {
		dirPtr, _ = windows.UTF16PtrFromString(dir)
	}
	info := shellExecuteInfo{mask: seeMaskNoCloseProcess | seeMaskNoAsync, verb: verb, file: filePtr, parameters: params, directory: dirPtr, show: windows.SW_HIDE}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, callErr := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return 0, ErrDeclined
		}
		return 0, fmt.Errorf("request administrator approval: %w", callErr)
	}
	if info.process == 0 {
		return 0, errors.New("the elevated process did not start")
	}
	defer windows.CloseHandle(info.process)
	for {
		event, err := windows.WaitForSingleObject(info.process, 250)
		if err != nil {
			return 0, err
		}
		if event == windows.WAIT_OBJECT_0 {
			break
		}
		if ctx.Err() != nil {
			// The elevated process keeps running to completion.
			return 0, fmt.Errorf("stopped waiting for the elevated process: %w", ctx.Err())
		}
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.process, &code); err != nil {
		return 0, err
	}
	return code, nil
}
