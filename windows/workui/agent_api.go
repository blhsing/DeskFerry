//go:build windows

package workconfigurator

// This file lets the AI-agent interface (DeskFerry.exe -agent-mcp) read and
// change this PC's Work service with the same install, start, stop and
// uninstall code as the Work Services window. Changes that need
// administrator rights show the normal UAC prompt and wait for its result.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/svc"

	"deskferry/internal/tunnel"
	"deskferry/internal/uiproxy"
	"deskferry/internal/vbcable"
	"deskferry/internal/winelevate"
	"deskferry/internal/winservice"
)

// AgentStatus describes this PC's Work service. It never contains the room
// password, only whether one is stored.
type AgentStatus struct {
	Installed       bool     `json:"installed"`
	State           string   `json:"state"`
	ProcessID       uint32   `json:"process_id,omitempty"`
	NeedsMigration  bool     `json:"needs_migration,omitempty"`
	Room            string   `json:"room,omitempty"`
	RelayBases      []string `json:"relay_bases,omitempty"`
	Proxy           string   `json:"proxy,omitempty"`
	RoomPasswordSet bool     `json:"room_password_set"`
	WinRMTarget     string   `json:"winrm_target,omitempty"`
	SMBTarget       string   `json:"smb_target,omitempty"`
	SMBAlias        string   `json:"smb_alias,omitempty"`
	ScreenView      bool     `json:"screen_view"`
	ScreenControl   bool     `json:"screen_control"`
	RemoteMic       bool     `json:"remote_mic"`
	TCPForwards     []string `json:"tcp_forwards,omitempty"`
	// Elevated reports whether the calling process already has
	// administrator rights, so changes would not show a UAC prompt.
	Elevated bool `json:"caller_elevated"`
}

// InstalledAgentStatus reads the installed Work service's configuration and
// state. Reading needs no administrator rights.
func InstalledAgentStatus() (AgentStatus, error) {
	info, err := queryServiceInfo()
	if err != nil {
		return AgentStatus{}, err
	}
	status := AgentStatus{Installed: info.Installed, State: "not installed", Elevated: isElevated(), RemoteMic: vbcable.Installed()}
	if !info.Installed {
		return status, nil
	}
	status.State = strings.ToLower(serviceStateText(info.State))
	status.ProcessID = info.ProcessID
	status.NeedsMigration = installedServiceNeedsMigration()
	opts, _ := installedServiceOptions()
	status.Room = roomFromRelayURLs(opts.RelayURL)
	status.RelayBases, _, _ = tunnel.SplitRelayRoomURLs(splitRelayURLs(opts.RelayURL))
	status.Proxy = opts.Proxy
	status.WinRMTarget = opts.WinRMAddr
	status.SMBTarget = opts.SMBAddr
	status.SMBAlias = opts.SMBAlias
	status.ScreenView = opts.ScreenView
	status.ScreenControl = opts.ScreenControl
	if commandLine, installed, err := winservice.CommandLine(serviceName); err == nil && installed {
		status.RoomPasswordSet = serviceCommandLineOption(commandLine, "-room-password-file") != ""
	}
	if forwards, err := tunnel.ParseTCPForwards(opts.TCPForwards); err == nil {
		for _, forward := range forwards {
			status.TCPForwards = append(status.TCPForwards, fmt.Sprintf("%d=%s", forward.ForwardPort, forward.Target))
		}
	}
	return status, nil
}

// AgentChange lists the Work service settings to change; nil fields keep the
// installed value (or the Work Services window's default on a new install).
type AgentChange struct {
	Room       *string
	RelayBases []string
	// RoomPassword sets a new room password; empty keeps the stored one.
	RoomPassword      string
	ClearRoomPassword bool
	ScreenView        *bool
	ScreenControl     *bool
	RemoteMic         *bool
	// WinRMTarget and SMBTarget are host:port; an empty string turns the
	// service off.
	WinRMTarget *string
	SMBTarget   *string
	SMBAlias    *string
	// TCPForwards replaces all forwards ("port=host:port;...").
	TCPForwards *string
}

// changedOptions returns the install options for change applied to the
// installed configuration.
func changedOptions(change AgentChange) (actionOptions, error) {
	opts, installed := installedServiceOptions()
	if !installed {
		opts = actionOptions{InstallDir: defaultInstallDir(), SMBAlias: defaultSMBAlias}
	}
	opts.AgentPath = defaultAgentPath()
	if installedExe := installedPath(defaultInstallDir()); installed && fileExists(installedExe) {
		// Keep the installed binary; an agent changing a setting must not
		// swap in whatever executable it happens to run from.
		opts.AgentPath = installedExe
	}
	// The Work service follows the proxy saved in the main DeskFerry window.
	opts.Proxy = uiproxy.Current("env")
	bases, room, _ := tunnel.SplitRelayRoomURLs(splitRelayURLs(opts.RelayURL))
	if len(bases) == 0 {
		bases = []string{defaultAzureRelayBase, defaultOCIRelayBase}
	}
	if room == "" {
		room = defaultRoomName
	}
	if change.Room != nil {
		room = strings.TrimSpace(*change.Room)
		if room == "" {
			return opts, errors.New("room must not be empty")
		}
	}
	if change.RelayBases != nil {
		bases = uniqueRelayURLs(change.RelayBases)
		if len(bases) == 0 {
			return opts, errors.New("at least one relay base URL is required")
		}
	}
	for _, base := range bases {
		if _, err := tunnel.RelayRoomURL(base, room); err != nil {
			return opts, err
		}
	}
	opts.RelayURL = joinRelayURLs(composeRelayRoomURLs(bases, room))
	if change.ClearRoomPassword && change.RoomPassword != "" {
		return opts, errors.New("use either room_password or clear_room_password, not both")
	}
	opts.RoomPassword = change.RoomPassword
	opts.ClearRoomPassword = change.ClearRoomPassword
	opts.RemoteMic = vbcable.Installed()
	if change.ScreenView != nil {
		opts.ScreenView = *change.ScreenView
	}
	if change.ScreenControl != nil {
		opts.ScreenControl = *change.ScreenControl
	}
	if change.RemoteMic != nil {
		opts.RemoteMic = *change.RemoteMic
	}
	if change.ScreenControl != nil && *change.ScreenControl && !opts.ScreenView {
		return opts, errors.New("screen_control requires screen_view")
	}
	if change.RemoteMic != nil && *change.RemoteMic && !(opts.ScreenView && opts.ScreenControl) {
		return opts, errors.New("remote_mic requires screen_view and screen_control")
	}
	opts.ScreenControl = opts.ScreenView && opts.ScreenControl
	opts.RemoteMic = opts.ScreenControl && opts.RemoteMic
	if change.WinRMTarget != nil {
		opts.WinRMAddr = strings.TrimSpace(*change.WinRMTarget)
	}
	if change.SMBTarget != nil {
		opts.SMBAddr = strings.TrimSpace(*change.SMBTarget)
	}
	if change.SMBAlias != nil {
		opts.SMBAlias = strings.TrimSpace(*change.SMBAlias)
	}
	if opts.SMBAlias == "" {
		opts.SMBAlias = defaultSMBAlias
	}
	if change.TCPForwards != nil {
		forwards, err := tunnel.ParseTCPForwards(*change.TCPForwards)
		if err != nil {
			return opts, err
		}
		opts.TCPForwards = tunnel.FormatTCPForwards(forwards)
	}
	if opts.ClearRoomPassword && (opts.WinRMAddr != "" || opts.SMBAddr != "" || opts.ScreenView || opts.TCPForwards != "") {
		return opts, errors.New("clearing the room password also requires turning off WinRM, SMB, TCP forwards and screen viewing")
	}
	return opts, validateInstallInputs(opts)
}

// ApplyAgentChange installs the Work service or updates its configuration,
// then starts it. The service restarts, which ends its current sessions.
func ApplyAgentChange(ctx context.Context, change AgentChange) (string, error) {
	opts, err := changedOptions(change)
	if err != nil {
		return "", err
	}
	return runAgentAction(ctx, "install", opts)
}

// ControlAgentService starts, stops, restarts or uninstalls the Work
// service.
func ControlAgentService(ctx context.Context, action string) (string, error) {
	switch action {
	case "start", "stop", "restart", "uninstall":
	default:
		return "", fmt.Errorf("unknown Work service action %q", action)
	}
	info, err := queryServiceInfo()
	if err != nil {
		return "", err
	}
	if !info.Installed {
		return "", errors.New("the DeskFerry Work service is not installed")
	}
	if action == "start" && info.State == uint32(svc.Running) {
		return serviceDisplayName + " is already running.", nil
	}
	if action == "stop" && info.State == uint32(svc.Stopped) {
		return serviceDisplayName + " is already stopped.", nil
	}
	return runAgentAction(ctx, action, actionOptions{InstallDir: defaultInstallDir()})
}

type elevatedResult struct {
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

func writeElevatedResultFile(path, message string, err error) {
	if strings.TrimSpace(path) == "" {
		return
	}
	result := elevatedResult{Message: message}
	if err != nil {
		result.Error = err.Error()
	}
	data, _ := json.Marshal(result)
	_ = os.WriteFile(path, data, 0600)
}

// runAgentAction performs action directly when this process is elevated,
// and otherwise reruns it elevated through UAC and waits for its result.
func runAgentAction(ctx context.Context, action string, opts actionOptions) (string, error) {
	if isElevated() {
		message, err := performAction(action, opts)
		return strings.TrimSpace(message), err
	}
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	args, temporaryPasswordBlob, err := elevatedActionArgs(action, opts, true)
	if err != nil {
		return "", err
	}
	resultFile, err := os.CreateTemp("", "deskferry-work-action-*.json")
	if err != nil {
		return "", err
	}
	resultPath := resultFile.Name()
	_ = resultFile.Close()
	defer os.Remove(resultPath)
	args = append(args, "-result-file", resultPath)
	code, err := winelevate.RunAndWait(ctx, exePath, args, filepath.Dir(exePath))
	if err != nil {
		if temporaryPasswordBlob != "" {
			_ = os.Remove(temporaryPasswordBlob)
		}
		return "", err
	}
	var result elevatedResult
	if data, readErr := os.ReadFile(resultPath); readErr == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &result)
	}
	if result.Error != "" {
		return "", errors.New(result.Error)
	}
	if code != 0 {
		return "", fmt.Errorf("the elevated Work Services %s action failed with exit code %d", action, code)
	}
	return strings.TrimSpace(result.Message), nil
}
