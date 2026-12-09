package screenview

import (
	"context"
	"strings"
	"time"
)

// Element actions, window switching and app automation let an AI agent work
// with a Work PC's applications through their accessibility (UI Automation)
// and COM interfaces instead of reading pixels and clicking coordinates.

// Capabilities a Work PC with these features announces.
const (
	// CapabilityUIActions: list_windows, activate_window, close_window and
	// the ui_* element actions and ui_text.
	CapabilityUIActions = "ui_actions"
	// CapabilityAppAutomation: app_automation runs a PowerShell script in the
	// shown user's session, which can drive applications through COM.
	CapabilityAppAutomation = "app_automation"
	// CapabilityPrivacy: privacy turns the privacy screen on or off.
	CapabilityPrivacy = "privacy"
)

// PrivacyHost is implemented by hosts with a privacy screen: the Work PC's
// monitors look black and its speakers are muted, while the session still
// sees and hears everything.
type PrivacyHost interface {
	SetPrivacy(on bool) error
	Privacy() bool
}

// ElementRef names one UI element: by ref (from a ui_tree or ui_find node),
// or by automation id, name and role (any of them), in a window (a window id
// from list_windows, or text matching a window's app or title; empty for the
// foreground window).
type ElementRef struct {
	Ref          string `json:"ref,omitempty"`
	AutomationID string `json:"automation_id,omitempty"`
	Name         string `json:"name,omitempty"`
	Role         string `json:"role,omitempty"`
	Window       string `json:"window,omitempty"`
}

// Empty reports whether the reference names nothing.
func (r ElementRef) Empty() bool {
	return strings.TrimSpace(r.Ref) == "" && strings.TrimSpace(r.AutomationID) == "" && strings.TrimSpace(r.Name) == "" && strings.TrimSpace(r.Role) == ""
}

// WindowInfo is one top-level window of the Work PC.
type WindowInfo struct {
	// ID is the window handle in hexadecimal, such as "0x1A2B3C".
	ID    string `json:"id"`
	Title string `json:"title"`
	// App is the program's file name, such as "claude.exe".
	App        string `json:"app"`
	PID        uint32 `json:"pid"`
	Rect       [4]int `json:"rect"`
	Minimized  bool   `json:"minimized,omitempty"`
	Foreground bool   `json:"foreground,omitempty"`
}

// UIActionResult answers an element action: the element after the action,
// and for ui_text the text read.
type UIActionResult struct {
	Element   UINode `json:"element"`
	Text      string `json:"text,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// AutomationResult answers app_automation.
type AutomationResult struct {
	Output     string `json:"output"`
	Errors     string `json:"errors,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// Limits for app automation.
const (
	AutomationDefaultTimeout = 60 * time.Second
	AutomationMaxTimeout     = 10 * time.Minute
	// AutomationMaxOutput caps each of a script's output and error text.
	AutomationMaxOutput = 1 << 20
	// UITextMax caps the text ui_text returns.
	UITextMax = 200000
)

// UIActionHost is implemented by hosts that can act on UI elements and
// windows.
type UIActionHost interface {
	ListWindows() ([]WindowInfo, error)
	ActivateWindow(window string) (WindowInfo, error)
	CloseWindow(window string) (WindowInfo, error)
	// UIAction runs an element action: invoke, set_value, toggle, select,
	// expand, focus or text.
	UIAction(action string, command Command) (UIActionResult, error)
}

// AutomationHost is implemented by hosts that run app automation scripts.
type AutomationHost interface {
	RunAutomation(ctx context.Context, script string, timeout time.Duration) (AutomationResult, error)
}

// uiElementActions are the element actions a session accepts.
var uiElementActions = map[string]string{
	"ui_invoke":    "invoke",
	"ui_set_value": "set_value",
	"ui_toggle":    "toggle",
	"ui_select":    "select",
	"ui_expand":    "expand",
	"ui_focus":     "focus",
	"ui_text":      "text",
}

// automationTimeout returns the time limit a command asks for, within limits.
func automationTimeout(command Command) time.Duration {
	if command.TimeoutMS <= 0 {
		return AutomationDefaultTimeout
	}
	return min(time.Duration(command.TimeoutMS)*time.Millisecond, AutomationMaxTimeout)
}
