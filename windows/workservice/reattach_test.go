//go:build windows

package workservice

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestReattachWaitsForRemoteDesktop(t *testing.T) {
	sessions := func(states ...uint32) []windows.WTS_SESSION_INFO {
		list := []windows.WTS_SESSION_INFO{{SessionID: 0, State: windows.WTSDisconnected}, {SessionID: 2, State: windows.WTSDisconnected}, {SessionID: 65536, State: windows.WTSListen}}
		for i, state := range states {
			list = append(list, windows.WTS_SESSION_INFO{SessionID: uint32(3 + i), State: state})
		}
		return list
	}
	// Left disconnected for a while with nothing else going on: reattach.
	if reason, _ := reattachBlocked(sessions(), 1, 2, 5*time.Minute, true); reason != "" {
		t.Fatalf("blocked: %s", reason)
	}
	// The sign-in console can stay connected long after RDP disconnects.
	console := windows.WTS_SESSION_INFO{SessionID: 1, State: windows.WTSConnected}
	if reason, _ := reattachBlocked(append(sessions(), console), 1, 2, 5*time.Minute, true); reason != "" {
		t.Fatalf("idle console blocked reattachment: %s", reason)
	}
	if reason, _ := reattachBlocked(append(sessions(), console), 0xffffffff, 2, 5*time.Minute, true); reason == "" {
		t.Fatal("ignored a connected session without a known console")
	}
	// An RDP sign-in in progress (session 3 connecting or signed in).
	for _, state := range []uint32{windows.WTSConnectQuery, windows.WTSConnected, windows.WTSActive} {
		if reason, _ := reattachBlocked(append(sessions(state), console), 1, 2, 5*time.Minute, true); !strings.Contains(reason, "Remote Desktop") {
			t.Fatalf("state %d: %q", state, reason)
		}
	}
	// Just disconnected, or when is unknown: wait.
	if reason, wait := reattachBlocked(append(sessions(), console), 1, 2, 12*time.Second, true); !strings.Contains(reason, "just closed") || wait != 48*time.Second {
		t.Fatalf("recent: %q, wait %s", reason, wait)
	}
	if reason, _ := reattachBlocked(sessions(), 1, 2, 0, false); reason == "" {
		t.Fatal("unknown disconnect time allowed")
	}
}

// TestSessionDisconnectedForReads checks the WTSINFO layout against this
// PC's own session.
func TestSessionDisconnectedForReads(t *testing.T) {
	id := windows.WTSGetActiveConsoleSessionId()
	if id == 0xffffffff {
		t.Skip("no console session")
	}
	since, known := sessionDisconnectedFor(id)
	t.Logf("console session %d: disconnected %v ago (known %t)", id, since, known)
	if known && (since < 0 || since > 365*24*time.Hour) {
		t.Fatalf("implausible disconnect time %v", since)
	}
}

// The services session is always "disconnected" but has no desktop.
func TestServicesSessionIsNotACandidate(t *testing.T) {
	sessions := []windows.WTS_SESSION_INFO{{SessionID: 0, State: windows.WTSDisconnected}, {SessionID: 1, State: windows.WTSConnected}, {SessionID: 2, State: windows.WTSDisconnected}}
	if got := orderedDisconnectedSessionIDs(1, sessions); len(got) != 1 || got[0] != 2 {
		t.Fatalf("candidates = %v", got)
	}
}
