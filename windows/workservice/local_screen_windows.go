//go:build windows

package workservice

import (
	"context"
	"log"
	"net"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"deskferry/internal/localscreen"
	"deskferry/internal/tunnel"
)

// localScreenSessionLimit bounds concurrent local screen sessions; each runs
// its own capture helper.
const localScreenSessionLimit = 4

// startLocalScreen offers this PC's screen to local programs (an AI agent
// started with -agent-mcp -local) over a named pipe, without a relay. The
// pipe carries the same live protocol, capture helper and sharing banner as
// relay sessions and obeys the same screen-view and screen-control settings.
// A failure to create the pipe is logged and leaves the relay services
// untouched.
func startLocalScreen(ctx context.Context, cfg config) {
	limiter := make(chan struct{}, localScreenSessionLimit)
	err := localscreen.Listen(ctx, localscreen.PipeName, func(conn net.Conn, client localscreen.Client) {
		serveLocalScreen(ctx, cfg, conn, client, limiter)
	})
	if err != nil {
		log.Printf("local screen pipe unavailable; relay sessions are not affected: %v", err)
		return
	}
	log.Printf("local screen pipe ready name=%s screen_view=%t screen_control=%t", localscreen.PipeName, cfg.ScreenView, cfg.ScreenControl)
}

func serveLocalScreen(ctx context.Context, cfg config, conn net.Conn, client localscreen.Client, limiter chan struct{}) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	refuse := func(code, message string) {
		_ = localscreen.WriteReply(conn, localscreen.Reply{Code: code, Error: message})
		log.Printf("local screen session refused pid=%d session=%d user=%q admin=%t code=%s reason=%s", client.ProcessID, client.SessionID, client.User, client.Admin, code, message)
	}
	if !cfg.ScreenView || cfg.RoomPassword == "" {
		refuse("screen_view_off", "screen viewing is turned off in this PC's DeskFerry Work Services")
		return
	}
	screenSession, signedIn := activeScreenSession()
	if err := localscreen.Authorize(client, screenSession, signedIn); err != nil {
		refuse("access_denied", err.Error())
		return
	}
	select {
	case limiter <- struct{}{}:
		defer func() { <-limiter }()
	default:
		refuse("busy", "too many local screen sessions are open")
		return
	}
	started := time.Now()
	helper, err := launchScreenCaptureHelper(screenHelperPreamble(cfg))
	if err != nil {
		refuse("unavailable", "could not start the screen capture helper: "+err.Error())
		return
	}
	if err := localscreen.WriteReply(conn, localscreen.Reply{OK: true}); err != nil {
		_ = helper.Close()
		return
	}
	log.Printf("local screen session ready pid=%d session=%d user=%q admin=%t control_allowed=%t", client.ProcessID, client.SessionID, client.User, client.Admin, cfg.ScreenControl)
	result := tunnel.PipeWithResult(conn, helper)
	log.Printf("local screen session closed pid=%d duration=%s end_initiator=%s client_to_helper_bytes=%d helper_to_client_bytes=%d", client.ProcessID, time.Since(started).Round(time.Millisecond), result.EndInitiator("local_client", "local_screen"), result.AToB.Bytes, result.BToA.Bytes)
}

// activeScreenSession returns the Windows session whose screen a new screen
// session would share: the active console session, else another active
// session, in the order the capture helper picks them.
func activeScreenSession() (uint32, bool) {
	var info *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &info, &count); err != nil {
		return 0, false
	}
	if info != nil {
		defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
	}
	active := orderedActiveSessionIDs(windows.WTSGetActiveConsoleSessionId(), unsafe.Slice(info, int(count)))
	if len(active) == 0 {
		return 0, false
	}
	return active[0], true
}
