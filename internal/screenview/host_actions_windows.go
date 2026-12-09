//go:build windows

package screenview

import (
	"bytes"
	"context"
	"encoding/base64"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// The capture helper's element actions, window switching and app
// automation. They run in the shown user's session, as that user, with the
// same rights as a person at the PC.

// toSharedWindow moves a window's rectangle into frame pixels.
func toSharedWindow(window WindowInfo) WindowInfo {
	origin := currentSharedOrigin()
	window.Rect[0] -= origin.X
	window.Rect[1] -= origin.Y
	return window
}

func (h *liveHost) ListWindows() ([]WindowInfo, error) {
	var list []WindowInfo
	h.worker.do(func() {
		h.worker.follow(false)
		for _, window := range listAppWindows() {
			list = append(list, toSharedWindow(window.info))
		}
	})
	return list, nil
}

// explainDesktop adds to a window not found that the screen shows another
// desktop, such as a secure screen saver or the lock screen, whose windows
// are all a person could switch to as well.
func explainDesktop(err error) error {
	if err == nil {
		return nil
	}
	if desktop := inputDesktopName(); desktop != "" && !strings.EqualFold(desktop, "Default") {
		return commandError("not_found", "%v; the Work PC shows its %q desktop (a screen saver, the lock or sign-in screen), so its apps' windows cannot be switched to until it closes", strings.TrimPrefix(err.Error(), "not_found: "), desktop)
	}
	return err
}

func (h *liveHost) ActivateWindow(query string) (WindowInfo, error) {
	var info WindowInfo
	var err error
	h.worker.do(func() {
		h.worker.follow(false)
		var hwnd uintptr
		if hwnd, err = findWindow(query); err != nil {
			err = explainDesktop(err)
			return
		}
		err = activateAppWindow(hwnd)
		info = toSharedWindow(windowInfo(hwnd))
	})
	return info, err
}

func (h *liveHost) CloseWindow(query string) (WindowInfo, error) {
	var info WindowInfo
	var err error
	h.worker.do(func() {
		h.worker.follow(false)
		var hwnd uintptr
		if hwnd, err = findWindow(query); err != nil {
			err = explainDesktop(err)
			return
		}
		info = toSharedWindow(windowInfo(hwnd))
		closeAppWindow(hwnd)
	})
	return info, err
}

func (h *liveHost) UIAction(action string, command Command) (UIActionResult, error) {
	result, err := runUIAction(action, command)
	if err == nil {
		origin := currentSharedOrigin()
		result.Element.Rect[0] -= origin.X
		result.Element.Rect[1] -= origin.Y
	}
	return result, err
}

// RunAutomation runs script in a new PowerShell process as the shown user,
// not elevated, in a single-threaded apartment so it can use COM objects,
// and returns what it printed. A script running past timeout is stopped.
func (h *liveHost) RunAutomation(ctx context.Context, script string, timeout time.Duration) (AutomationResult, error) {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	powershell := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Text output as UTF-8, so non-English results arrive intact; no
	// progress records, which would arrive as XML in the error text.
	prelude := "$ProgressPreference = 'SilentlyContinue'\n[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false\n$OutputEncoding = [Console]::OutputEncoding\n"
	encoded := base64.StdEncoding.EncodeToString(utf16LE(prelude + script))
	process := exec.CommandContext(runCtx, powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-STA", "-OutputFormat", "Text", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encoded)
	process.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if home, err := os.UserHomeDir(); err == nil {
		process.Dir = home
	}
	if runningAsLocalSystem() {
		// The helper runs as LocalSystem to show secure desktops; scripts run
		// as the signed-in user, with that user's own (not elevated) token,
		// so they reach the user's running applications and no more.
		var sessionID uint32
		if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID); err != nil {
			return AutomationResult{}, commandError("failed", "find this session: %v", err)
		}
		var token windows.Token
		if err := windows.WTSQueryUserToken(sessionID, &token); err != nil {
			return AutomationResult{}, commandError("failed", "no one is signed in to run app automation as: %v", err)
		}
		defer token.Close()
		env, err := userEnvironment(token)
		if err != nil {
			return AutomationResult{}, commandError("failed", "the user's environment: %v", err)
		}
		process.Env = env
		process.SysProcAttr.Token = syscall.Token(token)
		for _, entry := range env {
			if len(entry) > len("USERPROFILE=") && strings.EqualFold(entry[:len("USERPROFILE=")], "USERPROFILE=") {
				process.Dir = entry[len("USERPROFILE="):]
			}
		}
	}
	stdout := &cappedBuffer{limit: AutomationMaxOutput}
	stderr := &cappedBuffer{limit: AutomationMaxOutput}
	process.Stdout, process.Stderr = stdout, stderr
	started := time.Now()
	err := process.Run()
	result := AutomationResult{
		Output:     string(bytes.TrimPrefix(stdout.buf.Bytes(), []byte("\xef\xbb\xbf"))),
		Errors:     stderr.buf.String(),
		DurationMS: time.Since(started).Milliseconds(),
		Truncated:  stdout.truncated || stderr.truncated,
	}
	if process.ProcessState != nil {
		result.ExitCode = process.ProcessState.ExitCode()
	}
	if runCtx.Err() == context.DeadlineExceeded {
		result.TimedOut = true
		return result, nil
	}
	if err != nil {
		if _, exited := err.(*exec.ExitError); !exited {
			return result, commandError("failed", "start PowerShell: %v", err)
		}
	}
	return result, nil
}

// cappedBuffer keeps the first limit bytes written to it.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(data) > room {
			b.buf.Write(data[:room])
			b.truncated = true
		} else {
			b.buf.Write(data)
		}
	} else if len(data) > 0 {
		b.truncated = true
	}
	return len(data), nil
}

// SetPrivacy turns the privacy screen on or off: black, capture-excluded
// windows over every monitor and muted speakers, which keep their sound in
// this session's loopback capture.
func (h *liveHost) SetPrivacy(on bool) error {
	h.privacyMu.Lock()
	defer h.privacyMu.Unlock()
	pid := windows.GetCurrentProcessId()
	if !on {
		if h.privacyStop != nil {
			close(h.privacyStop)
			h.privacyStop = nil
		}
		h.privacy.Disable()
		return unmuteSpeakersFor(pid)
	}
	if h.privacy.Active() {
		return nil
	}
	if err := h.privacy.Enable(); err != nil {
		return commandError("unsupported", "%v", err)
	}
	if err := muteSpeakersFor(pid); err != nil {
		log.Printf("privacy screen: could not mute the speakers: %v", err)
	}
	stop := make(chan struct{})
	h.privacyStop = stop
	go func() {
		// Follow a new default output, such as headphones plugged in.
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = muteSpeakersFor(pid)
			}
		}
	}()
	return nil
}

func (h *liveHost) Privacy() bool { return h.privacy.Active() }
