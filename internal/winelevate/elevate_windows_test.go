//go:build windows

package winelevate

import (
	"testing"
	"unsafe"
)

func TestShellExecuteInfoMatchesWindowsLayout(t *testing.T) {
	// SHELLEXECUTEINFOW is 112 bytes on 64-bit and 60 bytes on 32-bit Windows.
	want := uintptr(112)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		want = 60
	}
	if got := unsafe.Sizeof(shellExecuteInfo{}); got != want {
		t.Fatalf("shellExecuteInfo is %d bytes, want %d", got, want)
	}
}

func TestQuoteArgs(t *testing.T) {
	if got := QuoteArgs([]string{"-cli-action", "configure", `C:\Program Files\x`, `a"b`}); got != `-cli-action configure "C:\Program Files\x" a\"b` {
		t.Fatalf("QuoteArgs = %s", got)
	}
}
