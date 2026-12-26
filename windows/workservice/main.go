package workservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"

	"deskferry/internal/buildinfo"
	"deskferry/internal/diaglog"
	"deskferry/internal/remotelog"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/internal/winsecret"
)

const serviceName = "DeskFerryAgent"
const defaultRelayURL = "https://test-officialwebsite.azurewebsites.net/relay/workdesk;http://217.142.228.117/relay/workdesk"
const agentIDHeader = "X-DeskFerry-Agent-Instance"
const agentSlotHeader = "X-DeskFerry-Agent-Slot"

const (
	controlHeartbeatInterval = 3 * time.Second
	controlHeartbeatTimeout  = 10 * time.Second
)

var relayLogs = remotelog.New("work-agent")

type config struct {
	RelayAddr  string   `json:"relay_addr"`
	RelayAddrs []string `json:"relay_addrs,omitempty"`
	// FailoverRelayAddrs keeps every configured relay after a per-relay copy
	// narrows RelayAddrs, so resumable sessions can move between relays.
	FailoverRelayAddrs []string `json:"-"`
	Proxy              string   `json:"proxy"`
	RDPAddr            string   `json:"rdp_addr"`
	WinRMAddr          string   `json:"winrm_addr,omitempty"`
	SMBAddr            string   `json:"smb_addr,omitempty"`
	RoomPasswordFile   string   `json:"room_password_file,omitempty"`
	RoomPassword       string   `json:"-"`
	MinBackoff         string   `json:"min_backoff"`
	MaxBackoff         string   `json:"max_backoff"`
	ConcurrencyLimit   int      `json:"concurrency_limit,omitempty"`
	LegacyMode         bool     `json:"legacy_mode,omitempty"`
	ScreenView         bool     `json:"screen_view,omitempty"`
	// ScreenControl lets authenticated live screen sessions inject mouse and
	// keyboard input. It requires ScreenView.
	ScreenControl bool `json:"screen_control,omitempty"`
	// TCPForwards are the targets Home apps may reach through this agent,
	// each advertised as the relay service "tcp-<forward port>".
	TCPForwards []tunnel.TCPForward `json:"-"`
}

// agentOptions carries the command-line settings shared by install,
// elevation, Scheduled Task fallback, and service startup.
type agentOptions struct {
	RelayURL         string
	Proxy            string
	RDP              string
	WinRM            string
	SMB              string
	RoomPasswordFile string
	TCPForwards      string
	ScreenView       bool
	ScreenControl    bool
}

// args returns the flags reproducing the options, without the mode flag.
func (o agentOptions) args() []string {
	var args []string
	add := func(name, value string) {
		if value != "" {
			args = append(args, name, value)
		}
	}
	add("-relay-url", o.RelayURL)
	add("-proxy", o.Proxy)
	add("-rdp", o.RDP)
	add("-winrm", o.WinRM)
	add("-smb", o.SMB)
	add("-room-password-file", o.RoomPasswordFile)
	add("-tcp-forward", o.TCPForwards)
	if o.ScreenView {
		args = append(args, "-screen-view")
	}
	if o.ScreenControl {
		args = append(args, "-screen-control")
	}
	return args
}

// tcpForwardFlag collects repeatable -tcp-forward values.
type tcpForwardFlag []string

func (f *tcpForwardFlag) Set(value string) error {
	if _, err := tunnel.ParseTCPForwards(value); err != nil {
		return err
	}
	*f = append(*f, value)
	return nil
}

func (f *tcpForwardFlag) String() string {
	return strings.Join(*f, ";")
}

type relayURLFlag []string

func (f *relayURLFlag) Set(value string) error {
	*f = append(*f, splitRelayURLs(value)...)
	return nil
}

func (f *relayURLFlag) String() string {
	return joinRelayURLs([]string(*f))
}

func Main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	var relayURLs relayURLFlag
	var relayBases relayURLFlag
	var roomName string
	var proxyFlag string
	var rdpFlag string
	var winrmFlag string
	var smbFlag string
	var roomPasswordFile string
	var screenView bool
	var screenControl bool
	var tcpForwards tcpForwardFlag
	var screenCaptureHelper bool
	var logRetentionDays int
	var consoleMode bool
	var serviceMode bool
	var installMode bool
	var uninstallMode bool
	var statusMode bool
	var selfTestMode bool
	var updateServiceTarget string
	flag.Var(&relayURLs, "relay-url", "relay service URL; repeat to add more relay URLs")
	flag.Var(&relayBases, "relay-base-url", "relay service base URL; repeat to add more relay services")
	flag.StringVar(&roomName, "room", "workdesk", "room name appended to each relay service base URL")
	flag.StringVar(&proxyFlag, "proxy", "", "HTTP proxy for Azure relay WebSocket, or direct/env/auto")
	flag.StringVar(&rdpFlag, "rdp", "", "local RDP target")
	flag.StringVar(&winrmFlag, "winrm", "", "local WinRM target; blank disables WinRM")
	flag.StringVar(&smbFlag, "smb", "", "local SMB target; blank disables SMB")
	flag.StringVar(&roomPasswordFile, "room-password-file", "", "DPAPI-protected room password file")
	flag.BoolVar(&screenView, "screen-view", false, "allow authenticated screen capture and streaming")
	flag.BoolVar(&screenControl, "screen-control", false, "allow authenticated live screen sessions to use the mouse and keyboard (requires -screen-view)")
	flag.Var(&tcpForwards, "tcp-forward", "TCP forward forwardPort=host:port that Home apps may reach; repeat or separate with semicolons")
	flag.BoolVar(&screenCaptureHelper, "screen-capture-helper", false, "internal interactive desktop capture helper")
	flag.IntVar(&logRetentionDays, "log-retention-days", diaglog.DefaultRetentionDays, "number of calendar days of diagnostic logs to retain")
	flag.BoolVar(&consoleMode, "console", false, "run in the foreground for debugging")
	flag.BoolVar(&serviceMode, "service", false, "run under the Windows service control manager")
	flag.BoolVar(&installMode, "install", false, "install and start the Windows service")
	flag.BoolVar(&uninstallMode, "uninstall", false, "stop and remove the Windows service")
	flag.BoolVar(&statusMode, "status", false, "print Windows service status")
	flag.BoolVar(&selfTestMode, "self-test", false, "test local RDP and relay WebSocket connectivity")
	flag.StringVar(&updateServiceTarget, "update-service", "", "replace the installed service executable and restart it")
	clipboardUserHelper := flag.Bool(strings.TrimPrefix(screenview.UserClipboardHelperArg, "-"), false, "internal clipboard process run as the signed-in user for the screen helper")
	flag.Parse()
	if *clipboardUserHelper {
		// Standard output carries the clipboard; nothing else may be written there.
		log.SetOutput(io.Discard)
		if err := screenview.RunUserClipboardHelper(); err != nil {
			os.Exit(1)
		}
		return
	}
	if screenCaptureHelper {
		// The helper's standard error is discarded, so keep its log, including
		// a crash's stack trace, in its own diagnostic log.
		if path, err := diaglog.Enable("screen-helper", true, logRetentionDays); err == nil {
			if crashLog, openErr := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0); openErr == nil {
				_ = debug.SetCrashOutput(crashLog, debug.CrashOptions{})
				crashLog.Close()
			}
		}
		log.Printf("DeskFerry screen helper version=%s", buildinfo.Version)
		if err := screenview.RunCaptureHelper(screenview.HelperOptions{RunBanner: runShareBanner}); err != nil {
			log.Printf("screen capture helper failed: %v", err)
			os.Exit(1)
		}
		return
	}
	if path, err := diaglog.Enable("work-agent", true, logRetentionDays, relayLogs); err != nil {
		log.Printf("persistent diagnostic logging unavailable: %v", err)
	} else {
		log.Printf("diagnostic log file: %s retention_days=%d", path, logRetentionDays)
	}
	log.Printf("DeskFerry Work Agent version=%s", buildinfo.Version)

	relayURL := relayURLs.String()
	if len(relayBases) > 0 {
		if len(relayURLs) > 0 {
			log.Fatal("use either -relay-url or -relay-base-url, not both")
		}
		var roomURLs []string
		for _, base := range relayBases {
			value, err := tunnel.RelayRoomURL(base, roomName)
			if err != nil {
				log.Fatal(err)
			}
			roomURLs = append(roomURLs, value)
		}
		relayURL = joinRelayURLs(roomURLs)
	}
	if relayURL == "" {
		relayURL = defaultRelayURL
	}
	opts := agentOptions{RelayURL: relayURL, Proxy: proxyFlag, RDP: rdpFlag, WinRM: winrmFlag, SMB: smbFlag, RoomPasswordFile: roomPasswordFile, TCPForwards: tcpForwards.String(), ScreenView: screenView, ScreenControl: screenControl}
	// Maintenance actions must take precedence over service-context detection.
	// A remote administrator may intentionally launch the updater through a
	// one-shot LocalSystem service so replacement does not depend on the agent's
	// own WinRM tunnel. Treating that process as the normal agent service would
	// ignore -update-service and leave the installed binary unchanged.
	if updateServiceTarget != "" {
		if err := updateServiceBinary(updateServiceTarget); err != nil {
			log.Fatal(err)
		}
		return
	}
	runningAsService := serviceMode
	if !runningAsService {
		var err error
		runningAsService, err = svc.IsWindowsService()
		if err != nil {
			log.Printf("could not determine Windows service context: %v", err)
		}
	}
	if runningAsService {
		if err := runService(opts); err != nil {
			log.Fatal(err)
		}
		return
	}
	if uninstallMode {
		if err := uninstallService(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if statusMode {
		if err := printStatus(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if selfTestMode {
		cfg, err := loadAgentConfig(opts)
		if err != nil {
			log.Fatal(err)
		}
		if err := selfTest(context.Background(), cfg); err != nil {
			log.Fatal(err)
		}
		fmt.Println("self-test OK")
		return
	}
	if installMode || !consoleMode {
		if err := installService(opts); err != nil {
			log.Fatal(err)
		}
		return
	}

	cfg, err := loadAgentConfig(opts)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startLocalScreen(ctx, cfg)
	if err := run(ctx, cfg); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func updateServiceBinary(target string) error {
	source, err := os.Executable()
	if err != nil {
		return err
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return err
	}
	target, err = filepath.Abs(strings.TrimSpace(target))
	if err != nil {
		return err
	}
	if strings.EqualFold(source, target) {
		return fmt.Errorf("update source and installed service path are the same: %s", target)
	}
	if !isElevated() {
		verb, _ := windows.UTF16PtrFromString("runas")
		exe, _ := windows.UTF16PtrFromString(source)
		params, _ := windows.UTF16PtrFromString(joinWindowsArgs([]string{"-update-service", target}))
		if err := windows.ShellExecute(0, verb, exe, params, nil, windows.SW_NORMAL); err != nil {
			return fmt.Errorf("request elevation: %w", err)
		}
		fmt.Println("Elevation requested for DeskFerry Agent service update")
		return nil
	}

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to service manager: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("open service: %w", err)
	}
	defer s.Close()

	staged := target + ".update"
	previous := previousExecutablePath(target, time.Now())
	if err := copyExecutable(source, staged); err != nil {
		return fmt.Errorf("stage service executable: %w", err)
	}
	defer os.Remove(staged)

	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("query service: %w", err)
	}
	if status.State != svc.Stopped {
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("stop service: %w", err)
		}
		if err := waitForServiceState(s, svc.Stopped, 20*time.Second); err != nil {
			return err
		}
	}

	if err := os.Rename(target, previous); err != nil {
		_ = s.Start()
		return fmt.Errorf("preserve previous service executable: %w", err)
	}
	if err := os.Rename(staged, target); err != nil {
		_ = os.Rename(previous, target)
		_ = s.Start()
		return fmt.Errorf("install service executable: %w", err)
	}
	if err := s.Start(); err != nil {
		_ = os.Remove(target)
		_ = os.Rename(previous, target)
		_ = s.Start()
		return fmt.Errorf("start updated service (previous executable restored): %w", err)
	}
	if err := waitForServiceState(s, svc.Running, 20*time.Second); err != nil {
		_, _ = s.Control(svc.Stop)
		_ = waitForServiceState(s, svc.Stopped, 20*time.Second)
		_ = os.Remove(target)
		_ = os.Rename(previous, target)
		_ = s.Start()
		return fmt.Errorf("updated service did not reach running state (previous executable restored): %w", err)
	}
	if err := os.Remove(previous); err != nil && !os.IsNotExist(err) {
		// The update itself succeeded; another DeskFerry process (the desktop
		// app or the network service) still runs from the old file.
		if path, pathErr := windows.UTF16PtrFromString(previous); pathErr == nil && windows.MoveFileEx(path, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT) == nil {
			fmt.Printf("Previous executable %s is still in use; it will be deleted at the next restart\n", previous)
		} else {
			fmt.Printf("Previous executable %s is still in use and was not deleted: %v\n", previous, err)
		}
	}
	fmt.Printf("Updated and started DeskFerry Agent service at %s\n", target)
	return nil
}

// previousExecutablePath returns where the running executable is moved
// during an update. It removes copies left by earlier updates; when the usual
// name is still in use (a DeskFerry process started from an earlier version
// keeps it open), a unique name is used instead so the update can proceed.
func previousExecutablePath(target string, now time.Time) string {
	previous := target + ".previous"
	if matches, _ := filepath.Glob(target + ".previous-*"); len(matches) > 0 {
		for _, match := range matches {
			_ = os.Remove(match)
		}
	}
	if err := os.Remove(previous); err == nil || os.IsNotExist(err) {
		return previous
	}
	return fmt.Sprintf("%s-%s", previous, now.Format("20060102-150405"))
}

func copyExecutable(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func waitForServiceState(s *mgr.Service, want svc.State, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		status, err := s.Query()
		if err != nil {
			return err
		}
		if status.State == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for service state %s, current state is %s", serviceState(want), serviceState(status.State))
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func loadAgentConfig(opts agentOptions) (config, error) {
	cfg, err := loadConfig(opts.RelayURL, opts.Proxy, opts.RDP, opts.ScreenView, opts.WinRM, opts.SMB, opts.RoomPasswordFile, opts.TCPForwards)
	if err != nil {
		return cfg, err
	}
	cfg.ScreenControl = opts.ScreenControl
	return cfg, cfg.validate()
}

func loadConfig(relayURL, proxyOverride, rdpOverride string, screenView bool, extras ...string) (config, error) {
	winrmOverride, smbOverride, passwordFile, tcpForwards := "", "", "", ""
	if len(extras) > 0 {
		winrmOverride = extras[0]
	}
	if len(extras) > 1 {
		smbOverride = extras[1]
	}
	if len(extras) > 2 {
		passwordFile = extras[2]
	}
	if len(extras) > 3 {
		tcpForwards = extras[3]
	}
	forwards, err := tunnel.ParseTCPForwards(tcpForwards)
	if err != nil {
		return config{}, err
	}
	cfg := config{
		RelayAddrs:       splitRelayURLs(relayURL),
		Proxy:            strings.TrimSpace(proxyOverride),
		RDPAddr:          strings.TrimSpace(rdpOverride),
		WinRMAddr:        strings.TrimSpace(winrmOverride),
		SMBAddr:          strings.TrimSpace(smbOverride),
		RoomPasswordFile: strings.TrimSpace(passwordFile),
		ScreenView:       screenView,
		TCPForwards:      forwards,
	}
	if cfg.RoomPasswordFile != "" {
		data, err := os.ReadFile(cfg.RoomPasswordFile)
		if err != nil {
			return config{}, fmt.Errorf("read room password file: %w", err)
		}
		cfg.RoomPassword, err = winsecret.Unprotect(data)
		if err != nil {
			return config{}, err
		}
	}
	cfg.applyDefaults()
	return cfg, cfg.validate()
}

func (c *config) applyDefaults() {
	c.normalizeRelayAddresses()
	if c.RDPAddr == "" {
		c.RDPAddr = "127.0.0.1:3389"
	}
	if c.RelayAddr == "" {
		c.RelayAddr = defaultRelayURL
		c.normalizeRelayAddresses()
	}
	if c.Proxy == "" {
		c.Proxy = "env"
	}
	if c.MinBackoff == "" {
		c.MinBackoff = "1s"
	}
	if c.MaxBackoff == "" {
		c.MaxBackoff = "60s"
	}
	if c.ConcurrencyLimit == 0 {
		c.ConcurrencyLimit = envPositiveInt("DESKFERRY_MAX_SESSIONS", 32)
	}
	if envBool("DESKFERRY_FORCE_LEGACY") {
		c.LegacyMode = true
	}
}

func (c config) validate() error {
	if c.WinRMAddr != "" && c.RoomPassword == "" {
		return fmt.Errorf("winrm requires a non-empty room password")
	}
	if c.SMBAddr != "" && c.RoomPassword == "" {
		return fmt.Errorf("smb requires a non-empty room password")
	}
	if c.ScreenView && c.RoomPassword == "" {
		return fmt.Errorf("screen viewing requires a non-empty room password")
	}
	if c.ScreenControl && !c.ScreenView {
		return fmt.Errorf("screen control requires screen viewing")
	}
	if len(c.TCPForwards) > 0 && c.RoomPassword == "" {
		return fmt.Errorf("TCP forwards require a non-empty room password")
	}
	if c.SMBAddr != "" {
		if _, _, err := net.SplitHostPort(c.SMBAddr); err != nil {
			return fmt.Errorf("smb target must be host:port: %w", err)
		}
	}
	if c.WinRMAddr != "" {
		if _, _, err := net.SplitHostPort(c.WinRMAddr); err != nil {
			return fmt.Errorf("winrm target must be host:port: %w", err)
		}
	}
	relayAddrs := c.relayAddresses()
	if len(relayAddrs) == 0 {
		return fmt.Errorf("relay_addr is required")
	}
	room := ""
	for _, relayAddr := range relayAddrs {
		if !tunnel.IsWebSocketRelay(relayAddr) {
			return fmt.Errorf("relay URL %q must start with http://, https://, ws://, or wss://", relayAddr)
		}
		if _, err := tunnel.WebSocketEndpoint(relayAddr); err != nil {
			return err
		}
		currentRoom := strings.ToLower(tunnel.RelayRoomToken(relayAddr, ""))
		if room == "" {
			room = currentRoom
		} else if room != currentRoom {
			return fmt.Errorf("all relay URLs must use the same room name; found %q and %q", room, currentRoom)
		}
	}
	minBackoff, err := time.ParseDuration(c.MinBackoff)
	if err != nil || minBackoff <= 0 {
		return fmt.Errorf("min_backoff must be a positive duration")
	}
	maxBackoff, err := time.ParseDuration(c.MaxBackoff)
	if err != nil || maxBackoff < minBackoff {
		return fmt.Errorf("max_backoff must be a duration >= min_backoff")
	}
	if c.ConcurrencyLimit < 1 || c.ConcurrencyLimit > 256 {
		return fmt.Errorf("concurrency_limit must be between 1 and 256")
	}
	return nil
}

func envPositiveInt(name string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (c *config) normalizeRelayAddresses() {
	values := make([]string, 0, 1+len(c.RelayAddrs))
	values = append(values, splitRelayURLs(c.RelayAddr)...)
	for _, relayAddr := range c.RelayAddrs {
		values = append(values, splitRelayURLs(relayAddr)...)
	}
	c.RelayAddrs = uniqueRelayURLs(values)
	if len(c.RelayAddrs) > 0 {
		c.RelayAddr = c.RelayAddrs[0]
	}
}

func (c config) relayAddresses() []string {
	if len(c.RelayAddrs) > 0 {
		return append([]string(nil), c.RelayAddrs...)
	}
	return uniqueRelayURLs(splitRelayURLs(c.RelayAddr))
}

func (c config) withRelayAddress(relayAddr string) config {
	next := c
	next.RelayAddr = strings.TrimSpace(relayAddr)
	next.RelayAddrs = []string{next.RelayAddr}
	next.FailoverRelayAddrs = c.relayAddresses()
	return next
}

func splitRelayURLs(value string) []string {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == '\r' || r == '\n' || r == ',' || r == ';'
	})
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func uniqueRelayURLs(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, value)
	}
	return out
}

func joinRelayURLs(values []string) string {
	return strings.Join(uniqueRelayURLs(values), ";")
}

func installService(opts agentOptions) error {
	if strings.TrimSpace(opts.RelayURL) == "" {
		opts.RelayURL = defaultRelayURL
	}
	if !isElevated() {
		return relaunchElevated(opts)
	}
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to service manager: %w", err)
	}
	defer m.Disconnect()

	args := serviceArgs(opts)
	serviceConfig := serviceInstallConfig(exePath, args)
	s, err := m.CreateService(serviceName, exePath, serviceConfig, args...)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_EXISTS) || strings.Contains(strings.ToLower(err.Error()), "exists") {
			s, err = m.OpenService(serviceName)
			if err != nil {
				return err
			}
			if err := s.UpdateConfig(serviceConfig); err != nil {
				_ = s.Close()
				return fmt.Errorf("update existing service: %w", err)
			}
		} else if isAccessDenied(err) {
			return installScheduledTask(opts)
		} else {
			return fmt.Errorf("create service: %w", err)
		}
	}
	defer s.Close()
	_ = eventlog.InstallAsEventCreate(serviceName, eventlog.Info|eventlog.Warning|eventlog.Error)
	if err := s.Start(); err != nil && !strings.Contains(strings.ToLower(err.Error()), "already") {
		return fmt.Errorf("start service: %w", err)
	}
	fmt.Println("DeskFerry Agent service installed and started")
	return nil
}

func serviceArgs(opts agentOptions) []string {
	return append([]string{"-service"}, opts.args()...)
}

func serviceInstallConfig(exePath string, args []string) mgr.Config {
	return mgr.Config{
		ServiceType:    windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:      mgr.StartAutomatic,
		ErrorControl:   mgr.ErrorNormal,
		BinaryPathName: serviceBinaryPath(exePath, args),
		DisplayName:    "DeskFerry Agent",
		Description:    "Work-side RDP, WinRM, SMB, TCP forward, and optional screen-view backend for DeskFerry.",
	}
}

func serviceBinaryPath(exePath string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, syscall.EscapeArg(exePath))
	for _, arg := range args {
		parts = append(parts, syscall.EscapeArg(arg))
	}
	return strings.Join(parts, " ")
}

func uninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	_, _ = s.Control(svc.Stop)
	if err := s.Delete(); err != nil {
		return err
	}
	_ = eventlog.Remove(serviceName)
	fmt.Println("DeskFerry Agent service removed")
	return nil
}

func printStatus() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return err
	}
	fmt.Printf("service=%s version=%s state=%s accepts=%d\n", serviceName, buildinfo.Version, serviceState(status.State), status.Accepts)
	return nil
}

func runService(opts agentOptions) error {
	return svc.Run(serviceName, &agentService{opts: opts})
}

type agentService struct {
	opts agentOptions
}

func (s *agentService) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange
	changes <- svc.Status{State: svc.StartPending}
	cfg, err := loadAgentConfig(s.opts)
	if err != nil {
		logEvent(eventlog.Error, "load config failed: %v", err)
		return false, 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	sessions := make(chan struct{}, 1)
	errCh := make(chan error, 1)
	startLocalScreen(ctx, cfg)
	go func() {
		errCh <- runFollowingUIProxy(ctx, cfg, sessions)
	}()
	changes <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case req := <-requests:
			switch req.Cmd {
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				<-errCh
				return false, 0
			case svc.Interrogate:
				changes <- req.CurrentStatus
			case svc.SessionChange:
				select {
				case sessions <- struct{}{}:
				default:
				}
			}
		case err := <-errCh:
			cancel()
			if err != nil {
				logEvent(eventlog.Error, "agent stopped: %v", err)
				return false, 1
			}
			return false, 0
		}
	}
}

func run(ctx context.Context, cfg config) error {
	return runWebSocketPools(ctx, cfg)
}

func runWebSocketPools(ctx context.Context, cfg config) error {
	return runWebSocketPoolsWithSessions(ctx, ctx, cfg, make(chan struct{}, cfg.ConcurrencyLimit))
}

func runWebSocketPoolsWithSessions(ctx, sessionCtx context.Context, cfg config, limiter chan struct{}) error {
	targets := []serviceTarget{{Service: tunnel.ServiceRDP, Address: cfg.RDPAddr}}
	if cfg.WinRMAddr != "" {
		targets = append(targets, serviceTarget{Service: tunnel.ServiceWinRM, Address: cfg.WinRMAddr})
	}
	if cfg.SMBAddr != "" {
		targets = append(targets, serviceTarget{Service: tunnel.ServiceSMB, Address: cfg.SMBAddr})
	}
	if cfg.ScreenView {
		targets = append(targets, serviceTarget{Service: tunnel.ServiceScreen, Address: "interactive desktop", Interactive: true})
		if cfg.ScreenControl {
			// Clipboard sync for screen sessions, on a connection of its own.
			targets = append(targets, serviceTarget{Service: tunnel.ServiceClipboard, Address: "screen session clipboard", Clipboard: true})
			if changed, err := screenview.EnableSoftwareSAS(); err != nil {
				log.Printf("screen control: could not allow services to send Ctrl+Alt+Del: %v", err)
			} else if changed {
				log.Printf("screen control: set policy SoftwareSASGeneration=1 so remote Ctrl+Alt+Del works")
			}
		}
	}
	for _, forward := range cfg.TCPForwards {
		targets = append(targets, serviceTarget{Service: forward.Service(), Address: forward.Target, Forward: true})
	}
	var wg sync.WaitGroup
	relayAddrs := cfg.relayAddresses()
	agentID, err := loadOrCreateAgentID()
	if err != nil {
		log.Printf("using temporary agent identity: %v", err)
	}
	if agentID == "" {
		agentID, _ = randomAgentID()
	}
	relayLogs.SetInstance(agentID)
	for _, relayAddr := range relayAddrs {
		relayLogs.StartTarget(ctx, remotelog.Target{RelayAddr: relayAddr, Proxy: cfg.Proxy, RoomPassword: cfg.RoomPassword})
	}
	log.Printf("starting websocket agent controls for %d relay URL(s), %d service(s), concurrency=%d legacy=%t", len(relayAddrs), len(targets), cfg.ConcurrencyLimit, cfg.LegacyMode)
	for _, relayAddr := range relayAddrs {
		relayCfg := cfg.withRelayAddress(relayAddr)
		wg.Add(1)
		go func(slotCfg config) {
			defer wg.Done()
			runRelayAgent(ctx, sessionCtx, slotCfg, agentID, targets, limiter)
		}(relayCfg)
	}
	<-ctx.Done()
	wg.Wait()
	return nil
}

var errControlUnsupported = errors.New("relay does not support protocol v2 control channels")

func runRelayAgent(ctx, sessionCtx context.Context, cfg config, agentID string, targets []serviceTarget, limiter chan struct{}) {
	if cfg.LegacyMode {
		runLegacyPools(ctx, cfg, agentID, targets)
		return
	}
	minBackoff, _ := time.ParseDuration(cfg.MinBackoff)
	maxBackoff, _ := time.ParseDuration(cfg.MaxBackoff)
	backoff := minBackoff
	for ctx.Err() == nil {
		connected, err := runAgentControlOnce(ctx, sessionCtx, cfg, agentID, targets, limiter)
		if errors.Is(err, errControlUnsupported) {
			log.Printf("relay %s does not support protocol v2; using legacy slots for rollback compatibility", cfg.RelayAddr)
			runLegacyPools(ctx, cfg, agentID, targets)
			return
		}
		if ctx.Err() != nil {
			return
		}
		delay, next := reconnectDelay(backoff, minBackoff, maxBackoff, connected)
		backoff = next
		log.Printf("agent control relay=%s disconnected: %v; reconnecting in %s", cfg.RelayAddr, err, delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func runLegacyPools(ctx context.Context, cfg config, agentID string, targets []serviceTarget) {
	const slots = 4
	var wg sync.WaitGroup
	for _, target := range targets {
		// Legacy relays predate screen viewing and TCP forwards.
		if target.Interactive || target.Forward || target.Clipboard {
			continue
		}
		for i := 0; i < slots; i++ {
			wg.Add(1)
			go func(slot int, service serviceTarget) {
				defer wg.Done()
				runWebSocketSlot(ctx, cfg, slot, agentID, service)
			}(i+1, target)
		}
	}
	<-ctx.Done()
	wg.Wait()
}

type controlWriter struct {
	mu sync.Mutex
	ws tunnel.MessageConn
}

func (w *controlWriter) send(ctx context.Context, message tunnel.ControlMessage) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return tunnel.WriteControlMessage(writeCtx, w.ws, message)
}

func monitorControlHeartbeat(ctx context.Context, relayAddr string, ws tunnel.MessageConn, writer *controlWriter, lastInbound *atomic.Int64) {
	monitorControlHeartbeatWithTiming(ctx, relayAddr, ws, writer, lastInbound, controlHeartbeatInterval, controlHeartbeatTimeout)
}

func monitorControlHeartbeatWithTiming(ctx context.Context, relayAddr string, ws tunnel.MessageConn, writer *controlWriter, lastInbound *atomic.Int64, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		last := time.Unix(0, lastInbound.Load())
		if elapsed := time.Since(last); elapsed >= timeout {
			log.Printf("agent control relay=%s heartbeat timed out after=%s; replacing stale connection", relayAddr, elapsed.Round(time.Millisecond))
			tunnel.CloseMessageConn(ws)
			return
		}
		if err := writer.send(ctx, tunnel.ControlMessage{Type: tunnel.MessageControlPing}); err != nil {
			log.Printf("agent control relay=%s heartbeat write failed: %v", relayAddr, err)
			tunnel.CloseMessageConn(ws)
			return
		}
	}
}

func runAgentControlOnce(ctx, sessionCtx context.Context, cfg config, agentID string, targets []serviceTarget, limiter chan struct{}) (bool, error) {
	headers := http.Header{}
	tunnel.AddProtocolV2Header(headers)
	headers.Set(tunnel.HeaderAgentInstance, agentID)
	headers.Set(tunnel.HeaderConcurrency, strconv.Itoa(cfg.ConcurrencyLimit))
	services := make([]string, 0, len(targets))
	targetByService := make(map[string]serviceTarget, len(targets))
	for _, target := range targets {
		services = append(services, target.Service)
		targetByService[target.Service] = target
	}
	headers.Set(tunnel.HeaderAgentServices, strings.Join(services, ","))
	tunnel.AddRoomPasswordHeader(headers, cfg.RelayAddr, "", cfg.RoomPassword)
	ws, err := tunnel.DialMessageConnWithHeaders(ctx, cfg.RelayAddr, cfg.Proxy, tunnel.RoleAgentControl, "", headers)
	if err != nil {
		return false, err
	}
	defer tunnel.CloseMessageConn(ws)
	readyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	heartbeatSupported, err := tunnel.AwaitControlReadyInfo(readyCtx, ws)
	cancel()
	if err != nil {
		if tunnel.IsTerminalSessionError(err) && strings.Contains(strings.ToLower(err.Error()), "missing relay role") {
			return false, errControlUnsupported
		}
		return false, err
	}
	writer := &controlWriter{ws: ws}
	var lastInbound atomic.Int64
	lastInbound.Store(time.Now().UnixNano())
	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()
	if heartbeatSupported {
		go monitorControlHeartbeat(heartbeatCtx, cfg.RelayAddr, ws, writer, &lastInbound)
	}
	log.Printf("agent control connected relay=%s room=%s services=%s concurrency=%d heartbeat=%t via=%s", cfg.RelayAddr, tunnel.RelayRoomToken(cfg.RelayAddr, ""), strings.Join(services, ","), cfg.ConcurrencyLimit, heartbeatSupported, tunnel.ProxySpecForLog(cfg.Proxy))
	for {
		message, err := tunnel.ReadControlMessage(ctx, ws)
		if err != nil {
			return true, err
		}
		lastInbound.Store(time.Now().UnixNano())
		if message.Type == tunnel.MessageControlPong {
			continue
		}
		if message.Type != tunnel.MessageSessionOffer {
			continue
		}
		if err := tunnel.ValidateSessionOffer(message, tunnel.RelayRoomToken(cfg.RelayAddr, ""), agentID); err != nil {
			result := tunnel.MessageUnsupportedVersion
			if message.ProtocolVersion == tunnel.ProtocolVersion2 {
				result = tunnel.MessageServiceDisabled
			}
			_ = writer.send(ctx, tunnel.ControlMessage{Type: result, SessionID: message.SessionID, Reason: err.Error()})
			continue
		}
		target, enabled := targetByService[message.Service]
		if !enabled {
			_ = writer.send(ctx, tunnel.ControlMessage{Type: tunnel.MessageServiceDisabled, SessionID: message.SessionID, Reason: "requested service is disabled"})
			continue
		}
		select {
		case limiter <- struct{}{}:
			go serveOfferedSession(sessionCtx, cfg, agentID, target, message, writer, limiter)
		default:
			_ = writer.send(ctx, tunnel.ControlMessage{Type: tunnel.MessageBusy, SessionID: message.SessionID, Reason: "work agent concurrency limit reached"})
			log.Printf("session rejected busy relay=%s session=%s service=%s concurrency=%d", cfg.RelayAddr, message.SessionID, message.Service, cfg.ConcurrencyLimit)
		}
	}
}

func serveOfferedSession(parent context.Context, cfg config, agentID string, target serviceTarget, offer tunnel.ControlMessage, writer *controlWriter, limiter chan struct{}) {
	defer func() { <-limiter }()
	sessionCtx, cancel := context.WithTimeout(parent, tunnel.OfferLifetime(offer))
	defer cancel()
	started := time.Now()
	var localConn net.Conn
	var err error
	if target.Clipboard {
		// The screen session this channel belongs to is named on its first
		// line, which arrives only after the relay session is set up.
		localConn = nil
	} else if target.Interactive {
		localConn, err = launchScreenCaptureHelper(screenHelperPreamble(cfg))
	} else {
		var dialer net.Dialer
		localConn, err = dialer.DialContext(sessionCtx, "tcp", target.Address)
	}
	if err != nil {
		reason := "local service unavailable"
		if target.Interactive {
			// Say why the screen cannot be shown. Other services keep their
			// targets to themselves.
			reason = tunnel.CleanReason(err.Error())
		}
		_ = writer.send(parent, tunnel.ControlMessage{Type: tunnel.MessageServiceDisabled, SessionID: offer.SessionID, Reason: reason})
		log.Printf("session offer local dial failed relay=%s session=%s service=%s target=%s duration=%s error=%v", cfg.RelayAddr, offer.SessionID, target.Service, target.Address, time.Since(started).Round(time.Millisecond), err)
		return
	}
	if err := writer.send(parent, tunnel.ControlMessage{Type: tunnel.MessageAccept, SessionID: offer.SessionID, Heartbeat: offer.Heartbeat}); err != nil {
		closeLocalConn(localConn)
		return
	}
	headers := http.Header{}
	tunnel.AddProtocolV2Header(headers)
	headers.Set(tunnel.HeaderAgentInstance, agentID)
	headers.Set(tunnel.HeaderSessionID, offer.SessionID)
	if offer.Resumable {
		headers.Set(tunnel.HeaderResumable, "1")
	}
	tunnel.AddRoomPasswordHeader(headers, cfg.RelayAddr, "", cfg.RoomPassword)
	tunnel.AddServiceHeader(headers, target.Service)
	// Once accepted, the relay may already have paired the session even when
	// this side never saw the handshake complete (a slow proxy can deliver the
	// upgrade to the relay but not the response back in time). Tell the relay
	// the session is over so it fails the Home client now, instead of holding
	// the paired session open for the whole resume window.
	abandon := func() {
		_ = writer.send(parent, tunnel.ControlMessage{Type: tunnel.MessageSessionClosed, SessionID: offer.SessionID, Service: target.Service, Reason: "agent-connect-failed"})
	}
	ws, err := tunnel.DialMessageConnWithHeaders(sessionCtx, cfg.RelayAddr, cfg.Proxy, tunnel.RoleAgentSession, "", headers)
	if err != nil {
		closeLocalConn(localConn)
		abandon()
		log.Printf("agent session dial failed relay=%s session=%s service=%s duration=%s error=%v", cfg.RelayAddr, offer.SessionID, target.Service, time.Since(started).Round(time.Millisecond), err)
		return
	}
	ready, err := tunnel.AwaitSessionReadyInfoResult(sessionCtx, ws)
	if err != nil {
		closeLocalConn(localConn)
		tunnel.CloseMessageConn(ws)
		abandon()
		log.Printf("agent session rejected relay=%s session=%s service=%s error=%v", cfg.RelayAddr, offer.SessionID, target.Service, err)
		return
	}
	cancel()
	stream := net.Conn(tunnel.MessageNetConn(parent, ws))
	if offer.Resumable {
		stream = tunnel.NewResumableWebSocketConn(parent, ws, tunnel.ResumableWebSocketOptions{RelayAddr: cfg.RelayAddr, AlternateRelayAddrs: cfg.FailoverRelayAddrs, Proxy: cfg.Proxy, SessionID: offer.SessionID, Side: "agent", RoomProof: tunnel.RoomPasswordProof(cfg.RelayAddr, "", cfg.RoomPassword), Service: target.Service, Heartbeat: ready.Heartbeat, ResumeWindow: tunnel.SessionResumeWindow(target.Service), Logf: log.Printf})
	}
	log.Printf("session ready relay=%s session=%s service=%s target=%s heartbeat=%t setup_duration=%s", cfg.RelayAddr, offer.SessionID, target.Service, target.Address, ready.Heartbeat, time.Since(started).Round(time.Millisecond))
	pipeStream := stream
	if target.Interactive {
		pipeStream = drainScreenResponse(stream)
	}
	if target.Clipboard {
		clipboard, err := connectClipboardChannel(stream)
		if err != nil {
			_ = stream.Close()
			_ = writer.send(parent, tunnel.ControlMessage{Type: tunnel.MessageSessionClosed, SessionID: offer.SessionID, Service: target.Service, Reason: "clipboard-session-unknown"})
			log.Printf("clipboard channel refused relay=%s session=%s error=%v", cfg.RelayAddr, offer.SessionID, err)
			return
		}
		localConn = clipboard
	}
	result := tunnel.PipeWithResult(pipeStream, localConn)
	_ = writer.send(parent, tunnel.ControlMessage{Type: tunnel.MessageSessionClosed, SessionID: offer.SessionID, Service: target.Service, Reason: result.EndInitiator("relay", "local_"+target.Service)})
	log.Printf("session closed relay=%s session=%s service=%s duration=%s end_initiator=%s relay_to_local_bytes=%d local_to_relay_bytes=%d", cfg.RelayAddr, offer.SessionID, target.Service, result.Duration.Round(time.Millisecond), result.EndInitiator("relay", "local_"+target.Service), result.AToB.Bytes, result.BToA.Bytes)
}

// screenHelperPreamble configures the capture helper for one screen session,
// whether it arrives through a relay or the local screen pipe.
func screenHelperPreamble(cfg config) screenview.HelperPreamble {
	return screenview.HelperPreamble{
		DeskFerryHelper: 1,
		ScreenKey:       screenview.DeriveScreenKeyForRelay(cfg.RelayAddr, cfg.RoomPassword),
		ControlAllowed:  cfg.ScreenControl,
	}
}

type serviceTarget struct {
	Service     string
	Address     string
	Interactive bool
	// Clipboard marks the clipboard channel of live screen sessions.
	Clipboard bool
	// Forward marks a TCP forward target configured with -tcp-forward.
	Forward bool
}

func runWebSocketSlot(ctx context.Context, cfg config, slot int, agentID string, target serviceTarget) {
	minBackoff, _ := time.ParseDuration(cfg.MinBackoff)
	maxBackoff, _ := time.ParseDuration(cfg.MaxBackoff)
	backoff := minBackoff
	for ctx.Err() == nil {
		connected, err := runWebSocketOnce(ctx, cfg, slot, agentID, target)
		if ctx.Err() != nil {
			return
		}
		delay, nextBackoff := reconnectDelay(backoff, minBackoff, maxBackoff, connected)
		backoff = nextBackoff
		log.Printf("websocket agent service=%s slot=%d for relay %s disconnected: %v; reconnecting in %s", target.Service, slot, cfg.RelayAddr, err, delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func reconnectDelay(backoff, minBackoff, maxBackoff time.Duration, connected bool) (time.Duration, time.Duration) {
	if connected {
		return minBackoff, minBackoff
	}
	nextBackoff := backoff * 2
	if nextBackoff > maxBackoff {
		nextBackoff = maxBackoff
	}
	return backoff, nextBackoff
}

func runWebSocketOnce(ctx context.Context, cfg config, slot int, agentID string, target serviceTarget) (bool, error) {
	connectedAt := time.Now()
	headers := http.Header{}
	if agentID != "" {
		headers.Set(agentIDHeader, agentID)
		headers.Set(agentSlotHeader, strconv.Itoa(slot))
	}
	headers.Set(tunnel.HeaderResumable, "1")
	tunnel.AddRoomPasswordHeader(headers, cfg.RelayAddr, "", cfg.RoomPassword)
	tunnel.AddServiceHeader(headers, target.Service)
	ws, err := tunnel.DialMessageConnWithHeaders(ctx, cfg.RelayAddr, cfg.Proxy, tunnel.RoleAgent, "", headers)
	if err != nil {
		return false, fmt.Errorf("dial after %s: %w", time.Since(connectedAt).Round(time.Millisecond), err)
	}
	defer tunnel.CloseMessageConn(ws)

	log.Printf("websocket agent service=%s slot=%d connected to relay %s via %s", target.Service, slot, cfg.RelayAddr, tunnel.ProxySpecForLog(cfg.Proxy))
	sessionID, err := tunnel.AwaitWebSocketStartSession(ctx, ws)
	if err != nil {
		return true, fmt.Errorf("wait for pairing after %s: %w", time.Since(connectedAt).Round(time.Millisecond), err)
	}
	pairedAt := time.Now()
	log.Printf("websocket agent service=%s slot=%d paired on relay %s after idle=%s; forwarding to %s", target.Service, slot, cfg.RelayAddr, pairedAt.Sub(connectedAt).Round(time.Millisecond), target.Address)
	stream := net.Conn(tunnel.MessageNetConn(ctx, ws))
	if sessionID != "" {
		stream = tunnel.NewResumableWebSocketConn(ctx, ws, tunnel.ResumableWebSocketOptions{
			RelayAddr: cfg.RelayAddr,
			Proxy:     cfg.Proxy,
			SessionID: sessionID,
			Side:      "agent",
			RoomProof: tunnel.RoomPasswordProof(cfg.RelayAddr, "", cfg.RoomPassword),
			Service:   target.Service,
			Logf:      log.Printf,
		})
	}
	handleStream(ctx, stream, target, cfg.RelayAddr, slot)
	return true, fmt.Errorf("paired stream completed after %s", time.Since(pairedAt).Round(time.Millisecond))
}

func loadOrCreateAgentID() (string, error) {
	path, pathErr := agentIDPath()
	if pathErr == nil {
		if data, err := os.ReadFile(path); err == nil {
			if id := cleanAgentIdentity(string(data)); id != "" {
				return id, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			if id, genErr := randomAgentID(); genErr == nil {
				return id, fmt.Errorf("read agent identity: %w", err)
			}
			return "", fmt.Errorf("read agent identity: %w", err)
		}
	}

	id, err := randomAgentID()
	if err != nil {
		if pathErr != nil {
			return "", fmt.Errorf("%v; generate agent identity: %w", pathErr, err)
		}
		return "", err
	}
	if pathErr != nil {
		return id, pathErr
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return id, fmt.Errorf("create agent identity directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(id+"\n"), 0600); err != nil {
		return id, fmt.Errorf("write agent identity: %w", err)
	}
	return id, nil
}

func agentIDPath() (string, error) {
	base := strings.TrimSpace(os.Getenv("ProgramData"))
	if base == "" {
		base = strings.TrimSpace(os.Getenv("APPDATA"))
	}
	if base == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		base = dir
	}
	return filepath.Join(base, "DeskFerry", "agent-id"), nil
}

func randomAgentID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(data[:]), nil
}

func cleanAgentIdentity(value string) string {
	value = strings.TrimSpace(value)
	var b strings.Builder
	for _, r := range value {
		if b.Len() >= 64 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
	}
	return b.String()
}

func selfTest(parent context.Context, cfg config) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var d net.Dialer
	log.Printf("self-test local RDP target: %s", cfg.RDPAddr)
	rdpConn, err := d.DialContext(ctx, "tcp", cfg.RDPAddr)
	if err != nil {
		return fmt.Errorf("local RDP target %s is not reachable: %w", cfg.RDPAddr, err)
	}
	_ = rdpConn.Close()
	if cfg.WinRMAddr != "" {
		log.Printf("self-test local WinRM target: %s", cfg.WinRMAddr)
		winrmConn, err := d.DialContext(ctx, "tcp", cfg.WinRMAddr)
		if err != nil {
			return fmt.Errorf("local WinRM target %s is not reachable: %w", cfg.WinRMAddr, err)
		}
		_ = winrmConn.Close()
	}
	if cfg.SMBAddr != "" {
		log.Printf("self-test local SMB target: %s", cfg.SMBAddr)
		smbConn, err := d.DialContext(ctx, "tcp", cfg.SMBAddr)
		if err != nil {
			return fmt.Errorf("local SMB target %s is not reachable: %w", cfg.SMBAddr, err)
		}
		_ = smbConn.Close()
	}

	var failures []error
	for _, relayAddr := range cfg.relayAddresses() {
		relayCfg := cfg.withRelayAddress(relayAddr)
		if err := selfTestRelay(ctx, relayCfg); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", relayAddr, err))
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	return nil
}

func selfTestRelay(ctx context.Context, cfg config) error {
	log.Printf("self-test relay target: %s via %s", cfg.RelayAddr, tunnel.ProxySpecForLog(cfg.Proxy))
	headers := http.Header{}
	tunnel.AddRoomPasswordHeader(headers, cfg.RelayAddr, "", cfg.RoomPassword)
	ws, err := tunnel.DialMessageConnWithHeaders(ctx, cfg.RelayAddr, cfg.Proxy, tunnel.RoleProbe, "", headers)
	if err != nil {
		return fmt.Errorf("websocket relay connection test failed: %w. %s", err, relayDialHint(err, cfg))
	}
	tunnel.CloseMessageConn(ws)
	return nil
}

func relayDialHint(err error, cfg config) string {
	errText := strings.ToLower(err.Error())
	if strings.Contains(errText, "proxy connect") {
		return fmt.Sprintf(
			"The proxy rejected WebSocket CONNECT and the HTTP-stream fallback also failed. Confirm that the proxy can forward ordinary POST/GET requests to a configured plain-HTTP relay, or permits CONNECT to %s on port %s. If the work network allows direct outbound connections, rerun the agent without -proxy.",
			cfg.RelayAddr,
			relayPortForHint(cfg.RelayAddr),
		)
	}
	if strings.Contains(errText, "dial proxy") {
		return fmt.Sprintf("Confirm that the configured proxy %s is reachable from this PC.", tunnel.ProxySpecForLog(cfg.Proxy))
	}
	return "Confirm that the Azure relay URL is current, WebSockets are enabled, and the selected relay endpoint is reachable from this PC."
}

func relayPortForHint(addr string) string {
	if tunnel.IsWebSocketRelay(addr) {
		u, err := url.Parse(strings.TrimSpace(addr))
		if err == nil {
			if port := u.Port(); port != "" {
				return port
			}
			switch strings.ToLower(u.Scheme) {
			case "https", "wss":
				return "443"
			case "http", "ws":
				return "80"
			}
		}
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "the configured relay port"
	}
	return port
}

func handleStream(ctx context.Context, stream net.Conn, target serviceTarget, relayAddr string, slot int) {
	started := time.Now()
	var d net.Dialer
	localConn, err := d.DialContext(ctx, "tcp", target.Address)
	if err != nil {
		log.Printf("%s stream slot=%d relay=%s target=%s dial failed after %s: %v", strings.ToUpper(target.Service), slot, relayAddr, target.Address, time.Since(started).Round(time.Millisecond), err)
		_ = stream.Close()
		return
	}
	log.Printf("%s stream slot=%d relay=%s target=%s opened local=%s remote=%s dial_duration=%s", strings.ToUpper(target.Service), slot, relayAddr, target.Address, localConn.LocalAddr(), localConn.RemoteAddr(), time.Since(started).Round(time.Millisecond))
	result := tunnel.PipeWithResult(stream, localConn)
	log.Printf("%s stream slot=%d relay=%s target=%s ended duration=%s end_initiator=%s relay_to_local_bytes=%d relay_to_local_error=%v local_to_relay_bytes=%d local_to_relay_error=%v", strings.ToUpper(target.Service), slot, relayAddr, target.Address, result.Duration.Round(time.Millisecond), result.EndInitiator("relay", "local_"+target.Service), result.AToB.Bytes, result.AToB.CopyErr, result.BToA.Bytes, result.BToA.CopyErr)
}

func installScheduledTask(opts agentOptions) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	out, err := exec.Command("schtasks", "/Create", "/TN", "DeskFerry Agent", "/SC", "ONLOGON", "/TR", scheduledTaskCommand(exePath, opts), "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("service install requires admin and Scheduled Task fallback failed: %v: %s", err, out)
	}
	fmt.Println("Installed Scheduled Task fallback for current-user logon")
	return nil
}

// scheduledTaskCommand is the logon task's command line. The merged
// executable routes plain -console to the Home app, so the task selects the
// Work agent's foreground mode with -work-console.
func scheduledTaskCommand(exePath string, opts agentOptions) string {
	args := []string{syscall.EscapeArg(exePath), "-work-console"}
	for _, arg := range opts.args() {
		args = append(args, syscall.EscapeArg(arg))
	}
	return strings.Join(args, " ")
}

func relaunchElevated(opts agentOptions) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	args := append([]string{"-install"}, opts.args()...)
	verb, _ := windows.UTF16PtrFromString("runas")
	exe, _ := windows.UTF16PtrFromString(exePath)
	params, _ := windows.UTF16PtrFromString(joinWindowsArgs(args))
	if err := windows.ShellExecute(0, verb, exe, params, nil, windows.SW_NORMAL); err != nil {
		if isAccessDenied(err) {
			return installScheduledTask(opts)
		}
		return err
	}
	fmt.Println("Elevation requested; continue in the UAC-launched configurator window")
	return nil
}

func isElevated() bool {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

func isAccessDenied(err error) bool {
	return err == windows.ERROR_ACCESS_DENIED || strings.Contains(strings.ToLower(err.Error()), "access is denied")
}

func joinWindowsArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, strconv.Quote(arg))
	}
	return strings.Join(quoted, " ")
}

func serviceState(state svc.State) string {
	switch state {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start_pending"
	case svc.StopPending:
		return "stop_pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue_pending"
	case svc.PausePending:
		return "pause_pending"
	case svc.Paused:
		return "paused"
	default:
		return fmt.Sprintf("unknown(%d)", state)
	}
}

func logEvent(kind uint16, format string, args ...any) {
	elog, err := eventlog.Open(serviceName)
	if err != nil {
		log.Printf(format, args...)
		return
	}
	defer elog.Close()
	msg := fmt.Sprintf(format, args...)
	switch kind {
	case eventlog.Error:
		_ = elog.Error(1, msg)
	case eventlog.Warning:
		_ = elog.Warning(1, msg)
	default:
		_ = elog.Info(1, msg)
	}
}
