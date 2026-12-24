//go:build windows

package homewindows

import (
	"context"
	"crypto/tls"
	"encoding/json"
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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"deskferry/internal/buildinfo"
	"deskferry/internal/diaglog"
	"deskferry/internal/homenetwork"
	"deskferry/internal/remotelog"
	"deskferry/internal/screenagent"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/internal/uiproxy"
	"deskferry/internal/wincred"
	"deskferry/internal/winsecret"
	"deskferry/internal/winservice"
	"deskferry/windows/uikit"
)

const (
	defaultRelayURL        = "https://test-officialwebsite.azurewebsites.net/relay/workdesk"
	defaultAzureRelayBase  = "https://test-officialwebsite.azurewebsites.net/relay"
	defaultOCIRelayBase    = "http://217.142.228.117/relay"
	defaultRoomName        = "workdesk"
	defaultListenAddr      = "127.0.0.1:3390"
	defaultWinRMListenAddr = "127.0.0.1:3391"
	homeWindowWidth        = 1360
	homeWindowHeight       = 880
	homeWindowMinWidth     = 1180
	homeWindowMinHeight    = 640
	singleInstanceName     = `Global\DeskFerryHomeAgent`
)

var relayLogs = remotelog.New("home-agent-windows")
var relayLogsTargetMu sync.Mutex
var relayLogsTargetCancel context.CancelFunc
var smbProfileSyncPending atomic.Bool

type config struct {
	ListenAddr          string               `json:"listen_addr"`
	RelayAddr           string               `json:"relay_addr"`
	RelayAddrs          []string             `json:"relay_addrs,omitempty"`
	Proxy               string               `json:"proxy"`
	RDPUser             string               `json:"rdp_user,omitempty"`
	WinRMListenAddr     string               `json:"winrm_listen_addr,omitempty"`
	WinRMUser           string               `json:"winrm_user,omitempty"`
	RoomProof           string               `json:"room_proof,omitempty"`
	Destinations        []destinationProfile `json:"destinations,omitempty"`
	SelectedDestination string               `json:"selected_destination,omitempty"`
	// TCPForwards overrides the selected destination's forward listeners for
	// one run, from -tcp-forward. It is never saved.
	TCPForwards string `json:"-"`
}

type destinationProfile struct {
	Name            string   `json:"name"`
	RelayAddrs      []string `json:"relay_addrs"`
	RelayBases      []string `json:"relay_bases,omitempty"`
	Room            string   `json:"room,omitempty"`
	Proxy           string   `json:"proxy,omitempty"`
	RoomProof       string   `json:"room_proof,omitempty"`
	WindowsUser     string   `json:"windows_user,omitempty"`
	PasswordlessRDP bool     `json:"passwordless_rdp,omitempty"`
	SMBAlias        string   `json:"smb_alias,omitempty"`
	// TCPForwards lists loopback listeners as "localPort=forwardPort" entries
	// separated by semicolons; each reaches the Work agent's forward port.
	TCPForwards string `json:"tcp_forwards,omitempty"`
}

type relayURLFlag []string

func (f *relayURLFlag) Set(value string) error {
	*f = append(*f, splitRelayURLs(value)...)
	return nil
}

func (f *relayURLFlag) String() string {
	return joinRelayURLs([]string(*f))
}

type clientApp struct {
	mw *walk.MainWindow
	ni *walk.NotifyIcon

	// viewers are the open Screen Viewer windows by destination (UI thread).
	viewers map[string]*screenViewer

	relayList          *walk.ListBox
	relayEdit          *walk.LineEdit
	relayAdd           *walk.PushButton
	relayUpdate        *walk.PushButton
	relayDelete        *walk.PushButton
	relayUp            *walk.PushButton
	relayDown          *walk.PushButton
	roomName           *walk.LineEdit
	destinationList    *walk.ComboBox
	destinationEdit    *walk.LineEdit
	destinationAdd     *walk.PushButton
	destinationRename  *walk.PushButton
	destinationDelete  *walk.PushButton
	listenAddr         *walk.LineEdit
	proxy              *walk.LineEdit
	rdpUser            *walk.LineEdit
	rdpPass            *walk.LineEdit
	smbAlias           *walk.LineEdit
	smbUNCPreview      *walk.LineEdit
	roomPass           *walk.LineEdit
	clearRoomPassword  *walk.CheckBox
	rdpDecodingMode    *walk.ComboBox
	rdpDecodingAdvice  *walk.TextEdit
	applyRDPDecoding   *walk.PushButton
	winrmListen        *walk.LineEdit
	winrmCommand       *walk.TextEdit
	winrmOutput        *walk.TextEdit
	executeWinRMButton *walk.PushButton
	saveWindowsButton  *walk.PushButton
	forwardList        *walk.ListBox
	forwardLocal       *walk.LineEdit
	forwardRemote      *walk.LineEdit
	forwardAdd         *walk.PushButton
	forwardUpdate      *walk.PushButton
	forwardDelete      *walk.PushButton

	overallStatus *uikit.StatusChip
	tunnelStatus  *uikit.StatusChip
	workStatus    *uikit.StatusChip
	homeStatus    *uikit.StatusChip
	sessionStatus *uikit.StatusChip
	rdpStatus     *walk.Label
	workTarget    *walk.Label
	relayStatus   *walk.Label
	details       *walk.TextEdit
	logView       *walk.TextEdit

	connectButton *uikit.AccentButton
	openRDPButton *walk.PushButton

	trayOpen    *walk.Action
	trayConnect *walk.Action
	trayStop    *walk.Action
	trayRDP     *walk.Action

	mu                  sync.Mutex
	cfg                 config
	relayURLs           []string
	destinations        []destinationProfile
	selectedDestination int
	changingDestination bool
	relayDragIndex      int
	relayDragStartY     int
	relayDragging       bool
	cancel              context.CancelFunc
	listener            net.Listener
	winrmListener       net.Listener
	tcpForwards         []openTCPForward
	activeLocal         int
	rdpRoutes           map[string]string
	activeWinRM         int
	statusCancel        context.CancelFunc
	dashboardCancel     context.CancelFunc
	connectChecking     bool
	winRMSession        *winRMSessionManager
	exiting             bool
}

type relaySnapshot struct {
	Service string              `json:"service"`
	Time    time.Time           `json:"time"`
	Rooms   []relayRoomSnapshot `json:"rooms"`
}

type relayRoomSnapshot struct {
	ID                       string    `json:"id"`
	WaitingAgents            int       `json:"waiting_agents"`
	ControlConnections       int       `json:"control_connections"`
	ActivePairs              int       `json:"active_pairs"`
	TotalPairs               int64     `json:"total_pairs"`
	LastAgentRemote          string    `json:"last_agent_remote"`
	LastAgentConnectedAt     time.Time `json:"last_agent_connected_at"`
	HomeAgentConnected       bool      `json:"home_agent_connected"`
	HomeAgentRemote          string    `json:"home_agent_remote"`
	HomeAgentConnectedAt     time.Time `json:"home_agent_connected_at"`
	LastClientRemote         string    `json:"last_client_remote"`
	LastClientConnectedAt    time.Time `json:"last_client_connected_at"`
	LastClientDisconnectedAt time.Time `json:"last_client_disconnected_at"`
}

type relaySummary struct {
	Room         string
	RelayAddr    string
	WorkOnline   bool
	HomeOnline   bool
	Waiting      int
	Active       int
	Total        int64
	LastClient   string
	LastAgent    string
	LastHome     string
	CheckedAt    time.Time
	RelayDetails []string
}

func Main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	var relayURLs relayURLFlag
	var listenAddr string
	var proxyFlag string
	var logRetentionDays int
	var consoleMode bool
	var smokeTest bool
	var destinationFlag string
	var winRMCommand string
	var winRMCommandFile string
	var winRMTimeout time.Duration
	var syncSMBProfile bool
	var screenshot string
	var screenshotStream string
	var screenInterval time.Duration
	var screenCount int
	var setRDPDecodingModeFlag string
	var tcpForwards tcpForwardFlag
	var agentMCP, agentJSON, agentLocal, agentYield, agentScreenshotAfter bool
	var agentMaxWidth, agentMaxHeight, agentMinFPS int
	flag.Var(&relayURLs, "relay-url", "relay room URL; repeat to add fallback URLs")
	flag.StringVar(&listenAddr, "listen", "", "local RDP listen address")
	flag.StringVar(&proxyFlag, "proxy", "", "proxy: env, direct, or http(s)://host:port")
	flag.IntVar(&logRetentionDays, "log-retention-days", diaglog.DefaultRetentionDays, "number of calendar days of diagnostic logs to retain")
	flag.BoolVar(&consoleMode, "console", false, "run in the foreground instead of the control panel")
	flag.BoolVar(&smokeTest, "ui-smoke-test", false, "start and close the GUI")
	flag.StringVar(&destinationFlag, "destination", "", "saved destination profile to use")
	flag.StringVar(&winRMCommand, "winrm-command", "", "run a PowerShell command through the selected destination's WinRM service")
	flag.StringVar(&winRMCommandFile, "winrm-command-file", "", "read a WinRM PowerShell command from a file, or - for standard input")
	flag.DurationVar(&winRMTimeout, "winrm-timeout", 2*time.Minute, "timeout for CLI WinRM command execution")
	flag.BoolVar(&syncSMBProfile, "sync-smb-profile", false, "apply the selected destination to the elevated SMB network service")
	flag.StringVar(&screenshot, "screenshot", "", "capture one Work screen PNG to this file, or - for standard output")
	flag.StringVar(&screenshotStream, "screenshot-stream", "", "stream complete Work screen PNGs into this directory")
	flag.DurationVar(&screenInterval, "screen-interval", time.Second, "screenshot stream interval")
	flag.IntVar(&screenCount, "screen-count", 0, "number of streamed screenshots to save; 0 runs until interrupted")
	flag.StringVar(&setRDPDecodingModeFlag, "set-rdp-decoding-mode", "", "set the machine RDP decoding policy (automatic, hardware, or software)")
	flag.Var(&tcpForwards, "tcp-forward", "loopback TCP forward localPort=forwardPort (or forwardPort) for this run; repeat or separate with semicolons")
	flag.BoolVar(&agentMCP, "agent-mcp", false, "serve DeskFerry (destinations, relay status, RDP, WinRM, files, TCP forwards, Work services and live screens) to an AI agent as an MCP server on standard input and output")
	flag.BoolVar(&agentJSON, "agent-json", false, "serve the same agent tools as JSON-lines actions on standard input and output")
	flag.BoolVar(&agentLocal, "local", false, "with -agent-mcp or -agent-json: screen tools default to this PC's own screen through its Work service, without a relay")
	flag.IntVar(&agentMaxWidth, "agent-max-width", 1920, "largest agent screenshot width; larger screens are scaled down")
	flag.IntVar(&agentMaxHeight, "agent-max-height", 1080, "largest agent screenshot height; larger screens are scaled down")
	flag.BoolVar(&agentYield, "agent-yield", true, "pause agent input while a person uses the Work PC's mouse or keyboard")
	flag.BoolVar(&agentScreenshotAfter, "agent-screenshot-after", false, "attach a screenshot to every agent action result")
	flag.IntVar(&agentMinFPS, "agent-min-fps", screenview.DefaultMinFPS, "frame rate below which the Work PC compresses changing areas; 0 sends everything losslessly")
	flag.Parse()
	agentMode := agentMCP || agentJSON
	if agentLocal && !agentMode {
		attachParentConsole()
		log.Fatal("-local works only with -agent-mcp or -agent-json")
	}
	winRMCommandMode := winRMCommand != "" || winRMCommandFile != ""
	screenOptions := screenview.CLIOptions{Screenshot: screenshot, StreamDirectory: screenshotStream, Interval: screenInterval, Count: screenCount}
	screenCommandMode := screenOptions.Active()
	flag.Visit(func(option *flag.Flag) {
		if strings.HasPrefix(option.Name, "screen-") {
			screenCommandMode = true
		}
	})
	commandMode := winRMCommandMode || syncSMBProfile || screenCommandMode || setRDPDecodingModeFlag != "" || agentMode
	if commandMode {
		attachParentConsole()
	}
	if path, err := diaglog.Enable("home-agent", false, logRetentionDays, relayLogs); err != nil {
		log.Printf("persistent diagnostic logging unavailable: %v", err)
	} else {
		log.Printf("diagnostic log file: %s retention_days=%d", path, logRetentionDays)
	}
	log.Printf("DeskFerry Windows version=%s platform=windows", buildinfo.Version)
	if setRDPDecodingModeFlag != "" {
		mode, err := parseRDPDecodingMode(setRDPDecodingModeFlag)
		if err != nil {
			log.Fatal(err)
		}
		if err := setRDPDecodingMode(mode); err != nil {
			log.Fatal(err)
		}
		log.Printf("RDP decoding policy updated mode=%s", mode)
		return
	}

	if !smokeTest && !commandMode {
		instance, alreadyRunning, err := acquireNamedInstanceMutex(singleInstanceName)
		if err != nil {
			windowsMessageBox(appTitle(), "Check for an existing DeskFerry instance: "+err.Error(), windows.MB_OK|windows.MB_ICONERROR)
			os.Exit(1)
		}
		if alreadyRunning {
			activateExistingHomeWindow()
			log.Print("DeskFerry is already running")
			return
		}
		defer windows.CloseHandle(instance)
	}

	cfg, err := loadConfig(relayURLs.String(), listenAddr, proxyFlag)
	if err != nil {
		windowsMessageBox(appTitle(), err.Error(), windows.MB_OK|windows.MB_ICONERROR)
		os.Exit(1)
	}
	if imported, importErr := importInstalledWorkProfile(&cfg); importErr != nil {
		log.Printf("import installed Work profile: %v", importErr)
	} else if imported {
		if saveErr := saveSettingsConfig(cfg); saveErr != nil {
			log.Printf("save imported Work profile: %v", saveErr)
		}
	}
	if err := loadProxyCapabilities(); err != nil {
		log.Printf("load saved proxy capabilities: %v", err)
	}
	if err := selectDestinationConfig(&cfg, destinationFlag); err != nil {
		log.Fatal(err)
	}
	cfg.TCPForwards = tcpForwards.String()
	relayLogs.SetInstance(homeLogInstance())
	setHomeLogTargets(cfg)
	if agentMode {
		if agentMCP && agentJSON {
			log.Fatal("use either -agent-mcp or -agent-json, not both")
		}
		if winRMCommandMode || syncSMBProfile || screenCommandMode {
			log.Fatal("use agent options separately from screenshot, WinRM and SMB command options")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err := runScreenAgent(ctx, agentModeOptions{MCP: agentMCP, MinFPS: agentMinFPS, Local: agentLocal, Destination: destinationFlag, Screen: screenagent.Options{MaxWidth: agentMaxWidth, MaxHeight: agentMaxHeight, YieldToHuman: agentYield, ScreenshotAfter: agentScreenshotAfter}})
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Fatal(err)
		}
		return
	}
	if screenCommandMode {
		if winRMCommandMode || syncSMBProfile {
			log.Fatal("use screenshot options separately from WinRM and SMB command options")
		}
		if err := screenOptions.Validate(); err != nil {
			log.Fatal(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		conn, route, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
		if err != nil {
			log.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(os.Stderr, "Connected to the Work screen service through %s proxy=%s protocol=%s relay_protocol=%s.\n", route.RelayAddr, route.Proxy, route.Protocol, route.RelayProtocol)
		if err := screenview.RunCLI(ctx, conn, screenOptions); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatal(err)
		}
		return
	}
	if syncSMBProfile {
		if winRMCommandMode {
			log.Fatal("use -sync-smb-profile separately from WinRM command options")
		}
		requested, err := requestSelectedSMBProfileSync(cfg, true)
		if err != nil {
			log.Fatal(err)
		}
		if !requested {
			log.Fatal("the optional DeskFerry network component is not installed")
		}
		fmt.Printf("Requested SMB network profile synchronization for %q.\n", cfg.SelectedDestination)
		return
	}
	if winRMCommandMode {
		command, err := readCLIWinRMCommand(winRMCommand, winRMCommandFile, os.Stdin)
		if err != nil {
			log.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), winRMTimeout)
		defer cancel()
		if err := executeCLIWinRM(ctx, cfg, command, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := activateWindowsProfileCredential(cfg); err != nil {
		log.Printf("activate saved Windows login for RDP and SMB at startup: %v", err)
	}
	if consoleMode {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := run(ctx, cfg, false); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}

	app := &clientApp{cfg: cfg, relayDragIndex: -1, winRMSession: newWinRMSessionManager(defaultWinRMSessionIdleTimeout)}
	if err := app.run(smokeTest); err != nil {
		windowsMessageBox(appTitle(), err.Error(), windows.MB_OK|windows.MB_ICONERROR)
		os.Exit(1)
	}
}

func attachParentConsole() {
	const attachParentProcess = ^uintptr(0)
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole")
	attached, _, _ := proc.Call(attachParentProcess)
	if attached == 0 {
		return
	}
	if _, err := os.Stdin.Stat(); err != nil {
		if stdin, openErr := os.OpenFile("CONIN$", os.O_RDONLY, 0); openErr == nil {
			os.Stdin = stdin
		}
	}
	if _, err := os.Stdout.Stat(); err != nil {
		if stdout, openErr := os.OpenFile("CONOUT$", os.O_WRONLY, 0); openErr == nil {
			os.Stdout = stdout
		}
	}
	if _, err := os.Stderr.Stat(); err != nil {
		if stderr, openErr := os.OpenFile("CONOUT$", os.O_WRONLY, 0); openErr == nil {
			os.Stderr = stderr
		}
	}
	log.SetOutput(os.Stderr)
}

func selectDestinationConfig(cfg *config, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	for _, profile := range cfg.Destinations {
		if !strings.EqualFold(profile.Name, name) {
			continue
		}
		cfg.SelectedDestination = profile.Name
		cfg.RDPUser = profile.WindowsUser
		cfg.RoomProof = profile.RoomProof
		cfg.Proxy = firstNonEmpty(profile.Proxy, cfg.Proxy, "env")
		cfg.setRelayAddresses(profile.RelayAddrs)
		return cfg.validate()
	}
	return fmt.Errorf("destination profile %q was not found", name)
}

func readCLIWinRMCommand(command, commandFile string, stdin io.Reader) (string, error) {
	if command != "" && commandFile != "" {
		return "", errors.New("use either -winrm-command or -winrm-command-file, not both")
	}
	if commandFile != "" {
		var data []byte
		var err error
		if commandFile == "-" {
			data, err = io.ReadAll(stdin)
		} else {
			data, err = os.ReadFile(commandFile)
		}
		if err != nil {
			return "", fmt.Errorf("read WinRM command: %w", err)
		}
		command = string(data)
	}
	if strings.TrimSpace(command) == "" {
		return "", errors.New("WinRM command is empty")
	}
	return command, nil
}

func executeCLIWinRM(ctx context.Context, cfg config, command string, output io.Writer) error {
	user, password, err := readWindowsCredential(cfg)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("open temporary local WinRM listener: %w", err)
	}
	listenerCtx, cancelListener := context.WithCancel(ctx)
	defer cancelListener()
	defer listener.Close()
	go func() {
		if err := serveWinRMListener(listenerCtx, cfg, listener, func(format string, args ...any) {
			log.Printf(format, args...)
		}); err != nil && listenerCtx.Err() == nil {
			log.Printf("temporary WinRM listener stopped: %v", err)
		}
	}()

	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return fmt.Errorf("parse temporary local WinRM listener: %w", err)
	}
	manager := newWinRMSessionManager(defaultWinRMSessionIdleTimeout)
	defer manager.Close()
	started := time.Now()
	response, err := manager.Execute(ctx, cfg.SelectedDestination, user, password, command, port)
	log.Printf("CLI WinRM command completed destination=%q success=%t elapsed=%s", cfg.SelectedDestination, err == nil, time.Since(started).Round(time.Millisecond))
	if response.Output != "" {
		if _, writeErr := fmt.Fprint(output, response.Output); writeErr != nil && err == nil {
			return writeErr
		}
	}
	if err != nil {
		return fmt.Errorf("execute WinRM command for destination %q: %w", cfg.SelectedDestination, err)
	}
	return nil
}

func homeLogInstance() string {
	name, _ := os.Hostname()
	if strings.TrimSpace(name) == "" {
		return "windows-home"
	}
	return name
}

func setHomeLogTargets(cfg config) {
	relayLogsTargetMu.Lock()
	defer relayLogsTargetMu.Unlock()
	if relayLogsTargetCancel != nil {
		relayLogsTargetCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	relayLogsTargetCancel = cancel
	for _, relayAddr := range cfg.relayAddresses() {
		relayLogs.StartTarget(ctx, remotelog.Target{RelayAddr: relayAddr, Proxy: cfg.Proxy, RoomProof: cfg.roomProof()})
	}
}

func appTitle() string {
	return "DeskFerry " + buildinfo.Version
}

func acquireNamedInstanceMutex(name string) (windows.Handle, bool, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, false, err
	}
	handle, err := windows.CreateMutex(nil, false, namePtr)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
		return 0, true, nil
	}
	// A mutex created by another Windows account can exist without granting this
	// account MUTEX_ALL_ACCESS. Treat access denied as an existing instance.
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return 0, true, nil
	}
	if err != nil {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
		return 0, false, err
	}
	return handle, false, nil
}

// isHomeWindowTitle reports whether title belongs to the Home control
// panel. The title carries the running version ("DeskFerry 0.24.1"), so a
// newer copy launched after an upgrade must not look for its own version:
// the instance already running is the older one it needs to wake. Other
// DeskFerry windows, such as "DeskFerry Screen Viewer - Work", are not the
// panel and must not match.
func isHomeWindowTitle(title string) bool {
	if title == "DeskFerry" {
		return true
	}
	version, ok := strings.CutPrefix(title, "DeskFerry ")
	if !ok || version == "" {
		return false
	}
	dots := 0
	for i := 0; i < len(version); i++ {
		switch {
		case version[i] >= '0' && version[i] <= '9':
		case version[i] == '.' && i > 0 && i < len(version)-1 && version[i-1] != '.':
			dots++
		default:
			return false
		}
	}
	return dots > 0
}

var (
	procHomeEnumWindows    = windows.NewLazySystemDLL("user32.dll").NewProc("EnumWindows")
	procHomeGetWindowTextW = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowTextW")
)

func homeWindowTitle(window win.HWND) string {
	buf := make([]uint16, 256)
	length, _, _ := procHomeGetWindowTextW.Call(uintptr(window), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if length == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:length])
}

func activateExistingHomeWindow() {
	var found win.HWND
	// This runs only in the second instance, which exits right after, so a
	// fresh callback here cannot accumulate against the per-process limit.
	callback := syscall.NewCallback(func(window, _ uintptr) uintptr {
		if isHomeWindowTitle(homeWindowTitle(win.HWND(window))) {
			found = win.HWND(window)
			return 0
		}
		return 1
	})
	procHomeEnumWindows.Call(callback, 0)
	if found == 0 {
		return
	}
	win.ShowWindow(found, win.SW_RESTORE)
	win.SetForegroundWindow(found)
}

// createMainWindow builds the control panel window without starting any
// network activity.
func (a *clientApp) createMainWindow(smokeTest bool) error {
	decodingMode, decodingErr := readRDPDecodingMode()
	decodingApplied := rdpDecodingAppliedText(decodingMode, decodingErr)
	if decodingErr != nil {
		decodingMode = rdpDecodingAutomatic
	}
	window := MainWindow{
		AssignTo:   &a.mw,
		Title:      appTitle(),
		MinSize:    Size{Width: homeWindowMinWidth, Height: homeWindowMinHeight},
		Size:       Size{Width: homeWindowWidth, Height: homeWindowHeight},
		Icon:       appIcon(),
		Font:       uikit.BodyFont(),
		Background: uikit.WindowBackground(),
		Layout:     VBox{Margins: Margins{Left: uikit.Space20, Top: uikit.Space12, Right: uikit.Space20, Bottom: uikit.Space16}, Spacing: uikit.Space12},
		Visible:    false,
		Children: []Widget{
			uikit.Header("DeskFerry", "Home control panel · version "+buildinfo.Version,
				uikit.Chip{AssignTo: &a.overallStatus, Text: "Stopped", Alignment: AlignHFarVCenter},
			),
			Composite{
				Layout: HBox{MarginsZero: true, Spacing: uikit.Space12},
				Children: []Widget{
					uikit.StatusTile{Caption: "Tunnel", Chip: &a.tunnelStatus, ChipText: "Stopped", Value: &a.rdpStatus, ValueText: a.cfg.ListenAddr},
					uikit.StatusTile{Caption: "Work agent", Chip: &a.workStatus, ChipText: "Checking", Value: &a.workTarget, ValueText: a.cfg.SelectedDestination},
					uikit.StatusTile{Caption: "Home app", Chip: &a.homeStatus, ChipText: "Connecting", ValueText: homeLogInstance()},
					uikit.StatusTile{Caption: "RDP", Chip: &a.sessionStatus, ChipText: "No active sessions", Value: &a.relayStatus, ValueText: "RDP relay: no connected session"},
				},
			},
			Composite{
				StretchFactor: 1,
				Layout:        HBox{MarginsZero: true, Spacing: uikit.Space12},
				Children: []Widget{
					// Left: where to connect and with which Windows login.
					Composite{
						StretchFactor: 4,
						MinSize:       Size{Width: 340},
						Layout:        VBox{MarginsZero: true, Spacing: uikit.Space12},
						Children: []Widget{
							uikit.Card{
								Title:         "Destination",
								StretchFactor: 1,
								Layout:        Grid{Columns: 2, MarginsZero: true, Spacing: uikit.Space8},
								Children: []Widget{
									uikit.FieldLabel("Destination"),
									ComboBox{
										AssignTo:              &a.destinationList,
										Model:                 destinationNames(a.cfg.Destinations),
										OnCurrentIndexChanged: a.destinationSelectionChanged,
									},
									uikit.FieldLabel("Profile name"),
									LineEdit{AssignTo: &a.destinationEdit, CueBanner: "Work destination name"},
									Label{},
									Composite{
										Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
										Children: []Widget{
											compactButton(&a.destinationAdd, "Add", a.addDestination),
											compactButton(&a.destinationRename, "Rename", a.renameDestination),
											compactButton(&a.destinationDelete, "Delete", a.deleteDestination),
											HSpacer{},
										},
									},
									uikit.FieldLabel("Room name"),
									LineEdit{AssignTo: &a.roomName, Text: defaultRoomName, CueBanner: defaultRoomName},
									Label{Text: "Relay services", Font: uikit.LabelFont(), TextColor: uikit.ColorTextSecondary, Alignment: AlignHNearVNear, MinSize: Size{Width: uikit.LabelColumnWidth}, MaxSize: Size{Width: uikit.LabelColumnWidth}},
									Composite{
										Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
										Children: []Widget{
											ListBox{
												AssignTo:              &a.relayList,
												Model:                 a.cfg.relayAddresses(),
												MinSize:               Size{Height: 60},
												StretchFactor:         1,
												OnCurrentIndexChanged: a.relaySelectionChanged,
												OnMouseDown:           a.relayListMouseDown,
												OnMouseMove:           a.relayListMouseMove,
												OnMouseUp:             a.relayListMouseUp,
												ToolTipText:           "Drag rows to reorder. Relays are tried from the top.",
											},
											Composite{
												Layout: VBox{MarginsZero: true, Spacing: uikit.Space4},
												Children: []Widget{
													compactButton(&a.relayUp, "Up", func() { a.moveRelayURL(-1) }),
													compactButton(&a.relayDown, "Down", func() { a.moveRelayURL(1) }),
													VSpacer{},
												},
											},
										},
									},
									uikit.FieldLabel("Selected URL"),
									LineEdit{AssignTo: &a.relayEdit, CueBanner: defaultAzureRelayBase},
									Label{},
									Composite{
										Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
										Children: []Widget{
											compactButton(&a.relayAdd, "Add", a.addRelayURL),
											compactButton(&a.relayUpdate, "Update", a.updateRelayURL),
											compactButton(&a.relayDelete, "Delete", a.deleteRelayURL),
											HSpacer{},
										},
									},
								},
							},
							uikit.Card{
								Title:       "TCP forwards",
								Description: "Loopback ports on this PC that reach a forward the Work PC allows. They start with Connect and need a room password.",
								Layout:      Grid{Columns: 2, MarginsZero: true, Spacing: uikit.Space8},
								Children: []Widget{
									Label{Text: "Listeners", Font: uikit.LabelFont(), TextColor: uikit.ColorTextSecondary, Alignment: AlignHNearVNear, MinSize: Size{Width: uikit.LabelColumnWidth}, MaxSize: Size{Width: uikit.LabelColumnWidth}},
									ListBox{AssignTo: &a.forwardList, MinSize: Size{Height: 48}, OnCurrentIndexChanged: a.forwardSelectionChanged},
									uikit.FieldLabel("Local port"),
									LineEdit{AssignTo: &a.forwardLocal, CueBanner: "port on 127.0.0.1, such as 15432", OnTextChanged: a.updateForwardButtons},
									uikit.FieldLabel("Work forward"),
									LineEdit{AssignTo: &a.forwardRemote, CueBanner: "forward port set on the Work PC, such as 5432", OnTextChanged: a.updateForwardButtons},
									Label{},
									Composite{
										Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
										Children: []Widget{
											compactButton(&a.forwardAdd, "Add", a.addForward),
											compactButton(&a.forwardUpdate, "Update", a.updateForward),
											compactButton(&a.forwardDelete, "Delete", a.deleteForward),
											HSpacer{},
										},
									},
								},
							},
						},
					},
					// Middle: the everyday actions and the connection settings.
					Composite{
						StretchFactor: 4,
						MinSize:       Size{Width: 350},
						Alignment:     AlignHNearVNear,
						Layout:        VBox{MarginsZero: true, Spacing: uikit.Space12},
						Children: []Widget{
							uikit.Card{
								Title: "Remote Desktop",
								Children: []Widget{
									uikit.PrimaryButton{AssignTo: &a.connectButton, Text: "Connect", Stretch: true, OnClicked: func() { a.connectFromUI() }},
									Composite{
										Layout: Grid{Columns: 2, MarginsZero: true, Spacing: uikit.Space8},
										Children: []Widget{
											uikit.Button(&a.openRDPButton, "Open Remote Desktop", a.openRemoteDesktop),
											uikit.Button(nil, "Copy RDP address", a.copyRDPAddress),
											uikit.Button(nil, "Screen viewer", a.openScreenViewer),
											uikit.Button(nil, "Relay dashboard", a.openDashboard),
											uikit.Button(nil, "Work services", a.openWorkServices),
											uikit.Button(nil, "Save settings", func() { a.saveFromUI(true) }),
										},
									},
								},
							},
							uikit.Card{
								Title:         "Connection",
								StretchFactor: 1,
								Layout:        Grid{Columns: 2, MarginsZero: true, Spacing: uikit.Space8},
								Children: []Widget{
									uikit.FieldLabel("Local RDP address"),
									LineEdit{AssignTo: &a.listenAddr, Text: a.cfg.ListenAddr, CueBanner: defaultListenAddr},
									uikit.FieldLabel("Proxy"),
									LineEdit{AssignTo: &a.proxy, Text: a.cfg.Proxy, CueBanner: "env, direct, or http(s)://host:port"},
									uikit.FieldLabel("Room password"),
									Composite{
										Layout: HBox{MarginsZero: true, Spacing: uikit.Space12},
										Children: []Widget{
											LineEdit{AssignTo: &a.roomPass, PasswordMode: true, CueBanner: "optional room password", StretchFactor: 1},
											CheckBox{AssignTo: &a.clearRoomPassword, Text: "Clear saved"},
										},
									},
									uikit.FieldLabel("SMB alias"),
									LineEdit{AssignTo: &a.smbAlias, Text: homenetwork.DefaultAlias, CueBanner: homenetwork.DefaultAlias, OnTextChanged: a.updateSMBUNCPreview},
									uikit.FieldLabel("UNC example"),
									LineEdit{AssignTo: &a.smbUNCPreview, Text: `\\deskferry-work\sharename`, ReadOnly: true},
								},
							},
							VSpacer{},
						},
					},
					// Right: console and diagnostics share one tabbed card.
					Composite{
						StretchFactor: 4,
						MinSize:       Size{Width: 300},
						Layout:        VBox{MarginsZero: true, Spacing: uikit.Space12},
						Children: []Widget{
							uikit.Card{
								Title:  "Windows login",
								Layout: Grid{Columns: 2, MarginsZero: true, Spacing: uikit.Space8},
								Children: []Widget{
									uikit.FieldLabel("Username"),
									LineEdit{AssignTo: &a.rdpUser, Text: a.cfg.RDPUser, CueBanner: `DOMAIN\user or user@example.com`},
									uikit.FieldLabel("Password"),
									LineEdit{AssignTo: &a.rdpPass, PasswordMode: true, CueBanner: "blank uses the saved profile login"},
									Label{},
									Composite{
										Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
										Children: []Widget{
											uikit.Button(&a.saveWindowsButton, "Save login", a.saveWindowsCredentials),
											uikit.Button(nil, "Forget login", a.forgetWindowsCredentials),
											HSpacer{},
										},
									},
								},
							},
							uikit.Card{
								Title:         "Console and diagnostics",
								StretchFactor: 1,
								Children: []Widget{
									TabWidget{
										StretchFactor: 1,
										Pages: []TabPage{
											{
												Title:  "WinRM",
												Layout: VBox{Margins: Margins{Left: uikit.Space8, Top: uikit.Space8, Right: uikit.Space8, Bottom: uikit.Space8}, Spacing: uikit.Space8},
												Children: []Widget{
													Composite{
														Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
														Children: []Widget{
															Label{Text: "Local address", Font: uikit.LabelFont(), TextColor: uikit.ColorTextSecondary},
															LineEdit{AssignTo: &a.winrmListen, Text: a.cfg.WinRMListenAddr, CueBanner: defaultWinRMListenAddr, StretchFactor: 1},
															uikit.Button(&a.executeWinRMButton, "Execute", a.executeWinRM),
														},
													},
													withMinHeight(uikit.LogEdit(&a.winrmCommand, false, "Get-ComputerInfo | Select-Object CsName, WindowsProductName, WindowsVersion"), 36, 1),
													withMinHeight(uikit.LogEdit(&a.winrmOutput, true, ""), 40, 2),
												},
											},
											{
												Title:  "Room details",
												Layout: VBox{Margins: Margins{Left: uikit.Space8, Top: uikit.Space8, Right: uikit.Space8, Bottom: uikit.Space8}},
												Children: []Widget{
													withMinHeight(uikit.LogEdit(&a.details, true, "Checking relay room..."), 40, 1),
												},
											},
											{
												Title:  "Activity",
												Layout: VBox{Margins: Margins{Left: uikit.Space8, Top: uikit.Space8, Right: uikit.Space8, Bottom: uikit.Space8}},
												Children: []Widget{
													withMinHeight(uikit.LogEdit(&a.logView, true, ""), 40, 1),
												},
											},
											{
												Title:  "RDP graphics",
												Layout: VBox{Margins: Margins{Left: uikit.Space8, Top: uikit.Space8, Right: uikit.Space8, Bottom: uikit.Space8}, Spacing: uikit.Space8},
												Children: []Widget{
													uikit.SectionLabel("Graphics decoding used by Remote Desktop on this PC"),
													Composite{
														Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
														Children: []Widget{
															ComboBox{AssignTo: &a.rdpDecodingMode, Model: rdpDecodingModeLabels, CurrentIndex: rdpDecodingModeIndex(decodingMode), StretchFactor: 1},
															uikit.Button(&a.applyRDPDecoding, "Apply (admin)", a.applyRDPDecodingSelection),
														},
													},
													TextEdit{AssignTo: &a.rdpDecodingAdvice, Text: decodingApplied + ". Recommendation: Checking recent RDP stability...", ReadOnly: true, VScroll: true, Font: uikit.CaptionFont(), TextColor: uikit.ColorTextSecondary, Background: SolidColorBrush{Color: uikit.ColorSurfaceSubtle}, MinSize: Size{Height: 40}, StretchFactor: 1},
												},
											},
										},
									},
								},
							},
							VSpacer{},
						},
					},
				},
			},
		},
	}
	if err := window.Create(); err != nil {
		return err
	}
	// walk applies the declarative Size before the first layout pass, which then
	// shrinks the window to its minimum. The window is created hidden, sized
	// to the preferred size clamped to the monitor work area, then shown, so
	// it neither jumps on startup nor opens larger than the screen.
	uikit.ResizeWindow(a.mw, homeWindowWidth, homeWindowHeight)
	if !smokeTest {
		a.mw.Show()
	}
	a.tunnelStatus.OnChange(func(string, uikit.Tone) { a.updateOverallStatus() })
	a.workStatus.OnChange(func(string, uikit.Tone) { a.updateOverallStatus() })
	a.updateOverallStatus()
	return nil
}

func (a *clientApp) run(smokeTest bool) error {
	if err := a.createMainWindow(smokeTest); err != nil {
		return err
	}
	a.setDestinations(a.cfg.Destinations, a.cfg.SelectedDestination)
	a.setRelayURLList(a.destinations[a.selectedDestination].RelayBases, 0)
	if err := a.setupNotifyIcon(); err != nil {
		return err
	}
	if !smokeTest {
		// Also covers Remote Desktop sessions started outside DeskFerry, so the
		// screen viewer keeps working while one of them is minimized.
		if changed, err := ensureRDPDrawsWhenMinimized(); err != nil {
			a.appendLog("Could not keep Remote Desktop drawing while minimized: %v", err)
		} else if changed {
			a.appendLog("Remote Desktop now keeps drawing the Work PC while its window is minimized, so the screen viewer can capture it. Reconnect open Remote Desktop windows to apply this.")
		}
	}
	a.mw.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if a.exiting || smokeTest {
			// Viewers are independent windows: close them while the message
			// loop still runs, so their sessions end cleanly.
			for _, viewer := range a.viewers {
				if viewer.mw != nil {
					_ = viewer.mw.Close()
				}
			}
			return
		}
		*canceled = true
		a.mw.Hide()
		_ = a.ni.ShowInfo(appTitle(), "Still running in the notification area.")
	})

	a.appendLog("Ready.")
	if !smokeTest {
		a.refreshRDPDecodingRecommendation()
	}
	a.refreshLocalState()
	a.restartHomePresence()
	a.refreshRelayStatusAsync()
	if !smokeTest {
		if err := a.startTunnel(false); err != nil {
			a.appendLog("Could not restore local RDP listener: %v", err)
		}
	}

	if smokeTest {
		time.AfterFunc(350*time.Millisecond, func() {
			a.onUI(func() {
				a.exiting = true
				_ = a.mw.Close()
			})
		})
	}
	a.mw.Run()
	a.shutdown()
	return nil
}

func compactButton(assignTo **walk.PushButton, text string, onClicked walk.EventHandler) Widget {
	return PushButton{AssignTo: assignTo, Text: text, OnClicked: onClicked, MinSize: Size{Width: 64, Height: uikit.ButtonHeight}, MaxSize: Size{Width: 64, Height: uikit.ButtonHeight}}
}

func withMinHeight(edit TextEdit, height, stretch int) TextEdit {
	edit.MinSize = Size{Height: height}
	edit.StretchFactor = stretch
	return edit
}

func (a *clientApp) relayURLListValues() []string {
	return append([]string(nil), a.relayURLs...)
}

func destinationNames(values []destinationProfile) []string {
	names := make([]string, 0, len(values))
	for _, value := range values {
		names = append(names, value.Name)
	}
	return names
}

func cloneDestinations(values []destinationProfile) []destinationProfile {
	out := make([]destinationProfile, len(values))
	for i, value := range values {
		out[i] = destinationProfile{Name: value.Name, RelayAddrs: append([]string(nil), value.RelayAddrs...), RelayBases: append([]string(nil), value.RelayBases...), Room: value.Room, Proxy: value.Proxy, RoomProof: value.RoomProof, WindowsUser: value.WindowsUser, PasswordlessRDP: value.PasswordlessRDP, SMBAlias: value.SMBAlias, TCPForwards: value.TCPForwards}
	}
	return out
}

func defaultRelayBases() []string {
	return []string{defaultAzureRelayBase, defaultOCIRelayBase}
}

func defaultRelayRoomURLs() []string {
	return relayRoomURLs(defaultRelayBases(), defaultRoomName)
}

func relayRoomURLs(bases []string, room string) []string {
	out := make([]string, 0, len(bases))
	for _, base := range bases {
		if value, err := tunnel.RelayRoomURL(base, room); err == nil {
			out = append(out, value)
		}
	}
	return out
}

func (d *destinationProfile) rebuildRelayAddrs() error {
	if strings.TrimSpace(d.Room) == "" {
		return errors.New("room name is required")
	}
	d.RelayAddrs = nil
	for _, base := range d.RelayBases {
		value, err := tunnel.RelayRoomURL(base, d.Room)
		if err != nil {
			return err
		}
		d.RelayAddrs = append(d.RelayAddrs, value)
	}
	if len(d.RelayAddrs) == 0 {
		return errors.New("at least one relay service base URL is required")
	}
	return nil
}

func (a *clientApp) setDestinations(values []destinationProfile, selectedName string) {
	a.destinations = cloneDestinations(values)
	a.selectedDestination = 0
	for i, value := range a.destinations {
		if strings.EqualFold(value.Name, selectedName) {
			a.selectedDestination = i
			break
		}
	}
	a.changingDestination = true
	if a.destinationList != nil {
		_ = a.destinationList.SetModel(destinationNames(a.destinations))
		_ = a.destinationList.SetCurrentIndex(a.selectedDestination)
	}
	a.changingDestination = false
	a.updateDestinationEditor()
	a.updateDestinationButtons()
}

func (a *clientApp) updateDestinationEditor() {
	if a.destinationEdit == nil {
		return
	}
	if a.selectedDestination >= 0 && a.selectedDestination < len(a.destinations) {
		_ = a.destinationEdit.SetText(a.destinations[a.selectedDestination].Name)
		if a.roomName != nil {
			_ = a.roomName.SetText(a.destinations[a.selectedDestination].Room)
		}
		if a.roomPass != nil {
			_ = a.roomPass.SetText("")
			if a.destinations[a.selectedDestination].RoomProof != "" {
				a.roomPass.SetCueBanner("saved room credential configured")
			} else {
				a.roomPass.SetCueBanner("optional room password")
			}
		}
		if a.clearRoomPassword != nil {
			a.clearRoomPassword.SetChecked(false)
		}
		if a.proxy != nil {
			_ = a.proxy.SetText(firstNonEmpty(a.destinations[a.selectedDestination].Proxy, "env"))
		}
		if a.rdpUser != nil {
			_ = a.rdpUser.SetText(a.destinations[a.selectedDestination].WindowsUser)
		}
		if a.rdpPass != nil {
			_ = a.rdpPass.SetText("")
			a.rdpPass.SetCueBanner("blank uses the saved profile login")
		}
		if a.smbAlias != nil {
			_ = a.smbAlias.SetText(a.destinations[a.selectedDestination].SMBAlias)
		}
		a.refreshForwardList(-1)
	}
}

func (a *clientApp) updateSMBUNCPreview() {
	if a.smbUNCPreview == nil || a.smbAlias == nil {
		return
	}
	alias := strings.TrimSpace(a.smbAlias.Text())
	if alias == "" {
		alias = homenetwork.DefaultAlias
	}
	_ = a.smbUNCPreview.SetText(`\\` + alias + `\sharename`)
}

func (a *clientApp) updateDestinationButtons() {
	valid := a.selectedDestination >= 0 && a.selectedDestination < len(a.destinations)
	if a.destinationRename != nil {
		a.destinationRename.SetEnabled(valid)
	}
	if a.destinationDelete != nil {
		a.destinationDelete.SetEnabled(valid && len(a.destinations) > 1)
	}
}

func (a *clientApp) commitDestinationProfile() error {
	if a.selectedDestination >= 0 && a.selectedDestination < len(a.destinations) {
		destination := &a.destinations[a.selectedDestination]
		oldRoom := destination.Room
		destination.RelayBases = a.relayURLListValues()
		destination.Room = strings.TrimSpace(a.roomName.Text())
		if a.proxy != nil {
			destination.Proxy = strings.TrimSpace(a.proxy.Text())
			if destination.Proxy == "" {
				destination.Proxy = "env"
			}
		}
		if !strings.EqualFold(oldRoom, destination.Room) {
			destination.RoomProof = ""
		}
		if err := destination.rebuildRelayAddrs(); err != nil {
			return err
		}
		if a.rdpUser != nil {
			a.destinations[a.selectedDestination].WindowsUser = strings.TrimSpace(a.rdpUser.Text())
		}
		if a.smbAlias != nil {
			alias := strings.TrimSpace(a.smbAlias.Text())
			if err := homenetwork.ValidateAlias(alias); err != nil {
				return err
			}
			a.destinations[a.selectedDestination].SMBAlias = alias
		}
	}
	return nil
}

func (a *clientApp) destinationSelectionChanged() {
	if a.changingDestination || a.destinationList == nil {
		return
	}
	index := a.destinationList.CurrentIndex()
	if index < 0 || index >= len(a.destinations) || index == a.selectedDestination {
		return
	}
	if a.isTunnelRunning() {
		a.changingDestination = true
		_ = a.destinationList.SetCurrentIndex(a.selectedDestination)
		a.changingDestination = false
		return
	}
	if err := a.commitDestinationProfile(); err != nil {
		a.changingDestination = true
		_ = a.destinationList.SetCurrentIndex(a.selectedDestination)
		a.changingDestination = false
		a.showError(err)
		return
	}
	a.closeWinRMSession()
	a.selectedDestination = index
	a.setRelayURLList(a.destinations[index].RelayBases, 0)
	a.updateDestinationEditor()
	a.persistDestinationSelection()
}

func (a *clientApp) destinationNameFromEditor() (string, error) {
	name := strings.TrimSpace(a.destinationEdit.Text())
	if name == "" {
		return "", errors.New("destination name is required")
	}
	return name, nil
}

func (a *clientApp) uniqueDestinationName(requested string, ignored int) string {
	base := strings.TrimSpace(requested)
	candidate := base
	for suffix := 2; ; suffix++ {
		found := false
		for i, value := range a.destinations {
			if i != ignored && strings.EqualFold(value.Name, candidate) {
				found = true
				break
			}
		}
		if !found {
			return candidate
		}
		candidate = fmt.Sprintf("%s %d", base, suffix)
	}
}

func (a *clientApp) addDestination() {
	name, err := a.destinationNameFromEditor()
	if err != nil {
		a.showError(err)
		return
	}
	if err := a.commitDestinationProfile(); err != nil {
		a.showError(err)
		return
	}
	a.destinations = append(a.destinations, destinationProfile{
		Name: a.uniqueDestinationName(name, -1), RelayBases: defaultRelayBases(), Room: defaultRoomName, Proxy: "env", RelayAddrs: defaultRelayRoomURLs(), SMBAlias: homenetwork.DefaultAlias,
	})
	a.selectedDestination = len(a.destinations) - 1
	a.setDestinations(a.destinations, a.destinations[a.selectedDestination].Name)
	a.setRelayURLList(a.destinations[a.selectedDestination].RelayBases, 0)
	a.persistDestinationSelection()
}

func (a *clientApp) renameDestination() {
	if a.selectedDestination < 0 || a.selectedDestination >= len(a.destinations) {
		return
	}
	name, err := a.destinationNameFromEditor()
	if err != nil {
		a.showError(err)
		return
	}
	a.destinations[a.selectedDestination].Name = a.uniqueDestinationName(name, a.selectedDestination)
	selected := a.destinations[a.selectedDestination].Name
	a.setDestinations(a.destinations, selected)
	a.persistDestinationSelection()
}

func (a *clientApp) deleteDestination() {
	if len(a.destinations) <= 1 || a.selectedDestination < 0 || a.selectedDestination >= len(a.destinations) {
		return
	}
	index := a.selectedDestination
	a.destinations = append(a.destinations[:index], a.destinations[index+1:]...)
	if index >= len(a.destinations) {
		index = len(a.destinations) - 1
	}
	selected := a.destinations[index].Name
	a.setDestinations(a.destinations, selected)
	a.setRelayURLList(a.destinations[a.selectedDestination].RelayBases, 0)
	a.persistDestinationSelection()
}

func (a *clientApp) persistDestinationSelection() {
	if len(a.destinations) == 0 || a.selectedDestination < 0 || a.selectedDestination >= len(a.destinations) {
		return
	}
	if err := a.commitDestinationProfile(); err != nil {
		a.showError(err)
		return
	}
	cfg := a.currentConfig()
	cfg.Destinations = cloneDestinations(a.destinations)
	cfg.SelectedDestination = a.destinations[a.selectedDestination].Name
	cfg.RDPUser = a.destinations[a.selectedDestination].WindowsUser
	cfg.RoomProof = a.destinations[a.selectedDestination].RoomProof
	cfg.Proxy = firstNonEmpty(a.destinations[a.selectedDestination].Proxy, "env")
	cfg.setRelayAddresses(a.destinations[a.selectedDestination].RelayAddrs)
	a.mu.Lock()
	a.cfg = cfg
	a.mu.Unlock()
	if err := saveSettingsConfig(cfg); err != nil {
		a.showError(err)
		return
	}
	setHomeLogTargets(cfg)
	if err := activateWindowsProfileCredential(cfg); err != nil {
		a.appendLog("Could not activate the selected destination's Windows login: %v", err)
	}
	if requested, err := requestSelectedSMBProfileSync(cfg, false); err != nil {
		a.appendLog("Could not apply the selected SMB profile: %v", err)
	} else if requested {
		a.appendLog("Approve the elevation request to apply SMB alias %s for profile %s.", selectedSMBAlias(cfg), cfg.SelectedDestination)
	}
	a.restartHomePresence()
	a.refreshRelayStatusAsync()
}

func (a *clientApp) setRelayURLList(values []string, selectIndex int) {
	a.relayURLs = uniqueRelayURLs(values)
	if len(a.relayURLs) == 0 {
		selectIndex = -1
	} else if selectIndex < 0 {
		selectIndex = 0
	} else if selectIndex >= len(a.relayURLs) {
		selectIndex = len(a.relayURLs) - 1
	}
	if a.relayList != nil {
		_ = a.relayList.SetModel(append([]string(nil), a.relayURLs...))
		_ = a.relayList.SetCurrentIndex(selectIndex)
	}
	a.setRelayEditorFromIndex(selectIndex)
	a.updateRelayButtons()
}

func (a *clientApp) setRelayEditorFromIndex(index int) {
	if a.relayEdit == nil {
		return
	}
	if index >= 0 && index < len(a.relayURLs) {
		_ = a.relayEdit.SetText(a.relayURLs[index])
		return
	}
	_ = a.relayEdit.SetText("")
}

func (a *clientApp) relaySelectionChanged() {
	index := -1
	if a.relayList != nil {
		index = a.relayList.CurrentIndex()
	}
	a.setRelayEditorFromIndex(index)
	a.updateRelayButtons()
}

func (a *clientApp) updateRelayButtons() {
	if a.relayList == nil {
		return
	}
	index := a.relayList.CurrentIndex()
	hasSelection := index >= 0 && index < len(a.relayURLs)
	if a.relayUpdate != nil {
		a.relayUpdate.SetEnabled(hasSelection)
	}
	if a.relayDelete != nil {
		a.relayDelete.SetEnabled(hasSelection)
	}
	if a.relayUp != nil {
		a.relayUp.SetEnabled(hasSelection && index > 0)
	}
	if a.relayDown != nil {
		a.relayDown.SetEnabled(hasSelection && index < len(a.relayURLs)-1)
	}
}

func (a *clientApp) relayURLFromEditor() (string, error) {
	if a.relayEdit == nil {
		return "", errors.New("relay service base URL editor is not available")
	}
	return tunnel.RelayServiceBaseURL(a.relayEdit.Text())
}

func (a *clientApp) addRelayURL() {
	value, err := a.relayURLFromEditor()
	if err != nil {
		a.showError(err)
		return
	}
	values := a.relayURLListValues()
	for i, existing := range values {
		if strings.EqualFold(existing, value) {
			a.setRelayURLList(values, i)
			return
		}
	}
	values = append(values, value)
	a.setRelayURLList(values, len(values)-1)
}

func (a *clientApp) updateRelayURL() {
	index := -1
	if a.relayList != nil {
		index = a.relayList.CurrentIndex()
	}
	if index < 0 || index >= len(a.relayURLs) {
		a.addRelayURL()
		return
	}
	value, err := a.relayURLFromEditor()
	if err != nil {
		a.showError(err)
		return
	}
	values := a.relayURLListValues()
	values[index] = value
	values = uniqueRelayURLs(values)
	nextIndex := index
	for i, existing := range values {
		if strings.EqualFold(existing, value) {
			nextIndex = i
			break
		}
	}
	a.setRelayURLList(values, nextIndex)
}

func (a *clientApp) deleteRelayURL() {
	if a.relayList == nil {
		return
	}
	index := a.relayList.CurrentIndex()
	if index < 0 || index >= len(a.relayURLs) {
		return
	}
	values := a.relayURLListValues()
	values = append(values[:index], values[index+1:]...)
	a.setRelayURLList(values, index)
}

func (a *clientApp) moveRelayURL(delta int) {
	if a.relayList == nil {
		return
	}
	index := a.relayList.CurrentIndex()
	a.moveRelayURLTo(index, index+delta)
}

func (a *clientApp) moveRelayURLTo(from, to int) {
	if from < 0 || from >= len(a.relayURLs) || to < 0 || to >= len(a.relayURLs) || from == to {
		return
	}
	values := a.relayURLListValues()
	value := values[from]
	values = append(values[:from], values[from+1:]...)
	if to >= len(values) {
		values = append(values, value)
	} else {
		values = append(values[:to], append([]string{value}, values[to:]...)...)
	}
	a.setRelayURLList(values, to)
}

func (a *clientApp) relayListMouseDown(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton {
		return
	}
	a.relayDragIndex = a.relayListIndexAt(x, y)
	a.relayDragStartY = y
	a.relayDragging = false
	if a.relayDragIndex >= 0 {
		_ = a.relayList.SetCurrentIndex(a.relayDragIndex)
	}
}

func (a *clientApp) relayListMouseMove(_, y int, button walk.MouseButton) {
	if button&walk.LeftButton == 0 || a.relayDragIndex < 0 {
		return
	}
	if absInt(y-a.relayDragStartY) > 4 {
		a.relayDragging = true
	}
}

func (a *clientApp) relayListMouseUp(x, y int, button walk.MouseButton) {
	if button != walk.LeftButton {
		return
	}
	from := a.relayDragIndex
	dragging := a.relayDragging
	a.relayDragIndex = -1
	a.relayDragging = false
	if !dragging || from < 0 {
		return
	}
	to := a.relayListIndexAt(x, y)
	if to < 0 {
		if y < 0 {
			to = 0
		} else {
			to = len(a.relayURLs) - 1
		}
	}
	a.moveRelayURLTo(from, to)
}

func (a *clientApp) relayListIndexAt(x, y int) int {
	if a.relayList == nil || len(a.relayURLs) == 0 {
		return -1
	}
	lParam := uintptr(uint32(uint16(x)) | uint32(uint16(y))<<16)
	result := uint32(a.relayList.SendMessage(win.LB_ITEMFROMPOINT, 0, lParam))
	if win.HIWORD(result) != 0 {
		return -1
	}
	index := int(win.LOWORD(result))
	if index < 0 || index >= len(a.relayURLs) {
		return -1
	}
	return index
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func (a *clientApp) setupNotifyIcon() error {
	ni, err := walk.NewNotifyIcon(a.mw)
	if err != nil {
		return err
	}
	a.ni = ni
	if err := ni.SetIcon(appIcon()); err != nil {
		return err
	}
	if err := ni.SetToolTip("DeskFerry"); err != nil {
		return err
	}
	ni.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			a.showWindow()
		}
	})

	a.trayOpen = trayAction("Open Control Panel", a.showWindow)
	a.trayConnect = trayAction("Connect", a.connectFromUI)
	a.trayStop = trayAction("Stop Tunnel", a.stopTunnel)
	a.trayRDP = trayAction("Open Remote Desktop", a.openRemoteDesktop)
	quit := trayAction("Quit", func() {
		a.exiting = true
		_ = a.mw.Close()
	})

	actions := ni.ContextMenu().Actions()
	for _, action := range []*walk.Action{
		a.trayOpen,
		walk.NewSeparatorAction(),
		a.trayConnect,
		a.trayStop,
		a.trayRDP,
		walk.NewSeparatorAction(),
		quit,
	} {
		if err := actions.Add(action); err != nil {
			return err
		}
	}
	return ni.SetVisible(true)
}

func trayAction(text string, action func()) *walk.Action {
	item := walk.NewAction()
	_ = item.SetText(text)
	item.Triggered().Attach(action)
	return item
}

func appIcon() *walk.Icon {
	return uikit.AppIcon()
}

func (a *clientApp) showWindow() {
	if a.mw == nil {
		return
	}
	a.mw.Show()
	_ = a.mw.SetFocus()
}

func (a *clientApp) openWorkServices() {
	exe, err := os.Executable()
	if err != nil {
		a.showError(err)
		return
	}
	if err := exec.Command(exe, "-work-configurator").Start(); err != nil {
		a.showError(err)
	}
}

func (a *clientApp) connectFromUI() {
	if a.isTunnelRunning() {
		a.stopTunnel()
		return
	}
	if err := a.saveFromUI(false); err != nil {
		a.showError(err)
		return
	}
	a.startTunnelFromUI(true)
}

func (a *clientApp) saveFromUI(showMessage bool) error {
	roomCredentialChanged := a.roomPass.Text() != "" || a.clearRoomPassword.Checked()
	cfg, err := a.configFromUI()
	if err != nil {
		if showMessage {
			a.showError(err)
		}
		return err
	}
	wasRunning := a.isTunnelRunning()
	a.closeWinRMSession()
	if wasRunning {
		a.stopTunnel()
	}
	a.setConfig(cfg)
	if err := saveSettingsConfig(cfg); err != nil {
		if showMessage {
			a.showError(err)
		}
		return err
	}
	setHomeLogTargets(cfg)
	if err := activateWindowsProfileCredential(cfg); err != nil {
		a.appendLog("Could not activate the selected destination's Windows login: %v", err)
	}
	if requested, syncErr := requestSelectedSMBProfileSync(cfg, roomCredentialChanged); syncErr != nil {
		if showMessage {
			a.showError(syncErr)
		}
		a.appendLog("Could not apply the selected SMB profile: %v", syncErr)
	} else if requested {
		a.appendLog("Approve the elevation request to apply SMB alias %s for profile %s.", selectedSMBAlias(cfg), cfg.SelectedDestination)
	}
	a.restartHomePresence()
	a.refreshRelayStatusAsync()
	if wasRunning {
		if err := a.startTunnel(false); err != nil {
			if showMessage {
				a.showError(err)
			}
			return err
		}
	}
	if showMessage {
		a.appendLog("Saved settings.")
	}
	return nil
}

func (a *clientApp) configFromUI() (config, error) {
	if err := a.commitDestinationProfile(); err != nil {
		return config{}, err
	}
	relayURLs := a.destinations[a.selectedDestination].RelayAddrs
	cfg := config{
		RelayAddrs:      relayURLs,
		ListenAddr:      strings.TrimSpace(a.listenAddr.Text()),
		WinRMListenAddr: strings.TrimSpace(a.winrmListen.Text()),
		Proxy:           strings.TrimSpace(a.proxy.Text()),
		RDPUser:         strings.TrimSpace(a.rdpUser.Text()),
		Destinations:    cloneDestinations(a.destinations),
	}
	if a.selectedDestination >= 0 && a.selectedDestination < len(a.destinations) {
		cfg.SelectedDestination = a.destinations[a.selectedDestination].Name
	}
	if len(relayURLs) > 0 {
		cfg.RelayAddr = relayURLs[0]
	}
	cfg.applyDefaults()
	if normalized, err := normalizeRelayURLs(cfg.RelayAddr, cfg.RelayAddrs); err != nil {
		return config{}, err
	} else {
		cfg.setRelayAddresses(normalized)
	}
	if a.selectedDestination >= 0 && a.selectedDestination < len(cfg.Destinations) {
		cfg.Destinations[a.selectedDestination].WindowsUser = cfg.RDPUser
		cfg.Destinations[a.selectedDestination].SMBAlias = strings.TrimSpace(a.smbAlias.Text())
		if err := homenetwork.ValidateAlias(cfg.Destinations[a.selectedDestination].SMBAlias); err != nil {
			return config{}, err
		}
		proof := cfg.Destinations[a.selectedDestination].RoomProof
		if a.clearRoomPassword.Checked() {
			proof = ""
		} else if password := a.roomPass.Text(); password != "" {
			proof = tunnel.RoomPasswordProof(cfg.primaryRelayAddress(), "", password)
		}
		cfg.Destinations[a.selectedDestination].RoomProof = proof
		cfg.RoomProof = proof
	}
	if _, _, err := net.SplitHostPort(cfg.ListenAddr); err != nil {
		return config{}, fmt.Errorf("local RDP address must be host:port: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (a *clientApp) setConfig(cfg config) {
	a.mu.Lock()
	a.cfg = cfg
	a.mu.Unlock()
	a.onUI(func() {
		a.setDestinations(cfg.Destinations, cfg.SelectedDestination)
		a.setRelayURLList(cfg.relayAddresses(), 0)
		_ = a.listenAddr.SetText(cfg.ListenAddr)
		_ = a.proxy.SetText(cfg.Proxy)
		_ = a.rdpUser.SetText(cfg.RDPUser)
		if selected := cfg.selectedProfile(); selected != nil {
			_ = a.smbAlias.SetText(selected.SMBAlias)
		}
		_ = a.winrmListen.SetText(cfg.WinRMListenAddr)
		_ = a.roomPass.SetText("")
		a.clearRoomPassword.SetChecked(false)
	})
}

func (a *clientApp) currentConfig() config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

func (a *clientApp) startTunnel(openRDP bool) error {
	cfg := a.currentConfig()
	if err := activateWindowsProfileCredential(cfg); err != nil {
		log.Printf("activate saved Windows login for RDP and SMB: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := listenLocalRDP(cfg)
	if err != nil {
		cancel()
		return localListenError(cfg.ListenAddr, err)
	}
	var winrmListener net.Listener
	if cfg.roomProof() != "" {
		winrmListener, err = net.Listen("tcp", cfg.WinRMListenAddr)
		if err != nil {
			cancel()
			_ = listener.Close()
			return fmt.Errorf("listen for local WinRM on %s: %w", cfg.WinRMListenAddr, err)
		}
	}

	forwards := openTCPForwards(cfg, a.appendLog)

	a.mu.Lock()
	if a.listener != nil {
		a.mu.Unlock()
		cancel()
		_ = listener.Close()
		if winrmListener != nil {
			_ = winrmListener.Close()
		}
		for _, forward := range forwards {
			_ = forward.listener.Close()
		}
		if openRDP {
			if err := launchMSTSC(cfg); err != nil {
				a.appendLog("Could not open Remote Desktop: %v", err)
			}
		}
		return nil
	}
	a.cancel = cancel
	a.listener = listener
	a.winrmListener = winrmListener
	a.tcpForwards = forwards
	a.activeLocal = 0
	a.rdpRoutes = make(map[string]string)
	a.activeWinRM = 0
	a.mu.Unlock()

	a.appendLog("Local RDP listener started on %s.", listener.Addr())
	if winrmListener != nil {
		a.appendLog("Local WinRM listener started on %s.", winrmListener.Addr())
	}
	a.refreshLocalState()
	go func() {
		err := serveListener(ctx, cfg, listener, a.localConnStarted, a.localConnDone, a.appendLog, a.localConnRouted)
		if err != nil && ctx.Err() == nil {
			a.appendLog("Listener stopped: %v", err)
		}
		a.mu.Lock()
		if a.listener == listener {
			a.listener = nil
			a.cancel = nil
			a.activeLocal = 0
			a.rdpRoutes = nil
		}
		a.mu.Unlock()
		a.refreshLocalState()
	}()
	if winrmListener != nil {
		go func() {
			err := serveWinRMListener(ctx, cfg, winrmListener, a.appendLog)
			if err != nil && ctx.Err() == nil {
				a.appendLog("WinRM listener stopped: %v", err)
			}
		}()
	}
	serveTCPForwards(ctx, cfg, forwards, a.appendLog)

	if openRDP {
		if err := launchMSTSC(cfg); err != nil {
			a.appendLog("Could not open Remote Desktop: %v", err)
		}
	}
	return nil
}

func (a *clientApp) stopTunnel() {
	a.closeWinRMSession()
	a.mu.Lock()
	cancel := a.cancel
	listener := a.listener
	winrmListener := a.winrmListener
	forwards := a.tcpForwards
	a.cancel = nil
	a.listener = nil
	a.winrmListener = nil
	a.tcpForwards = nil
	a.activeLocal = 0
	a.rdpRoutes = nil
	a.activeWinRM = 0
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if listener != nil {
		_ = listener.Close()
		a.appendLog("Local RDP listener stopped.")
	}
	if winrmListener != nil {
		_ = winrmListener.Close()
		a.appendLog("Local WinRM listener stopped.")
	}
	closeTCPForwards(forwards, a.appendLog)
	a.refreshLocalState()
}

func (a *clientApp) isTunnelRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.listener != nil
}

func (a *clientApp) localConnStarted(remote string) {
	a.mu.Lock()
	if a.rdpRoutes == nil {
		a.rdpRoutes = make(map[string]string)
	}
	a.rdpRoutes[remote] = ""
	a.activeLocal++
	a.mu.Unlock()
	a.appendLog("RDP connection from %s.", remote)
	a.refreshLocalState()
}

func (a *clientApp) localConnRouted(remote, relay string) {
	a.mu.Lock()
	if _, exists := a.rdpRoutes[remote]; exists {
		a.rdpRoutes[remote] = relay
	}
	a.mu.Unlock()
	a.refreshLocalState()
}

func activeRDPRelayText(routes map[string]string) string {
	counts := make(map[string]int)
	pending := 0
	for _, relay := range routes {
		if relay == "" {
			pending++
			continue
		}
		counts[relay]++
	}
	var labels []string
	for relay, count := range counts {
		labels = append(labels, fmt.Sprintf("%s (%d connected)", relay, count))
	}
	sort.Strings(labels)
	if pending > 0 {
		labels = append(labels, fmt.Sprintf("%d establishing", pending))
	}
	if len(labels) == 0 {
		return "RDP relay: no connected session"
	}
	return "RDP relay: " + strings.Join(labels, "; ")
}

func (a *clientApp) localConnDone(remote string) {
	a.mu.Lock()
	delete(a.rdpRoutes, remote)
	if a.activeLocal > 0 {
		a.activeLocal--
	}
	a.mu.Unlock()
	a.appendLog("RDP connection closed from %s.", remote)
	a.refreshLocalState()
}

func (a *clientApp) refreshLocalState() {
	a.mu.Lock()
	running := a.listener != nil
	active := a.activeLocal
	cfg := a.cfg
	routeText := activeRDPRelayText(a.rdpRoutes)
	a.mu.Unlock()

	a.onUI(func() {
		_ = a.relayStatus.SetText(routeText)
		_ = a.relayStatus.SetToolTipText(routeText)
		_ = a.sessionStatus.SetText(rdpSessionText(running, active))
		if a.destinationList != nil {
			a.destinationList.SetEnabled(!running)
		}
		if a.destinationAdd != nil {
			a.destinationAdd.SetEnabled(!running)
		}
		if a.destinationRename != nil {
			a.destinationRename.SetEnabled(!running)
		}
		if a.destinationDelete != nil {
			a.destinationDelete.SetEnabled(!running && len(a.destinations) > 1)
		}
		if running {
			_ = a.tunnelStatus.SetText("Running")
			_ = a.connectButton.SetText("Stop Tunnel")
			_ = a.rdpStatus.SetText(fmt.Sprintf("%s (%d active)", cfg.ListenAddr, active))
			_ = a.trayConnect.SetEnabled(false)
			_ = a.trayStop.SetEnabled(true)
			_ = a.trayRDP.SetEnabled(true)
			_ = a.ni.SetToolTip("DeskFerry: running")
		} else {
			_ = a.tunnelStatus.SetText("Stopped")
			_ = a.connectButton.SetText("Connect")
			_ = a.rdpStatus.SetText(cfg.ListenAddr)
			_ = a.trayConnect.SetEnabled(true)
			_ = a.trayStop.SetEnabled(false)
			_ = a.trayRDP.SetEnabled(false)
			_ = a.ni.SetToolTip("DeskFerry: stopped")
		}
	})
}

func (a *clientApp) openRemoteDesktop() {
	if !a.isTunnelRunning() {
		if err := a.saveFromUI(false); err != nil {
			a.showError(err)
			return
		}
	}
	a.startTunnelFromUI(true)
}

func (a *clientApp) copyRDPAddress() {
	cfg := a.currentConfig()
	if err := walk.Clipboard().SetText(mstscTarget(cfg.ListenAddr)); err != nil {
		a.showError(err)
		return
	}
	a.appendLog("Copied RDP address: %s", mstscTarget(cfg.ListenAddr))
}

func (a *clientApp) executeWinRM() {
	if !a.isTunnelRunning() {
		if err := a.saveFromUI(false); err != nil {
			a.showError(err)
			return
		}
	}
	cfg := a.currentConfig()
	if cfg.roomProof() == "" {
		a.showError(errors.New("a room password is required before WinRM can be used"))
		return
	}
	user := strings.TrimSpace(a.rdpUser.Text())
	password := a.rdpPass.Text()
	command := strings.TrimSpace(a.winrmCommand.Text())
	if password == "" {
		savedUser, savedPassword, savedErr := readWindowsCredential(cfg)
		if savedErr != nil {
			a.showError(errors.New("enter a Windows password or save a Windows login for this destination"))
			return
		}
		user, password = savedUser, savedPassword
		_ = a.rdpUser.SetText(user)
	}
	if user == "" || command == "" {
		a.showError(errors.New("Windows username and PowerShell command are required"))
		return
	}
	_, port, err := net.SplitHostPort(cfg.WinRMListenAddr)
	if err != nil {
		a.showError(err)
		return
	}
	if !a.isTunnelRunning() {
		if err := a.startTunnel(false); err != nil {
			a.showError(err)
			return
		}
	}
	_ = a.rdpPass.SetText("")
	a.executeWinRMButton.SetEnabled(false)
	_ = a.winrmOutput.SetText("Running...")
	go func() {
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		manager := a.winRMSession
		if manager == nil {
			manager = newWinRMSessionManager(defaultWinRMSessionIdleTimeout)
			a.winRMSession = manager
		}
		response, runErr := manager.Execute(ctx, cfg.SelectedDestination, user, password, command, port)
		text := strings.TrimSpace(response.Output)
		if runErr != nil {
			if text != "" {
				text += "\r\n\r\n"
			}
			text += "WinRM command failed: " + runErr.Error()
		}
		if text == "" {
			text = "Command completed without output."
		}
		a.onUI(func() {
			_ = a.winrmOutput.SetText(text)
			a.executeWinRMButton.SetEnabled(true)
		})
		a.appendLog("WinRM command completed success=%t reused_session=%t elapsed=%s.", runErr == nil, response.Reused, time.Since(started).Round(time.Millisecond))
	}()
}

func (a *clientApp) closeWinRMSession() {
	if a.winRMSession != nil {
		a.winRMSession.Close()
	}
}

func (a *clientApp) saveWindowsCredentials() {
	if err := a.saveFromUI(false); err != nil {
		a.showError(err)
		return
	}
	cfg := a.currentConfig()
	user := strings.TrimSpace(a.rdpUser.Text())
	pass := a.rdpPass.Text()
	if user == "" {
		a.showError(errors.New("Windows username is required"))
		return
	}
	needsQualification := windowsUserNeedsQualification(user)
	passwordlessWasEnabled := false
	if profile := cfg.selectedProfile(); profile != nil {
		passwordlessWasEnabled = profile.PasswordlessRDP
	}
	if needsQualification || pass == "" || passwordlessWasEnabled {
		if cfg.roomProof() == "" {
			if pass == "" {
				a.showError(errors.New("a saved room password is required to configure passwordless Remote Desktop on the Work computer"))
				return
			}
		} else {
			if !a.isTunnelRunning() {
				if err := a.startTunnel(false); err != nil {
					a.showError(err)
					return
				}
			}
			_, port, err := net.SplitHostPort(cfg.WinRMListenAddr)
			if err != nil {
				a.showError(err)
				return
			}
			a.saveWindowsButton.SetEnabled(false)
			a.appendLog("Preparing Windows login %s on the Work computer before saving it.", user)
			go a.prepareWindowsCredentialSave(cfg, user, pass, port, needsQualification, passwordlessWasEnabled)
			return
		}
	}
	a.finishWindowsCredentialSave(cfg, user, pass)
}

func (a *clientApp) prepareWindowsCredentialSave(cfg config, user, pass, port string, needsQualification, passwordlessWasEnabled bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	manager := a.winRMSession
	if manager == nil {
		manager = newWinRMSessionManager(defaultWinRMSessionIdleTimeout)
		a.winRMSession = manager
	}
	prepared, err := prepareWindowsLogin(ctx, manager, cfg, user, pass, port, needsQualification, passwordlessWasEnabled)
	if err != nil {
		a.onUI(func() {
			a.saveWindowsButton.SetEnabled(true)
			if pass == "" || passwordlessWasEnabled {
				a.showError(fmt.Errorf("update Remote Desktop security on the Work computer: %w", err))
				return
			}
			a.appendLog("Could not qualify local Windows username %s; saving it as entered: %v", user, err)
			a.finishWindowsCredentialSave(cfg, user, pass)
		})
		return
	}
	a.onUI(func() {
		a.saveWindowsButton.SetEnabled(true)
		a.finishWindowsCredentialSave(cfg, prepared, pass)
	})
}

// prepareWindowsLogin readies a Windows login on the Work computer over
// WinRM before it is saved: it qualifies a bare local username with the
// computer's name, and an empty password turns off Network Level
// Authentication for passwordless Remote Desktop (a password after a
// passwordless login turns it back on). It returns the username to save. A
// failed Remote Desktop security change must stop the save; a failed
// qualification may be ignored by saving the username as entered.
func prepareWindowsLogin(ctx context.Context, manager *winRMSessionManager, cfg config, user, pass, port string, needsQualification, passwordlessWasEnabled bool) (string, error) {
	// A WinRM dial to an offline Work agent retries for the whole relay
	// window, so check presence first and fail within seconds instead.
	checkCtx, checkCancel := context.WithTimeout(ctx, 7*time.Second)
	err := checkWorkAgentOnlineFor(checkCtx, cfg, "The Work computer was not changed.")
	checkCancel()
	if err == nil && needsQualification {
		var response winRMResponse
		response, err = manager.Execute(ctx, cfg.SelectedDestination, user, pass, "[Environment]::MachineName", port)
		if err == nil {
			qualifiedUser, qualifyErr := qualifyLocalWindowsUser(response.Output, user)
			if qualifyErr == nil {
				user = qualifiedUser
			}
			err = qualifyErr
		}
	}
	if err == nil && pass == "" {
		const configurePasswordlessRDP = `$path = 'HKLM:\SYSTEM\CurrentControlSet\Control\Terminal Server\WinStations\RDP-Tcp'; Set-ItemProperty -LiteralPath $path -Name UserAuthentication -Type DWord -Value 0; Set-ItemProperty -LiteralPath $path -Name SecurityLayer -Type DWord -Value 0`
		_, err = manager.Execute(ctx, cfg.SelectedDestination, user, pass, configurePasswordlessRDP, port)
	} else if err == nil && passwordlessWasEnabled {
		const configureNLARDP = `$path = 'HKLM:\SYSTEM\CurrentControlSet\Control\Terminal Server\WinStations\RDP-Tcp'; Set-ItemProperty -LiteralPath $path -Name UserAuthentication -Type DWord -Value 1; Set-ItemProperty -LiteralPath $path -Name SecurityLayer -Type DWord -Value 2`
		_, err = manager.Execute(ctx, cfg.SelectedDestination, user, pass, configureNLARDP, port)
	}
	return user, err
}

func (a *clientApp) finishWindowsCredentialSave(cfg config, user, pass string) {
	cfg, err := persistWindowsLogin(cfg, user, pass, a.appendLog)
	if err != nil {
		a.showError(err)
		return
	}
	a.setConfig(cfg)
	a.closeWinRMSession()
	_ = a.rdpPass.SetText("")
	a.appendLog("Saved shared RDP, WinRM, and SMB login in Windows Credential Manager for destination %s.", cfg.SelectedDestination)
}

// persistWindowsLogin saves the selected destination's Windows login in
// Credential Manager for RDP, WinRM and SMB, records the username in the
// settings and refreshes the Remote Desktop profile.
func persistWindowsLogin(cfg config, user, pass string, logf func(string, ...any)) (config, error) {
	if err := saveWindowsCredential(cfg, user, pass); err != nil {
		return cfg, err
	}
	cfg.RDPUser = user
	if profile := cfg.selectedProfile(); profile != nil {
		profile.WindowsUser = user
		profile.PasswordlessRDP = pass == ""
	}
	if err := saveSettingsConfig(cfg); err != nil {
		return cfg, err
	}
	if _, err := writeMSTSCRDPFile(cfg); err != nil {
		logf("Saved Windows login, but could not update the Remote Desktop profile: %v", err)
	}
	return cfg, nil
}

func windowsUserNeedsQualification(user string) bool {
	user = strings.TrimSpace(user)
	return user != "" && !strings.Contains(user, `\`) && !strings.Contains(user, "@")
}

func qualifyLocalWindowsUser(host, user string) (string, error) {
	host = strings.TrimSpace(host)
	user = strings.TrimSpace(user)
	if !windowsUserNeedsQualification(user) {
		return user, nil
	}
	if host == "" || strings.ContainsAny(host, `\/@ \t\r\n`) {
		return "", fmt.Errorf("Work computer returned invalid name %q", host)
	}
	return host + `\` + user, nil
}

func (a *clientApp) forgetWindowsCredentials() {
	cfg, err := a.configFromUI()
	if err != nil {
		a.showError(err)
		return
	}
	if err := deleteWindowsCredential(cfg); err != nil {
		a.showError(err)
		return
	}
	a.closeWinRMSession()
	a.appendLog("Removed the shared RDP, WinRM, and SMB login for destination %s.", cfg.SelectedDestination)
}

func (a *clientApp) openDashboard() {
	cfg := a.currentConfig()
	if err := shellOpen(dashboardURL(cfg.primaryRelayAddress())); err != nil {
		a.showError(err)
	}
}

func (a *clientApp) restartHomePresence() {
	a.mu.Lock()
	if a.statusCancel != nil {
		a.statusCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.statusCancel = cancel
	cfg := a.cfg
	a.mu.Unlock()

	go a.homePresenceLoop(ctx, cfg)
}

func (a *clientApp) homePresenceLoop(ctx context.Context, cfg config) {
	for {
		a.setHomePresence("Connecting")
		conn, relayAddr, err := dialWebSocketFallback(ctx, cfg, tunnel.RoleHomeAgent)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.setHomePresence("Offline")
			a.appendLog("Home status connection failed: %v", err)
		} else {
			a.setHomePresence("Online")
			a.appendLog("Home status connected relay=%s proxy=%s protocol=%s.", relayAddr, tunnel.ProxyRouteForLog(relayAddr, cfg.Proxy), tunnel.MessageConnProtocol(conn))
			_, _, err = conn.Read(ctx)
			tunnel.CloseMessageConn(conn)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				a.setHomePresence("Reconnecting")
				a.appendLog("Home status disconnected: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (a *clientApp) setHomePresence(text string) {
	a.onUI(func() {
		_ = a.homeStatus.SetText(text)
	})
}

func (a *clientApp) refreshRelayStatusAsync() {
	a.mu.Lock()
	if a.exiting {
		a.mu.Unlock()
		return
	}
	cfg := a.cfg
	if a.dashboardCancel != nil {
		a.dashboardCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.dashboardCancel = cancel
	a.mu.Unlock()
	a.onUI(func() { a.updateWorkTarget(cfg) })
	go a.followRelayStatus(ctx, cfg)
}

func (a *clientApp) appendLog(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	log.Print(line)
	if a.logView == nil || a.mw == nil {
		return
	}
	a.onUI(func() {
		a.logView.AppendText(time.Now().Format("15:04:05") + "  " + line + "\r\n")
	})
}

func (a *clientApp) showError(err error) {
	if err == nil {
		return
	}
	walk.MsgBox(a.mw, appTitle(), err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
}

func (a *clientApp) onUI(f func()) {
	if a.mw == nil {
		return
	}
	a.mw.Synchronize(f)
}

func (a *clientApp) shutdown() {
	a.mu.Lock()
	a.exiting = true
	cancel := a.statusCancel
	a.statusCancel = nil
	dashboardCancel := a.dashboardCancel
	a.dashboardCancel = nil
	a.mu.Unlock()
	a.stopTunnel()
	if cancel != nil {
		cancel()
	}
	if dashboardCancel != nil {
		dashboardCancel()
	}
	if a.ni != nil {
		_ = a.ni.SetVisible(false)
		_ = a.ni.Dispose()
	}
}

func loadConfig(relayURL, listenAddr, proxyFlag string) (config, error) {
	cfg := defaultConfig()
	if saved, ok, err := loadSavedConfig(); err != nil {
		return config{}, err
	} else if ok {
		cfg.merge(saved)
	}
	if strings.TrimSpace(relayURL) != "" {
		cfg.RelayAddr = strings.TrimSpace(relayURL)
		cfg.RelayAddrs = nil
	}
	if strings.TrimSpace(listenAddr) != "" {
		cfg.ListenAddr = strings.TrimSpace(listenAddr)
	}
	if strings.TrimSpace(proxyFlag) != "" {
		cfg.Proxy = strings.TrimSpace(proxyFlag)
	}
	cfg.applyDefaults()
	normalized, err := normalizeRelayURLs(cfg.RelayAddr, cfg.RelayAddrs)
	if err != nil {
		return config{}, err
	}
	cfg.setRelayAddresses(normalized)
	if alias := installedSMBCredentialTarget(); alias != "" {
		for index := range cfg.Destinations {
			if strings.EqualFold(cfg.Destinations[index].Name, cfg.SelectedDestination) && strings.TrimSpace(cfg.Destinations[index].SMBAlias) == "" {
				cfg.Destinations[index].SMBAlias = alias
				break
			}
		}
	}
	if err := cfg.ensureDestinations(); err != nil {
		return config{}, err
	}
	return cfg, cfg.validate()
}

// importInstalledWorkProfile performs the one-time bridge from the legacy
// service-command-line configuration into the shared Windows profile list.
// Work-only targets remain owned by the service configuration.
func importInstalledWorkProfile(cfg *config) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	commandLine, installed, err := winservice.CommandLine("DeskFerryAgent")
	if err != nil {
		return false, err
	}
	if !installed {
		return false, nil
	}
	args := windowsCommandLineArgs(commandLine)
	relays := splitRelayURLs(commandLineOption(args, "-relay-url"))
	if len(relays) == 0 {
		return false, nil
	}
	bases, room, err := tunnel.SplitRelayRoomURLs(relays)
	if err != nil {
		return false, err
	}
	proxy := firstNonEmpty(commandLineOption(args, "-proxy"), "env")
	for _, profile := range cfg.Destinations {
		if strings.EqualFold(profile.Room, room) && strings.EqualFold(firstNonEmpty(profile.Proxy, "env"), proxy) && slicesEqualFold(profile.RelayBases, bases) {
			return false, nil
		}
	}
	name := "This PC"
	seen := make(map[string]bool, len(cfg.Destinations))
	for _, profile := range cfg.Destinations {
		seen[strings.ToLower(profile.Name)] = true
	}
	baseName := name
	for suffix := 2; seen[strings.ToLower(name)]; suffix++ {
		name = fmt.Sprintf("%s %d", baseName, suffix)
	}
	proof := ""
	if passwordPath := commandLineOption(args, "-room-password-file"); passwordPath != "" {
		if protected, readErr := os.ReadFile(passwordPath); readErr == nil {
			if password, unprotectErr := winsecret.Unprotect(protected); unprotectErr == nil {
				proof = tunnel.RoomPasswordProof(relays[0], "", password)
			}
		}
	}
	cfg.Destinations = append(cfg.Destinations, destinationProfile{
		Name:       name,
		RelayAddrs: relays,
		RelayBases: bases,
		Room:       room,
		Proxy:      proxy,
		RoomProof:  proof,
		SMBAlias:   homenetwork.DefaultAlias,
	})
	return true, nil
}

func windowsCommandLineArgs(commandLine string) []string {
	ptr, err := windows.UTF16PtrFromString(strings.TrimSpace(commandLine))
	if err != nil {
		return nil
	}
	var count int32
	argv, err := windows.CommandLineToArgv(ptr, &count)
	if err != nil {
		return nil
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argv)))
	out := make([]string, 0, count)
	for index := int32(0); index < count; index++ {
		out = append(out, windows.UTF16ToString(argv[index][:]))
	}
	return out
}

func commandLineOption(args []string, option string) string {
	for index, arg := range args {
		if strings.EqualFold(arg, option) && index+1 < len(args) {
			return strings.TrimSpace(args[index+1])
		}
		if strings.HasPrefix(strings.ToLower(arg), strings.ToLower(option)+"=") {
			return strings.TrimSpace(strings.SplitN(arg, "=", 2)[1])
		}
	}
	return ""
}

func defaultConfig() config {
	return config{
		ListenAddr:          defaultListenAddr,
		WinRMListenAddr:     defaultWinRMListenAddr,
		RelayAddr:           defaultRelayURL,
		RelayAddrs:          defaultRelayRoomURLs(),
		Proxy:               "env",
		Destinations:        []destinationProfile{{Name: "Work", RelayAddrs: defaultRelayRoomURLs(), RelayBases: defaultRelayBases(), Room: defaultRoomName, Proxy: "env", SMBAlias: homenetwork.DefaultAlias}},
		SelectedDestination: "Work",
	}
}

func loadSavedConfig() (config, bool, error) {
	path, err := settingsPath()
	if err != nil {
		return config{}, false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return config{}, false, nil
	}
	if err != nil {
		return config{}, false, fmt.Errorf("read saved settings: %w", err)
	}
	var cfg config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return config{}, false, fmt.Errorf("decode saved settings: %w", err)
	}
	return cfg, true, nil
}

func saveSettingsConfig(cfg config) error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create settings directory: %w", err)
	}
	data, err := json.MarshalIndent(config{
		ListenAddr:          cfg.ListenAddr,
		RelayAddr:           cfg.primaryRelayAddress(),
		RelayAddrs:          cfg.relayAddresses(),
		Proxy:               cfg.Proxy,
		RDPUser:             cfg.RDPUser,
		WinRMListenAddr:     cfg.WinRMListenAddr,
		RoomProof:           cfg.roomProof(),
		Destinations:        cloneDestinations(cfg.Destinations),
		SelectedDestination: cfg.SelectedDestination,
	}, "", "  ")
	if err != nil {
		return err
	}
	return uiproxy.Write(path, append(data, '\n'))
}

func settingsPath() (string, error) {
	base := os.Getenv("APPDATA")
	if base == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		base = dir
	}
	return filepath.Join(base, "DeskFerry", "home-client.json"), nil
}

func (c *config) merge(other config) {
	if strings.TrimSpace(other.ListenAddr) != "" {
		c.ListenAddr = other.ListenAddr
	}
	if strings.TrimSpace(other.RelayAddr) != "" {
		c.RelayAddr = other.RelayAddr
	}
	if len(other.RelayAddrs) > 0 {
		c.RelayAddrs = append([]string(nil), other.RelayAddrs...)
	}
	if strings.TrimSpace(other.Proxy) != "" {
		c.Proxy = other.Proxy
	}
	if strings.TrimSpace(other.RDPUser) != "" {
		c.RDPUser = other.RDPUser
	}
	if strings.TrimSpace(other.WinRMListenAddr) != "" {
		c.WinRMListenAddr = other.WinRMListenAddr
	}
	if strings.TrimSpace(other.WinRMUser) != "" {
		c.WinRMUser = other.WinRMUser
	}
	if strings.TrimSpace(other.RoomProof) != "" {
		c.RoomProof = other.RoomProof
	}
	if len(other.Destinations) > 0 {
		c.Destinations = cloneDestinations(other.Destinations)
	}
	if strings.TrimSpace(other.SelectedDestination) != "" {
		c.SelectedDestination = other.SelectedDestination
	}
}

func (c *config) ensureDestinations() error {
	if c.RDPUser == "" && c.WinRMUser != "" {
		c.RDPUser = c.WinRMUser
	}
	current := c.relayAddresses()
	if len(c.Destinations) == 0 {
		bases, room, err := tunnel.SplitRelayRoomURLs(current)
		if err != nil {
			return err
		}
		if room == "" {
			room = defaultRoomName
		}
		c.Destinations = []destinationProfile{{Name: "Work", RelayAddrs: current, RelayBases: bases, Room: room, Proxy: firstNonEmpty(c.Proxy, "env"), RoomProof: c.RoomProof, WindowsUser: c.RDPUser, SMBAlias: homenetwork.DefaultAlias}}
		c.SelectedDestination = "Work"
		return nil
	}
	normalized := make([]destinationProfile, 0, len(c.Destinations))
	seen := map[string]bool{}
	for _, destination := range c.Destinations {
		name := strings.TrimSpace(destination.Name)
		if name == "" {
			name = "Work"
		}
		base := name
		for suffix := 2; seen[strings.ToLower(name)]; suffix++ {
			name = fmt.Sprintf("%s %d", base, suffix)
		}
		seen[strings.ToLower(name)] = true
		relays := destination.RelayAddrs
		if len(destination.RelayBases) > 0 {
			destination.Room = strings.TrimSpace(destination.Room)
			if destination.Room == "" {
				destination.Room = defaultRoomName
			}
			if err := destination.rebuildRelayAddrs(); err != nil {
				return fmt.Errorf("destination %q: %w", name, err)
			}
			relays = destination.RelayAddrs
		}
		relays, err := normalizeRelayURLs("", relays)
		if err != nil {
			return fmt.Errorf("destination %q: %w", name, err)
		}
		room := ""
		for _, relayAddr := range relays {
			currentRoom := strings.ToLower(tunnel.RelayRoomToken(relayAddr, ""))
			if room == "" {
				room = currentRoom
			} else if room != currentRoom {
				return fmt.Errorf("destination %q relay URLs must use the same room name", name)
			}
		}
		bases, splitRoom, err := tunnel.SplitRelayRoomURLs(relays)
		if err != nil {
			return fmt.Errorf("destination %q: %w", name, err)
		}
		if destination.Room == "" {
			destination.Room = splitRoom
		}
		if destination.Room == "" {
			destination.Room = defaultRoomName
		}
		destination.Proxy = firstNonEmpty(destination.Proxy, c.Proxy, "env")
		destination.RelayBases = bases
		alias := strings.TrimSpace(destination.SMBAlias)
		if alias == "" {
			alias = homenetwork.DefaultAlias
		}
		if err := homenetwork.ValidateAlias(alias); err != nil {
			return fmt.Errorf("destination %q: %w", name, err)
		}
		forwards, err := tunnel.ParseTCPForwardListeners(destination.TCPForwards)
		if err != nil {
			return fmt.Errorf("destination %q: %w", name, err)
		}
		normalized = append(normalized, destinationProfile{Name: name, RelayAddrs: relays, RelayBases: destination.RelayBases, Room: destination.Room, Proxy: destination.Proxy, RoomProof: destination.RoomProof, WindowsUser: destination.WindowsUser, PasswordlessRDP: destination.PasswordlessRDP, SMBAlias: alias, TCPForwards: tunnel.FormatTCPForwardListeners(forwards)})
	}
	selected := 0
	for i, destination := range normalized {
		if strings.EqualFold(destination.Name, c.SelectedDestination) {
			selected = i
			break
		}
	}
	normalized[selected].RelayAddrs = append([]string(nil), current...)
	if bases, room, err := tunnel.SplitRelayRoomURLs(current); err == nil && len(bases) > 0 {
		normalized[selected].RelayBases, normalized[selected].Room = bases, room
	}
	if c.RoomProof != "" && normalized[selected].RoomProof == "" {
		normalized[selected].RoomProof = c.RoomProof
	}
	if c.RDPUser != "" && normalized[selected].WindowsUser == "" {
		normalized[selected].WindowsUser = c.RDPUser
	}
	c.Destinations = normalized
	c.SelectedDestination = normalized[selected].Name
	c.RDPUser = normalized[selected].WindowsUser
	c.Proxy = normalized[selected].Proxy
	return nil
}

func (c *config) selectedProfile() *destinationProfile {
	for index := range c.Destinations {
		if strings.EqualFold(c.Destinations[index].Name, c.SelectedDestination) {
			return &c.Destinations[index]
		}
	}
	if len(c.Destinations) > 0 {
		return &c.Destinations[0]
	}
	return nil
}

func (c *config) applyDefaults() {
	if c.ListenAddr == "" {
		c.ListenAddr = defaultListenAddr
	}
	if c.RelayAddr == "" && len(c.RelayAddrs) == 0 {
		c.RelayAddrs = defaultRelayRoomURLs()
		c.RelayAddr = c.RelayAddrs[0]
	}
	if c.Proxy == "" {
		c.Proxy = "env"
	}
	if c.WinRMListenAddr == "" {
		c.WinRMListenAddr = defaultWinRMListenAddr
	}
}

func (c config) validate() error {
	relayAddrs := c.relayAddresses()
	if len(relayAddrs) == 0 {
		return fmt.Errorf("relay URL is required")
	}
	for _, relayAddr := range relayAddrs {
		if !tunnel.IsWebSocketRelay(relayAddr) {
			return fmt.Errorf("relay URL %q must start with https:// or http://", relayAddr)
		}
		if _, err := url.ParseRequestURI(relayAddr); err != nil {
			return fmt.Errorf("relay URL %q is invalid: %w", relayAddr, err)
		}
	}
	if _, _, err := net.SplitHostPort(c.WinRMListenAddr); err != nil {
		return fmt.Errorf("local WinRM address must be host:port: %w", err)
	}
	return nil
}

func run(ctx context.Context, cfg config, openMSTSC bool) error {
	listener, err := listenLocalRDP(cfg)
	if err != nil {
		return localListenError(cfg.ListenAddr, err)
	}
	defer listener.Close()
	log.Printf("client listening on %s; mstsc should target this address", listener.Addr())
	logf := func(format string, args ...any) { log.Printf(format, args...) }
	forwards := openTCPForwards(cfg, logf)
	defer closeTCPForwards(forwards, logf)
	serveTCPForwards(ctx, cfg, forwards, logf)
	if openMSTSC {
		if err := launchMSTSC(cfg); err != nil {
			log.Printf("open Remote Desktop: %v", err)
		}
	}
	return serveListener(ctx, cfg, listener, func(string) {}, func(string) {}, func(format string, args ...any) {
		log.Printf(format, args...)
	})
}

func serveListener(ctx context.Context, cfg config, listener net.Listener, started func(string), done func(string), logf func(string, ...any), routed ...func(string, string)) error {
	var localSessions tunnel.ConnGroup
	defer localSessions.Close()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		remote := conn.RemoteAddr().String()
		started(remote)
		connCtx, release := localSessions.Begin(ctx, conn)
		go func() {
			defer release()
			handleLocalConn(connCtx, cfg, conn, remote, done, logf, routed...)
		}()
	}
}

func handleLocalConn(ctx context.Context, cfg config, localConn net.Conn, remote string, done func(string), logf func(string, ...any), routed ...func(string, string)) {
	defer done(remote)
	started := time.Now()
	relayConn, route, err := dialRelay(ctx, cfg)
	if err != nil {
		logf("RDP session remote=%s relay dial failed after %s: %v", remote, time.Since(started).Round(time.Millisecond), err)
		_ = localConn.Close()
		return
	}
	logf("RDP session remote=%s connected relay=%s proxy=%s protocol=%s relay_protocol=%s local=%s relay_stream=%s dial_duration=%s", remote, route.RelayAddr, route.Proxy, route.Protocol, route.RelayProtocol, localConn.LocalAddr(), relayConn.RemoteAddr(), time.Since(started).Round(time.Millisecond))
	for _, notify := range routed {
		notify(remote, route.RelayAddr)
	}
	result := tunnel.PipeWithResult(localConn, relayConn)
	logf("RDP session remote=%s relay=%s ended duration=%s end_initiator=%s local_to_relay_bytes=%d local_to_relay_error=%v local_to_relay_half_close_error=%v relay_to_local_bytes=%d relay_to_local_error=%v relay_to_local_half_close_error=%v local_close_error=%v relay_close_error=%v", remote, route.RelayAddr, result.Duration.Round(time.Millisecond), result.EndInitiator("local_rdp", "relay"), result.AToB.Bytes, result.AToB.CopyErr, result.AToB.CloseWriteErr, result.BToA.Bytes, result.BToA.CopyErr, result.BToA.CloseWriteErr, result.ACloseErr, result.BCloseErr)
}

func serveWinRMListener(ctx context.Context, cfg config, listener net.Listener, logf func(string, ...any)) error {
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go handleLocalServiceConn(ctx, cfg, conn, tunnel.ServiceWinRM, logf)
	}
}

func handleLocalServiceConn(ctx context.Context, cfg config, localConn net.Conn, service string, logf func(string, ...any)) {
	remote := localConn.RemoteAddr().String()
	started := time.Now()
	relayConn, route, err := dialRelayService(ctx, cfg, service)
	if err != nil {
		logf("%s session remote=%s relay dial failed after %s: %v", strings.ToUpper(service), remote, time.Since(started).Round(time.Millisecond), err)
		_ = localConn.Close()
		return
	}
	logf("%s session remote=%s connected relay=%s proxy=%s protocol=%s relay_protocol=%s", strings.ToUpper(service), remote, route.RelayAddr, route.Proxy, route.Protocol, route.RelayProtocol)
	result := tunnel.PipeWithResult(localConn, relayConn)
	logf("%s session remote=%s relay=%s ended duration=%s local_to_relay_bytes=%d relay_to_local_bytes=%d local_error=%v relay_error=%v", strings.ToUpper(service), remote, route.RelayAddr, result.Duration.Round(time.Millisecond), result.AToB.Bytes, result.BToA.Bytes, result.AToB.CopyErr, result.BToA.CopyErr)
}

type relayConnectionRoute struct {
	RelayAddr     string
	Proxy         string
	Protocol      string
	RelayProtocol string
}

func dialRelay(ctx context.Context, cfg config) (net.Conn, relayConnectionRoute, error) {
	return dialRelayService(ctx, cfg, tunnel.ServiceRDP)
}

func dialRelayService(ctx context.Context, cfg config, service string) (net.Conn, relayConnectionRoute, error) {
	deadline := time.Now().Add(5 * time.Minute)
	backoff := 250 * time.Millisecond
	var errs []string
	for ctx.Err() == nil && time.Now().Before(deadline) {
		errs = errs[:0]
		for _, relayAddr := range cfg.relayAddresses() {
			attemptStarted := time.Now()
			attemptCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			headers := http.Header{}
			tunnel.AddProtocolV2Header(headers)
			// Every service, the live screen included, resumes over a new
			// transport when a proxy or relay drops the connection.
			headers.Set(tunnel.HeaderResumable, "1")
			tunnel.AddHeartbeatHeader(headers)
			if proof := cfg.roomProof(); proof != "" {
				headers.Set(tunnel.HeaderRoomProof, proof)
			}
			tunnel.AddServiceHeader(headers, service)
			ws, err := tunnel.DialMessageConnWithHeaders(attemptCtx, relayAddr, cfg.Proxy, tunnel.RoleClient, "", headers)
			ready := tunnel.SessionReadyInfo{}
			if err == nil {
				if requiresServiceEcho(service) {
					ready, err = tunnel.AwaitSessionReadyCompatibleServiceInfo(attemptCtx, ws, service)
				} else {
					ready, err = tunnel.AwaitSessionReadyCompatibleInfo(attemptCtx, ws)
				}
			}
			if err == nil {
				cancel()
				if persistErr := persistProxyCapabilitiesIfChanged(); persistErr != nil {
					log.Printf("save proxy capability: %v", persistErr)
				}
				relayProtocol := "legacy"
				if ready.ProtocolV2 {
					relayProtocol = "v2"
				}
				route := relayConnectionRoute{RelayAddr: relayAddr, Proxy: tunnel.ProxyRouteForLog(relayAddr, cfg.Proxy), Protocol: tunnel.MessageConnProtocol(ws), RelayProtocol: relayProtocol}
				log.Printf("relay attempt selected relay=%s service=%s proxy=%s protocol=%s relay_protocol=%s heartbeat=%t elapsed=%s", route.RelayAddr, service, route.Proxy, route.Protocol, route.RelayProtocol, ready.Heartbeat, time.Since(attemptStarted).Round(time.Millisecond))
				if ready.SessionID != "" {
					return tunnel.NewResumableWebSocketConn(ctx, ws, tunnel.ResumableWebSocketOptions{RelayAddr: relayAddr, AlternateRelayAddrs: cfg.relayAddresses(), Proxy: cfg.Proxy, SessionID: ready.SessionID, Side: "client", RoomProof: cfg.roomProof(), Service: service, Heartbeat: ready.Heartbeat, ResumeWindow: tunnel.SessionResumeWindow(service), Logf: log.Printf}), route, nil
				}
				return tunnel.MessageNetConn(ctx, ws), route, nil
			}
			cancel()
			tunnel.CloseMessageConn(ws)
			if persistErr := persistProxyCapabilitiesIfChanged(); persistErr != nil {
				log.Printf("save proxy capability: %v", persistErr)
			}
			elapsed := time.Since(attemptStarted).Round(time.Millisecond)
			log.Printf("relay attempt failed relay=%s service=%s elapsed=%s result=%s error=%v", relayAddr, service, elapsed, relayAttemptResult(err), err)
			errs = append(errs, fmt.Sprintf("%s after %s: %v", relayAddr, elapsed, err))
			var rejected *tunnel.SessionResultError
			if errors.As(err, &rejected) && (rejected.Result == tunnel.MessageAuthFailed || rejected.Result == tunnel.MessageServiceDisabled || rejected.Result == tunnel.MessageInvalidRequest) {
				return nil, relayConnectionRoute{}, fmt.Errorf("relay rejected non-retryable %s session: %w", service, err)
			}
			if ctx.Err() != nil {
				break
			}
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if backoff < 5*time.Second {
			backoff *= 2
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
		}
	}
	return nil, relayConnectionRoute{}, fmt.Errorf("relay retry window ended: %s", strings.Join(errs, "; "))
}

func relayAttemptResult(err error) string {
	if err == nil {
		return "selected"
	}
	var rejected *tunnel.SessionResultError
	if errors.As(err, &rejected) {
		return rejected.Result
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
		return "timeout"
	}
	return tunnel.TransportFailureResult(err)
}

func queryRelaySummary(ctx context.Context, cfg config) (relaySummary, error) {
	client := httpClient(cfg)
	defer client.CloseIdleConnections()
	return queryRelaySummaryWithClient(ctx, cfg, client)
}

func queryRelaySummaryWithClient(ctx context.Context, cfg config, client *http.Client) (relaySummary, error) {
	type result struct {
		summary relaySummary
		err     error
	}
	addresses := cfg.relayAddresses()
	results := make([]result, len(addresses))
	var checks sync.WaitGroup
	for i, addr := range addresses {
		checks.Add(1)
		go func() {
			defer checks.Done()
			results[i].summary, results[i].err = queryRelaySummaryFor(ctx, cfg.withRelayAddress(addr), client)
		}()
	}
	checks.Wait()
	var errs []string
	var combined relaySummary
	for i, result := range results {
		if result.err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", addresses[i], result.err))
			combined.RelayDetails = append(combined.RelayDetails, addresses[i]+": status unavailable")
			continue
		}
		s := result.summary
		combined.Room = s.Room
		combined.WorkOnline = combined.WorkOnline || s.WorkOnline
		combined.HomeOnline = combined.HomeOnline || s.HomeOnline
		combined.Waiting += s.Waiting
		combined.Active += s.Active
		combined.Total += s.Total
		combined.RelayDetails = append(combined.RelayDetails, fmt.Sprintf("%s: work %s, %d active streams", s.RelayAddr, onlineText(s.WorkOnline), s.Active))
		if s.CheckedAt.After(combined.CheckedAt) {
			combined.CheckedAt = s.CheckedAt
		}
	}
	if len(errs) < len(addresses) {
		return combined, nil
	}
	return relaySummary{}, fmt.Errorf("all relay status checks failed: %s", strings.Join(errs, "; "))
}

func queryRelaySummaryFor(ctx context.Context, cfg config, client *http.Client) (relaySummary, error) {
	statusURL, room, err := relayStatusURL(cfg.RelayAddr)
	if err != nil {
		return relaySummary{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, nil)
	if err != nil {
		return relaySummary{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return relaySummary{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return relaySummary{}, fmt.Errorf("relay status returned HTTP %s", resp.Status)
	}
	var snapshot relaySnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snapshot); err != nil {
		return relaySummary{}, err
	}
	return summarizeRelaySnapshot(snapshot, cfg.RelayAddr, room), nil
}

func summarizeRelaySnapshot(snapshot relaySnapshot, relayAddr, room string) relaySummary {
	summary := relaySummary{Room: room, RelayAddr: relayAddr, CheckedAt: snapshot.Time}
	for _, r := range snapshot.Rooms {
		if room != "" && r.ID != room {
			continue
		}
		summary.Waiting += r.WaitingAgents
		summary.Active += r.ActivePairs
		summary.Total += r.TotalPairs
		summary.WorkOnline = summary.WorkOnline || r.ControlConnections+r.WaitingAgents > 0
		summary.HomeOnline = summary.HomeOnline || r.HomeAgentConnected
		if summary.Room == "" {
			summary.Room = r.ID
		}
		if r.LastClientRemote != "" {
			summary.LastClient = r.LastClientRemote
		}
		if r.LastAgentRemote != "" {
			summary.LastAgent = r.LastAgentRemote
		}
		if r.HomeAgentRemote != "" {
			summary.LastHome = r.HomeAgentRemote
		}
	}
	return summary
}

func formatRelayDetails(summary relaySummary, cfg config) string {
	lines := []string{
		"Room: " + emptyAs(summary.Room, "default"),
		"Relay status: all configured relays",
		"Configured relays: " + cfg.relayURLText(),
		fmt.Sprintf("Work agent: %s (%d waiting sockets)", onlineText(summary.WorkOnline), summary.Waiting),
		fmt.Sprintf("Home app: %s", onlineText(summary.HomeOnline)),
		fmt.Sprintf("Active RDP streams: %d (%d total)", summary.Active, summary.Total),
		"Local RDP address: " + mstscTarget(cfg.ListenAddr),
	}
	lines = append(lines, summary.RelayDetails...)
	if summary.LastAgent != "" {
		lines = append(lines, "Last work agent: "+summary.LastAgent)
	}
	if summary.LastHome != "" {
		lines = append(lines, "Home app remote: "+summary.LastHome)
	}
	if summary.LastClient != "" {
		lines = append(lines, "Last home client: "+summary.LastClient)
	}
	if !summary.CheckedAt.IsZero() {
		lines = append(lines, "Checked: "+summary.CheckedAt.Local().Format("2006-01-02 15:04:05"))
	}
	return strings.Join(lines, "\r\n")
}

func httpClient(cfg config) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	tunnel.ConfigureHTTPTransport(transport, cfg.Proxy)
	transport.MaxIdleConns = 4
	transport.MaxIdleConnsPerHost = 2
	transport.MaxConnsPerHost = 4
	transport.IdleConnTimeout = 30 * time.Second
	return &http.Client{
		Timeout:   8 * time.Second,
		Transport: transport,
	}
}

func normalizeRelayURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = defaultRelayURL
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("parse relay URL: %w", err)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("relay URL must include a host")
	}
	switch parsed.Scheme {
	case "https", "http":
	case "wss":
		parsed.Scheme = "https"
	case "ws":
		parsed.Scheme = "http"
	default:
		return "", fmt.Errorf("relay URL must start with https:// or http://")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(parsed.Path, "/ws") {
		parsed.Path = strings.TrimSuffix(parsed.Path, "/ws")
	}
	if parsed.Path == "" {
		parsed.Path = "/relay"
	}
	return parsed.String(), nil
}

func normalizeRelayURLs(value string, extra []string) ([]string, error) {
	values := splitRelayURLs(value)
	for _, relayAddr := range extra {
		values = append(values, splitRelayURLs(relayAddr)...)
	}
	if len(values) == 0 {
		values = defaultRelayRoomURLs()
	}
	out := make([]string, 0, len(values))
	for _, relayAddr := range values {
		normalized, err := normalizeRelayURL(relayAddr)
		if err != nil {
			return nil, err
		}
		out = append(out, normalized)
	}
	return uniqueRelayURLs(out), nil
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
	return strings.Join(uniqueRelayURLs(values), "\n")
}

func (c *config) setRelayAddresses(values []string) {
	c.RelayAddrs = append([]string(nil), values...)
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

func (c config) relayURLText() string {
	return joinRelayURLs(c.relayAddresses())
}

func (c config) fallbackRelayAddresses() []string {
	relays := c.relayAddresses()
	if len(relays) <= 1 {
		return nil
	}
	return relays[1:]
}

func (c config) fallbackRelayText() string {
	return joinRelayURLs(c.fallbackRelayAddresses())
}

func (c config) primaryRelayAddress() string {
	if relays := c.relayAddresses(); len(relays) > 0 {
		return relays[0]
	}
	return defaultRelayURL
}

func (c config) withRelayAddress(relayAddr string) config {
	next := c
	next.RelayAddr = strings.TrimSpace(relayAddr)
	next.RelayAddrs = []string{next.RelayAddr}
	return next
}

// screenKey returns the live screen key, derived from the saved room proof.
func (c config) screenKey() string {
	return screenview.ScreenKeyFromProof(c.roomProof())
}

func (c config) roomProof() string {
	for _, destination := range c.Destinations {
		if strings.EqualFold(destination.Name, c.SelectedDestination) {
			return destination.RoomProof
		}
	}
	return c.RoomProof
}

func dialWebSocketFallback(ctx context.Context, cfg config, role string) (tunnel.MessageConn, string, error) {
	var errs []string
	for _, relayAddr := range cfg.relayAddresses() {
		headers := http.Header{}
		if proof := cfg.roomProof(); proof != "" {
			headers.Set(tunnel.HeaderRoomProof, proof)
		}
		conn, err := tunnel.DialMessageConnWithHeaders(ctx, relayAddr, cfg.Proxy, role, "", headers)
		if persistErr := persistProxyCapabilitiesIfChanged(); persistErr != nil {
			log.Printf("save proxy capability: %v", persistErr)
		}
		if err == nil {
			return conn, relayAddr, nil
		}
		errs = append(errs, fmt.Sprintf("%s: %v", relayAddr, err))
		if ctx.Err() != nil {
			break
		}
	}
	return nil, "", fmt.Errorf("all relay URLs failed: %s", strings.Join(errs, "; "))
}

func relayStatusURL(relayAddr string) (string, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(relayAddr))
	if err != nil {
		return "", "", fmt.Errorf("parse relay URL: %w", err)
	}
	if parsed.Host == "" {
		return "", "", fmt.Errorf("relay URL must include a host")
	}
	switch parsed.Scheme {
	case "wss":
		parsed.Scheme = "https"
	case "ws":
		parsed.Scheme = "http"
	}
	room := tunnel.RoomFromRelayPath(parsed.Path)
	if room == "" {
		room = strings.TrimSpace(parsed.Query().Get("room"))
	}
	parsed.Path = "/relay/status"
	q := url.Values{}
	if room != "" {
		q.Set("room", room)
	}
	parsed.RawQuery = q.Encode()
	return parsed.String(), room, nil
}

func dashboardURL(relayAddr string) string {
	normalized, err := normalizeRelayURL(relayAddr)
	if err != nil {
		return defaultRelayURL
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return normalized
	}
	if parsed.Scheme == "ws" {
		parsed.Scheme = "http"
	} else if parsed.Scheme == "wss" {
		parsed.Scheme = "https"
	}
	return parsed.String()
}

func onlineText(ok bool) string {
	if ok {
		return "online"
	}
	return "waiting"
}

func emptyAs(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func listenLocalRDP(cfg config) (net.Listener, error) {
	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err == nil {
		return listener, nil
	}
	return nil, err
}

func localListenError(listenAddr string, err error) error {
	return fmt.Errorf("listen %s: %w", listenAddr, err)
}

func launchMSTSC(cfg config) error {
	if err := activateWindowsProfileCredential(cfg); err != nil {
		log.Printf("activate saved Windows login for RDP and SMB: %v", err)
	}
	if _, err := ensureRDPDrawsWhenMinimized(); err != nil {
		log.Printf("keep Remote Desktop drawing while minimized: %v", err)
	}
	if profile, err := writeMSTSCRDPFile(cfg); err == nil {
		return exec.Command("mstsc.exe", profile).Start()
	}
	return exec.Command("mstsc.exe", "/v:"+mstscTarget(cfg.ListenAddr)).Start()
}

func writeMSTSCRDPFile(cfg config) (string, error) {
	path, err := mstscProfilePath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", fmt.Errorf("create RDP profile directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(mstscProfileContent(cfg)), 0600); err != nil {
		return "", fmt.Errorf("write RDP profile: %w", err)
	}
	return path, nil
}

func mstscProfilePath() (string, error) {
	settings, err := settingsPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(settings), "home-client.rdp"), nil
}

func mstscProfileContent(cfg config) string {
	target := sanitizeRDPValue(mstscTarget(cfg.ListenAddr))
	authenticationLevel := "2"
	credSSPSupport := "1"
	if profile := cfg.selectedProfile(); profile != nil && profile.PasswordlessRDP {
		authenticationLevel = "0"
		credSSPSupport = "0"
	}
	lines := []string{
		"screen mode id:i:2",
		"use multimon:i:0",
		"session bpp:i:32",
		"full address:s:" + target,
		"autoreconnection enabled:i:1",
		"autoreconnect max retries:i:200",
		"connection type:i:6",
		"networkautodetect:i:0",
		"bandwidthautodetect:i:0",
		"prompt for credentials:i:0",
		"promptcredentialonce:i:1",
		"authentication level:i:" + authenticationLevel,
		"enablecredsspsupport:i:" + credSSPSupport,
		"negotiate security layer:i:1",
		"redirectclipboard:i:1",
		"redirectprinters:i:0",
	}
	if user := strings.TrimSpace(cfg.RDPUser); user != "" {
		lines = append(lines, "username:s:"+sanitizeRDPValue(user))
	}
	return strings.Join(lines, "\r\n") + "\r\n"
}

func sanitizeRDPValue(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.TrimSpace(value)
}

func mstscTarget(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		host = "127.0.0.1"
		port = "3390"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]:" + port
	}
	return net.JoinHostPort(host, port)
}

func saveRDPCredentialTargets(listenAddr, user, pass string) error {
	for _, target := range rdpCredentialTargets(listenAddr) {
		if err := wincred.Delete(target, wincred.TypeDomainPassword); err != nil {
			return fmt.Errorf("remove stale RDP domain credential for %s: %w", target, err)
		}
		out, err := hiddenCommand("cmdkey.exe", "/generic:"+target, "/user:"+user, "/pass:"+pass).CombinedOutput()
		if err != nil {
			return fmt.Errorf("save RDP credentials with cmdkey for %s: %w: %s", target, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func profileCredentialTarget(cfg config) string {
	room := strings.ToLower(strings.TrimSpace(tunnel.RelayRoomToken(cfg.primaryRelayAddress(), "")))
	if room == "" {
		room = "default"
	}
	return "DeskFerry/room/" + room
}

func saveWindowsCredential(cfg config, user, pass string) error {
	if err := wincred.Write(profileCredentialTarget(cfg), wincred.TypeGeneric, user, pass); err != nil {
		return err
	}
	if err := saveRDPCredentialTargets(cfg.ListenAddr, user, pass); err != nil {
		return err
	}
	if err := saveSMBCredential(cfg, user, pass); err != nil {
		return err
	}
	return nil
}

func readWindowsCredential(cfg config) (user, pass string, err error) {
	user, pass, err = wincred.Read(profileCredentialTarget(cfg), wincred.TypeGeneric)
	if err == nil && user != "" {
		return user, pass, nil
	}
	for _, target := range rdpCredentialTargets(cfg.ListenAddr) {
		for _, credentialType := range []uint32{wincred.TypeDomainPassword, wincred.TypeGeneric} {
			user, pass, err = wincred.Read(target, credentialType)
			if err == nil && user != "" {
				return user, pass, nil
			}
		}
	}
	return "", "", errors.New("no saved Windows login for this destination")
}

func activateWindowsProfileCredential(cfg config) error {
	user, pass, err := wincred.Read(profileCredentialTarget(cfg), wincred.TypeGeneric)
	if err != nil {
		return nil
	}
	if user == "" {
		return nil
	}
	if err := saveRDPCredentialTargets(cfg.ListenAddr, user, pass); err != nil {
		return err
	}
	return saveSMBCredential(cfg, user, pass)
}

func deleteWindowsCredential(cfg config) error {
	profileErr := wincred.Delete(profileCredentialTarget(cfg), wincred.TypeGeneric)
	rdpErr := deleteRDPCredentialTargets(cfg.ListenAddr)
	smbErr := deleteSMBCredential(cfg)
	return errors.Join(profileErr, rdpErr, smbErr)
}

type homeInstallMetadata struct {
	InstallDir    string   `json:"install_dir"`
	Destination   string   `json:"destination,omitempty"`
	RelayAddrs    []string `json:"relay_addrs,omitempty"`
	Proxy         string   `json:"proxy,omitempty"`
	Alias         string   `json:"alias"`
	EnableNetwork bool     `json:"enable_network"`
}

type selectedSMBSetupRequest struct {
	InstallDir    string   `json:"install_dir"`
	Destination   string   `json:"destination,omitempty"`
	RelayAddrs    []string `json:"relay_addrs"`
	Proxy         string   `json:"proxy"`
	RoomProof     string   `json:"room_proof,omitempty"`
	Alias         string   `json:"alias"`
	EnableNetwork bool     `json:"enable_network"`
}

func requestSelectedSMBProfileSync(cfg config, force bool) (bool, error) {
	metadata, ok := readHomeInstallMetadata()
	if !ok || !metadata.EnableNetwork {
		return false, nil
	}
	profile := cfg.selectedProfile()
	if profile == nil {
		return false, errors.New("no selected destination profile")
	}
	alias := strings.TrimSpace(profile.SMBAlias)
	if err := homenetwork.ValidateAlias(alias); err != nil {
		return false, err
	}
	relays := uniqueRelayURLs(profile.RelayAddrs)
	proxy := strings.TrimSpace(cfg.Proxy)
	if !force && strings.EqualFold(metadata.Destination, profile.Name) && strings.EqualFold(metadata.Alias, alias) && strings.EqualFold(metadata.Proxy, proxy) && slicesEqualFold(metadata.RelayAddrs, relays) {
		return false, nil
	}
	if strings.TrimSpace(profile.RoomProof) == "" {
		return false, errors.New("SMB file access requires a saved room password for the selected profile")
	}
	setupPath := filepath.Join(strings.TrimSpace(metadata.InstallDir), "DeskFerry.exe")
	if _, err := os.Stat(setupPath); err != nil {
		return false, errors.New("DeskFerry component manager is not installed")
	}
	if !smbProfileSyncPending.CompareAndSwap(false, true) {
		return false, nil
	}
	launched := false
	defer func() {
		if !launched {
			smbProfileSyncPending.Store(false)
		}
	}()
	request := selectedSMBSetupRequest{
		InstallDir: metadata.InstallDir, Destination: profile.Name, RelayAddrs: relays,
		Proxy: proxy, RoomProof: profile.RoomProof, Alias: alias, EnableNetwork: true,
	}
	data, err := json.Marshal(request)
	if err != nil {
		return false, err
	}
	protected, err := winsecret.ProtectMachine(string(data))
	if err != nil {
		return false, err
	}
	file, err := os.CreateTemp("", "deskferry-home-network-*.dpapi")
	if err != nil {
		return false, err
	}
	requestPath := file.Name()
	if _, err = file.Write(protected); err == nil {
		err = file.Close()
	} else {
		_ = file.Close()
	}
	if err != nil {
		_ = os.Remove(requestPath)
		return false, err
	}
	params := "-windows-setup -elevated-network-request " + syscall.EscapeArg(requestPath) + " -no-dialog"
	if err := shellExecute("runas", setupPath, params, filepath.Dir(setupPath)); err != nil {
		_ = os.Remove(requestPath)
		return false, err
	}
	launched = true
	time.AfterFunc(30*time.Second, func() { smbProfileSyncPending.Store(false) })
	time.AfterFunc(10*time.Minute, func() { _ = os.Remove(requestPath) })
	return true, nil
}

func readHomeInstallMetadata() (homeInstallMetadata, bool) {
	base := strings.TrimSpace(os.Getenv("ProgramData"))
	if base == "" {
		base = `C:\ProgramData`
	}
	var metadata homeInstallMetadata
	data, err := os.ReadFile(filepath.Join(base, "DeskFerry", "home-install.json"))
	if err != nil || json.Unmarshal(data, &metadata) != nil {
		return metadata, false
	}
	return metadata, true
}

func slicesEqualFold(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if !strings.EqualFold(strings.TrimSpace(left[index]), strings.TrimSpace(right[index])) {
			return false
		}
	}
	return true
}

func installedSMBCredentialTarget() string {
	base := strings.TrimSpace(os.Getenv("ProgramData"))
	if base == "" {
		base = `C:\ProgramData`
	}
	data, err := os.ReadFile(filepath.Join(base, "DeskFerry", "home-install.json"))
	if err != nil {
		return ""
	}
	return smbCredentialTargetFromMetadata(data)
}

func smbCredentialTargetFromMetadata(data []byte) string {
	var metadata homeInstallMetadata
	if json.Unmarshal(data, &metadata) != nil || !metadata.EnableNetwork {
		return ""
	}
	alias := strings.TrimSpace(metadata.Alias)
	if alias == "" {
		alias = homenetwork.DefaultAlias
	}
	return alias
}

func saveSMBCredential(cfg config, user, pass string) error {
	target := selectedSMBAlias(cfg)
	if target == "" {
		return nil
	}
	if err := wincred.Write(target, wincred.TypeDomainPassword, user, pass); err != nil {
		return fmt.Errorf("save SMB credentials for %s: %w", target, err)
	}
	return nil
}

func deleteSMBCredential(cfg config) error {
	target := selectedSMBAlias(cfg)
	if target == "" {
		return nil
	}
	if err := wincred.Delete(target, wincred.TypeDomainPassword); err != nil {
		return fmt.Errorf("delete SMB credentials for %s: %w", target, err)
	}
	return nil
}

func selectedSMBAlias(cfg config) string {
	if profile := cfg.selectedProfile(); profile != nil && strings.TrimSpace(profile.SMBAlias) != "" {
		return strings.TrimSpace(profile.SMBAlias)
	}
	return installedSMBCredentialTarget()
}

func deleteRDPCredentialTargets(listenAddr string) error {
	var failures []string
	for _, target := range rdpCredentialTargets(listenAddr) {
		out, err := hiddenCommand("cmdkey.exe", "/delete:"+target).CombinedOutput()
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", target, strings.TrimSpace(string(out))))
		}
	}
	if len(failures) == len(rdpCredentialTargets(listenAddr)) {
		return fmt.Errorf("cmdkey did not remove any matching RDP credentials: %s", strings.Join(failures, "; "))
	}
	return nil
}

func rdpCredentialTargets(listenAddr string) []string {
	target := mstscTarget(listenAddr)
	targets := []string{"TERMSRV/" + target}
	if host, port, err := net.SplitHostPort(target); err == nil {
		host = strings.Trim(host, "[]")
		if host != "" && host != target {
			targets = append(targets, "TERMSRV/"+host)
		}
		if isLoopbackHost(host) {
			targets = append(targets, "TERMSRV/localhost")
			if port != "" {
				targets = append(targets, "TERMSRV/"+net.JoinHostPort("localhost", port))
			}
		}
	}
	return uniqueStrings(targets)
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func uniqueStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func shellOpen(path string) error {
	return shellExecute("open", path, "", "")
}

func hiddenCommand(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

func shellExecute(verb, file, params, dir string) error {
	verbPtr, _ := windows.UTF16PtrFromString(verb)
	filePtr, _ := windows.UTF16PtrFromString(file)
	paramsPtr, _ := windows.UTF16PtrFromString(params)
	dirPtr, _ := windows.UTF16PtrFromString(dir)
	return windows.ShellExecute(0, verbPtr, filePtr, paramsPtr, dirPtr, windows.SW_SHOWNORMAL)
}

func windowsMessageBox(title, text string, style uint32) {
	titlePtr, _ := windows.UTF16PtrFromString(title)
	textPtr, _ := windows.UTF16PtrFromString(text)
	_, _ = windows.MessageBox(0, textPtr, titlePtr, style)
}
