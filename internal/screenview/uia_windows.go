//go:build windows

package screenview

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const uiAutomationTimeout = 20 * time.Second

// uiAutomationWorker is a PowerShell process that stays open and answers UI
// Automation requests, one JSON line in, one JSON line out, so each request
// takes milliseconds instead of starting PowerShell. Requests are data read
// by the script, never script text, so remote input cannot change the code
// that runs.
const uiAutomationWorker = `
$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class DeskFerryNative {
  [DllImport("user32.dll")] public static extern IntPtr SetProcessDpiAwarenessContext(IntPtr value);
  [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] public static extern IntPtr SendMessage(IntPtr window, uint message, IntPtr wParam, string lParam);
}
'@
[void][DeskFerryNative]::SetProcessDpiAwarenessContext([IntPtr](-4))
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
# Classic Win32 controls (edit boxes, buttons, lists) get their roles and
# patterns from the client-side providers; without them they are bare panes.
try {
  $providers = [Reflection.Assembly]::Load('UIAutomationClientsideProviders, Version=4.0.0.0, Culture=neutral, PublicKeyToken=31bf3856ad364e35')
  $table = $providers.GetType('UIAutomationClientsideProviders.UIAutomationClientSideProviders').GetField('ClientSideProviderDescriptionTable', [Reflection.BindingFlags]'Public,Static').GetValue($null)
  # The first registration fails inside the library's own loading of its
  # default proxies (a NullReferenceException) but finishes that loading;
  # the second then succeeds.
  try { [System.Windows.Automation.ClientSettings]::RegisterClientSideProviders($table) }
  catch { [System.Windows.Automation.ClientSettings]::RegisterClientSideProviders($table) }
} catch {}
[Console]::InputEncoding = New-Object System.Text.UTF8Encoding $false
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false
$AE = [System.Windows.Automation.AutomationElement]
$Scope = [System.Windows.Automation.TreeScope]

function Rect-Of($element) {
  $bounds = $element.Current.BoundingRectangle
  if ($bounds.IsEmpty -or [double]::IsInfinity($bounds.X)) { return @(0, 0, 0, 0) }
  return @([int]$bounds.X, [int]$bounds.Y, [int]$bounds.Width, [int]$bounds.Height)
}

function Describe($element, $depth) {
  $current = $element.Current
  $value = ''
  try {
    $pattern = $null
    if ($element.TryGetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern, [ref]$pattern)) { $value = $pattern.Current.Value }
  } catch {}
  if ($value -and $value.Length -gt 2000) { $value = $value.Substring(0, 2000) }
  $ref = ''
  try { $ref = ($element.GetRuntimeId() -join '.') } catch {}
  [ordered]@{
    name = $current.Name
    role = ($current.ControlType.ProgrammaticName -replace '^ControlType\.', '')
    value = $value
    automation_id = $current.AutomationId
    class = $current.ClassName
    enabled = $current.IsEnabled
    focused = $current.HasKeyboardFocus
    rect = (Rect-Of $element)
    depth = $depth
    ref = $ref
  }
}

function Root-Of($request) {
  if ($request.hwnd) { return $AE::FromHandle([IntPtr][int64]$request.hwnd) }
  if ($request.scope -eq 'desktop') { return $AE::RootElement }
  if ($request.scope -eq 'focused') { return $AE::FocusedElement }
  $handle = [DeskFerryNative]::GetForegroundWindow()
  if ($handle -eq [IntPtr]::Zero) { return $AE::RootElement }
  return $AE::FromHandle($handle)
}

function Fail($code, $message) { throw [System.Exception]::new("$code|$message") }

function Find-Element($request) {
  $root = Root-Of $request
  $ref = $request.element.ref
  if ($ref) {
    $ids = [int[]]($ref -split '\.' | ForEach-Object { [int]$_ })
    $condition = New-Object System.Windows.Automation.PropertyCondition($AE::RuntimeIdProperty, $ids)
    $found = $root.FindFirst($Scope::Subtree, $condition)
    if ($found -eq $null -and -not $request.hwnd) { $found = $AE::RootElement.FindFirst($Scope::Descendants, $condition) }
    if ($found -eq $null) { Fail 'not_found' "no element with ref $ref is showing; read ui_tree again" }
    return $found
  }
  $conditions = New-Object System.Collections.Generic.List[System.Windows.Automation.Condition]
  if ($request.element.automation_id) { $conditions.Add((New-Object System.Windows.Automation.PropertyCondition($AE::AutomationIdProperty, [string]$request.element.automation_id))) }
  if ($request.element.role) {
    $field = [System.Windows.Automation.ControlType].GetField([string]$request.element.role, [System.Reflection.BindingFlags]'Public,Static,IgnoreCase')
    if ($field -eq $null) { Fail 'bad_request' "unknown role $($request.element.role)" }
    $conditions.Add((New-Object System.Windows.Automation.PropertyCondition($AE::ControlTypeProperty, $field.GetValue($null))))
  }
  $name = [string]$request.element.name
  $exact = $conditions.ToArray()
  if ($name) { $exact = @($exact) + @(New-Object System.Windows.Automation.PropertyCondition($AE::NameProperty, $name)) }
  if ($exact.Count -eq 1) { $condition = $exact[0] } else { $condition = New-Object System.Windows.Automation.AndCondition(,[System.Windows.Automation.Condition[]]$exact) }
  $found = $root.FindFirst($Scope::Subtree, $condition)
  if ($found -eq $null -and $name) {
    # No exact name: the first element whose name contains it.
    if ($conditions.Count -eq 0) { $rest = [System.Windows.Automation.Condition]::TrueCondition }
    elseif ($conditions.Count -eq 1) { $rest = $conditions[0] }
    else { $rest = New-Object System.Windows.Automation.AndCondition(,[System.Windows.Automation.Condition[]]$conditions.ToArray()) }
    foreach ($element in $root.FindAll($Scope::Subtree, $rest)) {
      try { if ($element.Current.Name -and $element.Current.Name.IndexOf($name, [StringComparison]::OrdinalIgnoreCase) -ge 0) { $found = $element; break } } catch {}
    }
  }
  if ($found -eq $null) { Fail 'not_found' 'no element matches; read ui_tree or ui_find first' }
  return $found
}

function Pattern-Of($element, $pattern) {
  $value = $null
  if ($element.TryGetCurrentPattern($pattern, [ref]$value)) { return $value }
  return $null
}

function Run-Action($request) {
  $element = Find-Element $request
  $before = Describe $element 0
  $text = $null
  $truncated = $false
  switch ($request.action) {
    'invoke' {
      $p = Pattern-Of $element ([System.Windows.Automation.InvokePattern]::Pattern)
      if ($p) { $p.Invoke(); break }
      $p = Pattern-Of $element ([System.Windows.Automation.TogglePattern]::Pattern)
      if ($p) { $p.Toggle(); break }
      $p = Pattern-Of $element ([System.Windows.Automation.SelectionItemPattern]::Pattern)
      if ($p) { $p.Select(); break }
      $p = Pattern-Of $element ([System.Windows.Automation.ExpandCollapsePattern]::Pattern)
      if ($p) { $p.Expand(); break }
      Fail 'unsupported' 'the element cannot be invoked; click its center instead'
    }
    'set_value' {
      $p = Pattern-Of $element ([System.Windows.Automation.ValuePattern]::Pattern)
      if ($p) {
        if ($p.Current.IsReadOnly) { Fail 'unsupported' 'the element is read-only' }
        $p.SetValue([string]$request.value); break
      }
      $p = Pattern-Of $element ([System.Windows.Automation.RangeValuePattern]::Pattern)
      if ($p) { $p.SetValue([double]$request.value); break }
      # A classic Win32 edit box without a value pattern takes its text
      # through its own window (WM_SETTEXT).
      $native = $element.Current.NativeWindowHandle
      if ($native -ne 0 -and $element.Current.ClassName -match 'Edit') {
        [void][DeskFerryNative]::SendMessage([IntPtr]$native, 0x000C, [IntPtr]::Zero, [string]$request.value)
        break
      }
      Fail 'unsupported' 'the element takes no value; focus it and type instead'
    }
    'toggle' {
      $p = Pattern-Of $element ([System.Windows.Automation.TogglePattern]::Pattern)
      if (-not $p) { Fail 'unsupported' 'the element cannot be toggled' }
      $want = $request.state
      if ($want -eq 'on' -or $want -eq 'off') {
        $target = [System.Windows.Automation.ToggleState]::Off
        if ($want -eq 'on') { $target = [System.Windows.Automation.ToggleState]::On }
        for ($i = 0; $i -lt 3 -and $p.Current.ToggleState -ne $target; $i++) { $p.Toggle() }
      } else { $p.Toggle() }
    }
    'select' {
      $p = Pattern-Of $element ([System.Windows.Automation.SelectionItemPattern]::Pattern)
      if (-not $p) { Fail 'unsupported' 'the element cannot be selected' }
      $p.Select()
    }
    'expand' {
      $p = Pattern-Of $element ([System.Windows.Automation.ExpandCollapsePattern]::Pattern)
      if (-not $p) { Fail 'unsupported' 'the element cannot be expanded or collapsed' }
      if ($request.state -eq 'collapse') { $p.Collapse() } else { $p.Expand() }
    }
    'focus' { $element.SetFocus() }
    'text' {
      $max = [int]$request.max
      $p = Pattern-Of $element ([System.Windows.Automation.TextPattern]::Pattern)
      if ($p) { $text = $p.DocumentRange.GetText($max + 1) }
      else {
        $v = Pattern-Of $element ([System.Windows.Automation.ValuePattern]::Pattern)
        if ($v) { $text = $v.Current.Value } else { $text = $element.Current.Name }
      }
      if ($text -eq $null) { $text = '' }
      if ($text.Length -gt $max) { $text = $text.Substring(0, $max); $truncated = $true }
    }
    default { Fail 'bad_request' "unknown action $($request.action)" }
  }
  $after = $before
  try { $after = Describe $element 0 } catch {}
  return [ordered]@{ element = $after; text = $text; truncated = $truncated }
}

function Run-Caret {
  # The text cursor of the focused element: its selection's (or the
  # character at the cursor's) rectangle, else the element's.
  $element = $AE::FocusedElement
  $rect = $null
  $source = 'focus'
  try {
    $pattern = $null
    if ($element.TryGetCurrentPattern([System.Windows.Automation.TextPattern]::Pattern, [ref]$pattern)) {
      $ranges = $pattern.GetSelection()
      if ($ranges.Length -gt 0) {
        $range = $ranges[0]
        $boxes = $range.GetBoundingRectangles()
        $atEnd = $false
        if ($boxes.Length -eq 0) {
          $probe = $range.Clone()
          $probe.ExpandToEnclosingUnit([System.Windows.Automation.Text.TextUnit]::Character)
          $boxes = $probe.GetBoundingRectangles()
          if ($boxes.Length -eq 0) {
            $probe = $range.Clone()
            [void]$probe.MoveEndpointByUnit([System.Windows.Automation.Text.TextPatternRangeEndpoint]::Start, [System.Windows.Automation.Text.TextUnit]::Character, -1)
            $boxes = $probe.GetBoundingRectangles()
            $atEnd = $true
          }
        }
        if ($boxes.Length -gt 0) {
          $box = $boxes[$boxes.Length - 1]
          $x = $box.X
          if ($atEnd) { $x = $box.X + $box.Width }
          $rect = @([int]$x, [int]$box.Y, [int][Math]::Max(1, [Math]::Min($box.Width, 2)), [int]$box.Height)
          $source = 'uia'
        }
      }
    }
  } catch {}
  if ($rect -eq $null) {
    $bounds = $element.Current.BoundingRectangle
    if (-not $bounds.IsEmpty -and -not [double]::IsInfinity($bounds.X)) { $rect = @([int]$bounds.X, [int]$bounds.Y, [int]$bounds.Width, [int]$bounds.Height) }
  }
  $nodes = @()
  if ($rect -ne $null) { $nodes = @([ordered]@{ name = $source; role = 'caret'; enabled = $true; focused = $true; rect = $rect; depth = 0 }) }
  return $nodes
}

function Run-Query($request) {
  $nodes = New-Object System.Collections.Generic.List[object]
  $root = Root-Of $request
  $max = [int]$request.max
  if ($request.mode -eq 'find') {
    $text = [string]$request.text
    $all = $root.FindAll($Scope::Descendants, [System.Windows.Automation.Condition]::TrueCondition)
    foreach ($element in $all) {
      if ($nodes.Count -ge $max) { break }
      try { $name = $element.Current.Name; $id = $element.Current.AutomationId } catch { continue }
      $match = ($name -and $name.IndexOf($text, [StringComparison]::OrdinalIgnoreCase) -ge 0) -or ($id -and $id.IndexOf($text, [StringComparison]::OrdinalIgnoreCase) -ge 0)
      if ($match) { try { $nodes.Add((Describe $element 0)) } catch {} }
    }
    return $nodes.ToArray()
  }
  $depthMax = [int]$request.depth
  $walker = [System.Windows.Automation.TreeWalker]::ControlViewWalker
  $stack = New-Object System.Collections.Generic.Stack[object]
  $stack.Push([object[]]@($root, 0))
  while ($stack.Count -gt 0 -and $nodes.Count -lt $max) {
    $item = $stack.Pop()
    $element = $item[0]
    $depth = [int]$item[1]
    try { $nodes.Add((Describe $element $depth)) } catch { continue }
    if ($depth -ge $depthMax) { continue }
    $children = New-Object System.Collections.Generic.List[object]
    try {
      $child = $walker.GetFirstChild($element)
      while ($child -ne $null) { $children.Add($child); $child = $walker.GetNextSibling($child) }
    } catch {}
    for ($index = $children.Count - 1; $index -ge 0; $index--) { $stack.Push([object[]]@($children[$index], ($depth + 1))) }
  }
  return $nodes.ToArray()
}

while ($true) {
  $line = [Console]::In.ReadLine()
  if ($line -eq $null) { break }
  try {
    $request = $line | ConvertFrom-Json
    if ($request.mode -eq 'action') { $answer = [ordered]@{ ok = $true; result = (Run-Action $request) } }
    elseif ($request.mode -eq 'caret') { $answer = [ordered]@{ ok = $true; nodes = @(Run-Caret) } }
    else { $answer = [ordered]@{ ok = $true; nodes = @(Run-Query $request) } }
  } catch {
    $message = $_.Exception.Message
    $code = 'failed'
    if ($message -match '^([a-z_]+)\|(.*)$') { $code = $Matches[1]; $message = $Matches[2] }
    $answer = [ordered]@{ ok = $false; code = $code; error = $message }
  }
  [Console]::Out.WriteLine((ConvertTo-Json -InputObject $answer -Compress -Depth 6))
  [Console]::Out.Flush()
}
`

// uiaRequest is one request to the worker.
type uiaRequest struct {
	Mode    string      `json:"mode"`
	Scope   string      `json:"scope,omitempty"`
	Depth   int         `json:"depth,omitempty"`
	Max     int         `json:"max,omitempty"`
	Text    string      `json:"text,omitempty"`
	HWND    uintptr     `json:"hwnd,omitempty"`
	Action  string      `json:"action,omitempty"`
	Element *ElementRef `json:"element,omitempty"`
	Value   string      `json:"value,omitempty"`
	State   string      `json:"state,omitempty"`
}

type uiaAnswer struct {
	OK     bool            `json:"ok"`
	Code   string          `json:"code"`
	Error  string          `json:"error"`
	Nodes  []UINode        `json:"nodes"`
	Result *UIActionResult `json:"result"`
}

// uiaProcess is the running worker, started on first use and restarted if it
// stops answering.
type uiaProcess struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
}

var uiaWorker uiaProcess

func (w *uiaProcess) start() error {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	powershell := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	// The worker is longer than a command line may be: a short starter reads
	// it from standard input (base64 on the first line), then the worker
	// reads its requests from the lines that follow. No file is involved,
	// so nothing on disk can be swapped for other code.
	starter := "$code = [Console]::In.ReadLine(); Invoke-Expression ([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($code)))"
	encoded := base64.StdEncoding.EncodeToString(utf16LE(starter))
	cmd := exec.Command(powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encoded)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if _, err := stdin.Write([]byte(base64.StdEncoding.EncodeToString([]byte(uiAutomationWorker)) + "\n")); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	w.cmd, w.stdin, w.stdout = cmd, stdin, bufio.NewReaderSize(stdout, 1<<20)
	return nil
}

func (w *uiaProcess) stop() {
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
	w.cmd, w.stdin, w.stdout = nil, nil, nil
}

// call sends a request and waits for its answer.
func (w *uiaProcess) call(request uiaRequest) (uiaAnswer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line, err := json.Marshal(request)
	if err != nil {
		return uiaAnswer{}, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		if w.cmd == nil {
			if err := w.start(); err != nil {
				return uiaAnswer{}, commandError("failed", "start UI Automation: %v", err)
			}
		}
		if _, err := w.stdin.Write(append(line, '\n')); err != nil {
			// The worker exited: start a new one and try once more.
			w.stop()
			continue
		}
		type read struct {
			line []byte
			err  error
		}
		done := make(chan read, 1)
		reader := w.stdout
		go func() {
			text, err := reader.ReadBytes('\n')
			done <- read{text, err}
		}()
		select {
		case got := <-done:
			if got.err != nil {
				w.stop()
				continue
			}
			var answer uiaAnswer
			if err := json.Unmarshal(got.line, &answer); err != nil {
				return uiaAnswer{}, commandError("failed", "UI Automation returned unreadable output: %v", err)
			}
			if !answer.OK {
				code := answer.Code
				if code == "" {
					code = "failed"
				}
				return answer, commandError(code, "%s", strings.TrimSpace(answer.Error))
			}
			return answer, nil
		case <-time.After(uiAutomationTimeout):
			// A hung application can stall UI Automation: start afresh.
			w.stop()
			return uiaAnswer{}, commandError("timeout", "UI Automation did not answer within %s", uiAutomationTimeout)
		}
	}
	return uiaAnswer{}, commandError("failed", "UI Automation stopped answering")
}

func runUIAutomation(mode string, command Command) ([]UINode, error) {
	depth := command.Depth
	if depth <= 0 {
		depth = 6
	}
	depth = min(depth, 30)
	maxNodes := command.MaxNodes
	if mode == "find" {
		maxNodes = command.Max
		if maxNodes <= 0 {
			maxNodes = 20
		}
	}
	if maxNodes <= 0 {
		maxNodes = 400
	}
	maxNodes = min(maxNodes, 5000)
	scope := command.Scope
	if scope != "desktop" && scope != "focused" {
		scope = "foreground"
	}
	request := uiaRequest{Mode: mode, Scope: scope, Depth: depth, Max: maxNodes, Text: command.Text}
	if command.Window != "" {
		window, err := findWindow(command.Window)
		if err != nil {
			return nil, err
		}
		request.HWND = window
	}
	answer, err := uiaWorker.call(request)
	if err != nil {
		return nil, err
	}
	return answer.Nodes, nil
}

// runUIAction runs an element action through the worker.
func runUIAction(action string, command Command) (UIActionResult, error) {
	request := uiaRequest{Mode: "action", Action: action, Element: command.Element, Value: command.Value, State: command.State, Max: UITextMax}
	if command.MaxNodes > 0 {
		request.Max = min(command.MaxNodes, UITextMax)
	}
	if command.Element != nil && command.Element.Window != "" {
		window, err := findWindow(command.Element.Window)
		if err != nil {
			return UIActionResult{}, err
		}
		request.HWND = window
	}
	answer, err := uiaWorker.call(request)
	if err != nil || answer.Result == nil {
		if err == nil {
			err = commandError("failed", "UI Automation returned no result")
		}
		return UIActionResult{}, err
	}
	return *answer.Result, nil
}

func utf16LE(text string) []byte {
	units := utf16.Encode([]rune(text))
	out := make([]byte, len(units)*2)
	for index, unit := range units {
		out[index*2] = byte(unit)
		out[index*2+1] = byte(unit >> 8)
	}
	return out
}
