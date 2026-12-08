//go:build windows

package workconfigurator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"

	"deskferry/internal/buildinfo"
	"deskferry/internal/tunnel"
	"deskferry/internal/uiproxy"
	"deskferry/internal/vbcable"
	"deskferry/internal/winsecret"
	"deskferry/internal/winservice"
	"deskferry/windows/shortcut"
	"deskferry/windows/uikit"
)

const (
	serviceName           = "DeskFerryAgent"
	serviceDisplayName    = "DeskFerry Agent"
	installedAgentName    = "DeskFerry.exe"
	defaultAzureRelayBase = "https://test-officialwebsite.azurewebsites.net/relay"
	defaultOCIRelayBase   = "http://217.142.228.117/relay"
	defaultRoomName       = "workdesk"
	defaultSMBAlias       = "deskferry-work"
	workWindowWidth       = 760
	workWindowHeight      = 940
)

type app struct {
	mw              *walk.MainWindow
	installDir      *walk.LineEdit
	agentPath       *walk.LineEdit
	workEnabled     *walk.CheckBox
	roomName        *walk.LineEdit
	roomPassword    *walk.LineEdit
	clearPassword   *walk.CheckBox
	screenView      *walk.CheckBox
	screenControl   *walk.CheckBox
	remoteMic       *walk.CheckBox
	winrmEnabled    *walk.CheckBox
	smbEnabled      *walk.CheckBox
	winrmAddr       *walk.LineEdit
	smbAddr         *walk.LineEdit
	smbAlias        *walk.LineEdit
	forwardList     *walk.ListBox
	forwardPort     *walk.LineEdit
	forwardTarget   *walk.LineEdit
	forwardAdd      *walk.PushButton
	forwardUpdate   *walk.PushButton
	forwardDelete   *walk.PushButton
	forwards        []tunnel.TCPForward
	status          *walk.Label
	serviceChip     *uikit.StatusChip
	log             *walk.TextEdit
	installButton   *uikit.AccentButton
	startButton     *walk.PushButton
	stopButton      *walk.PushButton
	restartButton   *walk.PushButton
	uninstallButton *walk.PushButton
	relayURLs       []string
	activityStop    chan struct{}
}

type actionOptions struct {
	InstallDir        string
	AgentPath         string
	RelayURL          string
	Proxy             string
	RoomPassword      string
	RoomPasswordBlob  string
	ClearRoomPassword bool
	WinRMAddr         string
	SMBAddr           string
	SMBAlias          string
	ScreenView        bool
	ScreenControl     bool
	// RemoteMic installs VB-CABLE so a viewer in control can be this PC's
	// microphone; turning it off removes a copy DeskFerry installed.
	RemoteMic bool
	// TCPForwards lists "forwardPort=host:port" targets separated by
	// semicolons that Home apps may reach through this PC.
	TCPForwards string
}

type serviceInfo struct {
	Installed bool
	State     uint32
	ProcessID uint32
}

func Main() {
	if hasArg(os.Args[1:], "-ui-smoke-test") {
		if err := (&app{}).run(true); err != nil {
			os.Exit(1)
		}
		return
	}
	if hasArg(os.Args[1:], "-cli-action") || hasArg(os.Args[1:], "-cli-help") {
		if err := runCLI(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if hasElevatedAction(os.Args[1:]) {
		if !isElevated() {
			if err := relaunchCurrentArgsElevated(os.Args[1:]); err != nil {
				windowsMessageBox(appTitle(), err.Error(), windows.MB_OK|windows.MB_ICONERROR)
				os.Exit(1)
			}
			return
		}
		runElevatedAction(os.Args[1:])
		return
	}
	if err := (&app{}).run(false); err != nil {
		windowsMessageBox(appTitle(), err.Error(), windows.MB_OK|windows.MB_ICONERROR)
		os.Exit(1)
	}
}

func (a *app) run(smokeTest bool) error {
	installedOpts, installed := installedServiceOptions()
	relayBases, _, _ := tunnel.SplitRelayRoomURLs(splitRelayURLs(installedOpts.RelayURL))
	if len(relayBases) == 0 {
		relayBases = []string{defaultAzureRelayBase, defaultOCIRelayBase}
	}
	a.relayURLs = uniqueRelayURLs(relayBases)
	a.forwards, _ = tunnel.ParseTCPForwards(installedOpts.TCPForwards)

	window := MainWindow{
		AssignTo:   &a.mw,
		Title:      appTitle(),
		Icon:       uikit.AppIcon(),
		Font:       uikit.BodyFont(),
		Background: uikit.WindowBackground(),
		MinSize:    Size{Width: 740, Height: 600},
		Size:       Size{Width: workWindowWidth, Height: workWindowHeight},
		Layout:     VBox{Margins: Margins{Left: uikit.Space20, Top: uikit.Space12, Right: uikit.Space20, Bottom: uikit.Space16}, Spacing: uikit.Space12},
		Visible:    false,
		Children: []Widget{
			uikit.Header("Work services", "Let a Home PC reach this computer · version "+buildinfo.Version,
				uikit.Chip{AssignTo: &a.serviceChip, Text: "Checking", Alignment: AlignHFarVCenter},
			),
			uikit.Card{
				Title:       "Allow access to this PC",
				Description: "Optional; leave off on a Home-only PC. Uses the proxy saved in the main DeskFerry window.",
				Layout:      Grid{Columns: 2, MarginsZero: true, Spacing: uikit.FieldGap},
				Children: []Widget{
					CheckBox{AssignTo: &a.workEnabled, Text: "Install Work services on this PC", Checked: installed, ColumnSpan: 2, OnCheckedChanged: a.refreshStatus},
					uikit.FieldLabel("Room name"),
					LineEdit{AssignTo: &a.roomName, Text: firstNonEmpty(roomFromRelayURLs(installedOpts.RelayURL), defaultRoomName), CueBanner: defaultRoomName},
					uikit.FieldLabel("Room password"),
					LineEdit{AssignTo: &a.roomPassword, PasswordMode: true, CueBanner: "blank keeps the current password"},
					Label{},
					CheckBox{AssignTo: &a.clearPassword, Text: "Clear room password (also disables WinRM, SMB, TCP forwards, and screen viewing)"},
					uikit.FieldLabel("Screen viewing"),
					CheckBox{AssignTo: &a.screenView, Text: "Allow authenticated live screen viewing", Checked: installedOpts.ScreenView, OnCheckedChanged: a.updateCapabilityControls},
					Label{},
					CheckBox{AssignTo: &a.screenControl, Text: "Allow remote control: viewers and AI agents may use the mouse and keyboard (a banner shows on this PC)", Checked: installedOpts.ScreenControl, OnCheckedChanged: a.updateCapabilityControls},
					Label{},
					CheckBox{AssignTo: &a.remoteMic, Text: "Remote microphone: install VB-CABLE so a viewer in control can speak through this PC's \"CABLE Output\" microphone. " + vbcable.Attribution, Checked: vbcable.Installed()},
					CheckBox{AssignTo: &a.winrmEnabled, Text: "WinRM", Checked: installedOpts.WinRMAddr != "", OnCheckedChanged: a.updateCapabilityControls, MinSize: Size{Width: uikit.LabelColumnWidth}},
					LineEdit{AssignTo: &a.winrmAddr, Text: firstNonEmpty(installedOpts.WinRMAddr, "127.0.0.1:5985"), CueBanner: "local Windows WinRM listener"},
					CheckBox{AssignTo: &a.smbEnabled, Text: "SMB", Checked: installedOpts.SMBAddr != "", OnCheckedChanged: a.updateCapabilityControls, MinSize: Size{Width: uikit.LabelColumnWidth}},
					LineEdit{AssignTo: &a.smbAddr, Text: firstNonEmpty(installedOpts.SMBAddr, "127.0.0.1:445"), CueBanner: "local Windows SMB listener"},
					uikit.FieldLabel("SMB server alias"),
					LineEdit{AssignTo: &a.smbAlias, Text: firstNonEmpty(installedOpts.SMBAlias, defaultSMBAlias), CueBanner: defaultSMBAlias},
				},
			},
			uikit.Card{
				Title:       "TCP forwards",
				Description: "Hosts a Home app may reach through this PC. Each Home app listens on its own loopback port and names the forward port. Requires a room password.",
				Layout:      Grid{Columns: 2, MarginsZero: true, Spacing: uikit.FieldGap},
				Children: []Widget{
					Label{Text: "Forwards", Font: uikit.LabelFont(), TextColor: uikit.ColorTextSecondary, Alignment: AlignHNearVNear, MinSize: Size{Width: uikit.LabelColumnWidth}, MaxSize: Size{Width: uikit.LabelColumnWidth}},
					ListBox{AssignTo: &a.forwardList, Model: tcpForwardRows(a.forwards), MinSize: Size{Height: 60}, OnCurrentIndexChanged: a.forwardSelectionChanged},
					uikit.FieldLabel("Forward port"),
					LineEdit{AssignTo: &a.forwardPort, CueBanner: "number Home apps request, such as 5432", OnTextChanged: a.updateForwardButtons},
					uikit.FieldLabel("Target"),
					LineEdit{AssignTo: &a.forwardTarget, CueBanner: "host:port reachable from this PC, such as db01:5432", OnTextChanged: a.updateForwardButtons},
					Label{},
					Composite{
						Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
						Children: []Widget{
							uikit.Button(&a.forwardAdd, "Add", a.addForward),
							uikit.Button(&a.forwardUpdate, "Update", a.updateForward),
							uikit.Button(&a.forwardDelete, "Delete", a.deleteForward),
							HSpacer{},
						},
					},
				},
			},
			uikit.Card{
				Title: "Work service",
				TitleTrailing: []Widget{
					Label{AssignTo: &a.status, Text: "Checking the service...", TextColor: uikit.ColorTextSecondary, EllipsisMode: EllipsisEnd, StretchFactor: 1},
					uikit.Button(nil, "Self-test", a.runSelfTest),
					uikit.Button(nil, "Open folder", a.openInstallFolder),
					uikit.Button(nil, "Refresh", a.refreshStatus),
				},
				Children: []Widget{
					Composite{
						Layout: HBox{MarginsZero: true, Spacing: uikit.Space8},
						Children: []Widget{
							uikit.PrimaryButton{AssignTo: &a.installButton, Text: "Install", OnClicked: func() { a.runAction("install") }},
							uikit.Button(&a.startButton, "Start", func() { a.runAction("start") }),
							uikit.Button(&a.stopButton, "Stop", func() { a.runAction("stop") }),
							uikit.Button(&a.restartButton, "Restart", func() { a.runAction("restart") }),
							uikit.Button(&a.uninstallButton, "Remove", func() { a.runAction("uninstall") }),
							HSpacer{},
						},
					},
				},
			},
			uikit.Card{
				Title:         "Activity",
				StretchFactor: 1,
				Children: []Widget{
					TextEdit{AssignTo: &a.log, ReadOnly: true, VScroll: true, Font: uikit.MonoFont(), Background: SolidColorBrush{Color: uikit.ColorSurfaceSubtle}, MinSize: Size{Height: 40}, StretchFactor: 1},
				},
			},
		},
	}
	if err := window.Create(); err != nil {
		return err
	}
	a.mw.SetPersistent(false)
	// walk applies the declarative Size before the first layout pass; apply
	// the preferred size again once the layout minimum is known.
	uikit.ResizeWindow(a.mw, workWindowWidth, workWindowHeight)
	a.mw.ToolBar().SetVisible(false)
	a.mw.StatusBar().SetVisible(false)
	a.mw.Closing().Attach(func(_ *bool, _ walk.CloseReason) {
		a.stopWorkActivityFollower()
	})
	a.updateCapabilityControls()
	a.updateForwardButtons()
	if smokeTest {
		time.AfterFunc(250*time.Millisecond, func() {
			a.mw.Synchronize(func() {
				_ = a.mw.Close()
			})
		})
		a.mw.Run()
		return nil
	}
	a.refreshStatus()
	a.appendLog("Ready.")
	a.startWorkActivityFollower()
	a.mw.Show()
	a.mw.Run()
	a.stopWorkActivityFollower()
	return nil
}

func appTitle() string {
	return "DeskFerry Work Services " + buildinfo.Version
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func roomFromRelayURLs(value string) string {
	urls := splitRelayURLs(value)
	if len(urls) == 0 {
		return ""
	}
	return tunnel.RelayRoomToken(urls[0], "")
}

func installedServiceOptions() (actionOptions, bool) {
	commandLine, installed, err := winservice.CommandLine(serviceName)
	if err != nil || !installed {
		return actionOptions{}, false
	}
	opts := actionOptions{
		InstallDir:    defaultInstallDir(),
		AgentPath:     defaultAgentPath(),
		RelayURL:      serviceCommandLineOption(commandLine, "-relay-url"),
		Proxy:         firstNonEmpty(serviceCommandLineOption(commandLine, "-proxy"), "env"),
		WinRMAddr:     serviceCommandLineOption(commandLine, "-winrm"),
		SMBAddr:       serviceCommandLineOption(commandLine, "-smb"),
		ScreenView:    serviceCommandLineHasFlag(commandLine, "-screen-view"),
		ScreenControl: serviceCommandLineHasFlag(commandLine, "-screen-control"),
		SMBAlias:      defaultSMBAlias,
		// The service stores all forwards in one -tcp-forward value.
		TCPForwards: serviceCommandLineOption(commandLine, "-tcp-forward"),
	}
	if args := serviceCommandLineArgs(commandLine); len(args) > 0 {
		if dir := filepath.Dir(args[0]); dir != "." {
			if data, readErr := os.ReadFile(filepath.Join(dir, "smb-alias.txt")); readErr == nil && strings.TrimSpace(string(data)) != "" {
				opts.SMBAlias = strings.TrimSpace(string(data))
			}
		}
	}
	return opts, true
}

func serviceCommandLineHasFlag(commandLine, option string) bool {
	for _, arg := range serviceCommandLineArgs(commandLine) {
		if strings.EqualFold(arg, option) {
			return true
		}
	}
	return false
}

func (a *app) browseInstallDir() {
	dlg := new(walk.FileDialog)
	dlg.Title = "Select install directory"
	dlg.InitialDirPath = a.installDir.Text()
	if ok, err := dlg.ShowBrowseFolder(a.mw); err != nil {
		a.showError(err)
	} else if ok {
		a.installDir.SetText(dlg.FilePath)
	}
}

func (a *app) browseAgentPath() {
	dlg := new(walk.FileDialog)
	dlg.Title = "Select agent.exe"
	dlg.FilePath = a.agentPath.Text()
	dlg.Filter = "Executable files (*.exe)|*.exe|All files (*.*)|*.*"
	if ok, err := dlg.ShowOpen(a.mw); err != nil {
		a.showError(err)
	} else if ok {
		a.agentPath.SetText(dlg.FilePath)
	}
}

func (a *app) relayURLListValues() []string {
	return append([]string(nil), a.relayURLs...)
}

func (a *app) updateCapabilityControls() {
	winrmEnabled := a.winrmEnabled != nil && a.winrmEnabled.Checked()
	smbEnabled := a.smbEnabled != nil && a.smbEnabled.Checked()
	if a.winrmAddr != nil {
		a.winrmAddr.SetEnabled(winrmEnabled)
	}
	if a.smbAddr != nil {
		a.smbAddr.SetEnabled(smbEnabled)
	}
	if a.smbAlias != nil {
		a.smbAlias.SetEnabled(smbEnabled)
	}
	if a.remoteMic != nil && a.screenControl != nil && a.screenView != nil {
		a.remoteMic.SetEnabled(a.screenView.Checked() && a.screenControl.Checked())
	}
	if a.screenControl != nil && a.screenView != nil {
		a.screenControl.SetEnabled(a.screenView.Checked())
	}
}

func (a *app) runAction(action string) {
	opts := a.options()
	if action == "install" {
		if err := validateInstallInputs(opts); err != nil {
			a.showError(err)
			return
		}
	}
	go func() {
		if !isElevated() {
			if err := relaunchElevatedAction(action, opts, false); err != nil {
				a.appendLog("Elevation failed: %v", err)
				return
			}
			a.appendLog("Elevation requested for %s.", action)
			return
		}
		message, err := performAction(action, opts)
		if err != nil {
			a.appendLog("%s failed: %v", action, err)
		} else {
			a.appendLog("%s", message)
		}
		a.refreshStatus()
	}()
}

func (a *app) runSelfTest() {
	opts := a.options()
	installedExePath := installedPath(opts.InstallDir)
	exePath := installedExePath
	usingInstalledExe := fileExists(installedExePath)
	if !usingInstalledExe {
		exePath = opts.AgentPath
	}
	if exePath == "" || opts.RelayURL == "" {
		a.showError(errors.New("select an agent executable and enter at least one relay URL"))
		return
	}
	go func() {
		a.appendLog("Running self-test with relay URL(s): %s", strings.Join(splitRelayURLs(opts.RelayURL), ", "))
		a.appendLog("Agent executable: %s", exePath)
		if usingInstalledExe && !sameFileOrContent(installedExePath, opts.AgentPath) {
			a.appendLog("Installed agent.exe differs from the selected agent executable. Click Install / Update to copy the selected executable before testing it.")
		}
		args := []string{"-self-test", "-relay-url", opts.RelayURL}
		if opts.Proxy != "" {
			args = append(args, "-proxy", opts.Proxy)
		}
		passwordFile := filepath.Join(opts.InstallDir, "room-password.dpapi")
		if fileExists(passwordFile) {
			args = append(args, "-room-password-file", passwordFile)
		}
		if opts.WinRMAddr != "" {
			args = append(args, "-winrm", opts.WinRMAddr)
		}
		if opts.SMBAddr != "" {
			args = append(args, "-smb", opts.SMBAddr)
		}
		if opts.ScreenView {
			args = append(args, "-screen-view")
			if opts.ScreenControl {
				args = append(args, "-screen-control")
			}
		}
		if opts.TCPForwards != "" {
			args = append(args, "-tcp-forward", opts.TCPForwards)
		}
		cmd := exec.Command(exePath, args...)
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		err := cmd.Run()
		text := strings.TrimSpace(output.String())
		if text != "" {
			a.appendLog("%s", text)
		}
		if err != nil {
			a.appendLog("Self-test failed: %v", err)
			return
		}
		a.appendLog("Self-test OK.")
	}()
}

func fileExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func sameFileOrContent(left, right string) bool {
	if sameFileOrPath(left, right) {
		return true
	}
	leftInfo, leftErr := os.Stat(strings.TrimSpace(left))
	rightInfo, rightErr := os.Stat(strings.TrimSpace(right))
	if leftErr != nil || rightErr != nil || leftInfo.Size() != rightInfo.Size() {
		return false
	}
	leftHash, leftErr := fileHash(left)
	rightHash, rightErr := fileHash(right)
	return leftErr == nil && rightErr == nil && leftHash == rightHash
}

func sameFileOrPath(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	if leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo) {
		return true
	}
	leftAbs, leftErr := filepath.Abs(left)
	rightAbs, rightErr := filepath.Abs(right)
	if leftErr != nil || rightErr != nil {
		return strings.EqualFold(left, right)
	}
	return strings.EqualFold(filepath.Clean(leftAbs), filepath.Clean(rightAbs))
}

func fileHash(path string) ([sha256.Size]byte, error) {
	file, err := os.Open(strings.TrimSpace(path))
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return [sha256.Size]byte{}, err
	}
	var sum [sha256.Size]byte
	copy(sum[:], hash.Sum(nil))
	return sum, nil
}

func (a *app) openInstallFolder() {
	dir := strings.TrimSpace(a.installDir.Text())
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0755)
	if err := shellOpen(dir); err != nil {
		a.showError(err)
	}
}

func (a *app) refreshStatus() {
	info, err := queryServiceInfo()
	text, chip := serviceStatusTexts(info, err)
	if a.status != nil {
		needsMigration := installedServiceNeedsMigration()
		a.mw.Synchronize(func() {
			a.status.SetText(text)
			if a.serviceChip != nil {
				_ = a.serviceChip.SetText(chip)
			}
			installed := err == nil && info.Installed
			running := installed && info.State == uint32(svc.Running)
			enabled := a.workEnabled == nil || a.workEnabled.Checked()
			if a.installButton != nil {
				label := "Install"
				if installed {
					label = "Apply configuration"
					if needsMigration {
						label = "Migrate / Update"
					}
				}
				a.installButton.SetText(label)
				a.installButton.SetVisible(enabled)
			}
			if a.startButton != nil {
				a.startButton.SetVisible(installed && !running)
			}
			if a.stopButton != nil {
				a.stopButton.SetVisible(running)
			}
			if a.restartButton != nil {
				a.restartButton.SetVisible(running)
			}
			if a.uninstallButton != nil {
				a.uninstallButton.SetVisible(installed)
			}
		})
	}
}

func installedServiceNeedsMigration() bool {
	commandLine, installed, err := winservice.CommandLine(serviceName)
	if err != nil || !installed {
		return false
	}
	args := serviceCommandLineArgs(commandLine)
	if len(args) == 0 {
		return true
	}
	return !strings.EqualFold(filepath.Base(args[0]), installedAgentName) || !strings.EqualFold(filepath.Dir(args[0]), defaultInstallDir())
}

func (a *app) options() actionOptions {
	installDir := defaultInstallDir()
	if a.installDir != nil {
		installDir = strings.TrimSpace(a.installDir.Text())
	}
	agentPath := defaultAgentPath()
	if a.agentPath != nil {
		agentPath = strings.TrimSpace(a.agentPath.Text())
	}
	winrmAddr := ""
	if a.winrmEnabled != nil && a.winrmEnabled.Checked() {
		winrmAddr = strings.TrimSpace(a.winrmAddr.Text())
	}
	smbAddr := ""
	if a.smbEnabled != nil && a.smbEnabled.Checked() {
		smbAddr = strings.TrimSpace(a.smbAddr.Text())
	}
	return actionOptions{
		InstallDir:        installDir,
		AgentPath:         agentPath,
		RelayURL:          joinRelayURLs(composeRelayRoomURLs(a.relayURLListValues(), strings.TrimSpace(a.roomName.Text()))),
		Proxy:             uiproxy.Current("env"),
		RoomPassword:      a.roomPassword.Text(),
		ClearRoomPassword: a.clearPassword.Checked(),
		WinRMAddr:         winrmAddr,
		SMBAddr:           smbAddr,
		SMBAlias:          strings.TrimSpace(a.smbAlias.Text()),
		ScreenView:        a.screenView.Checked(),
		ScreenControl:     a.screenView.Checked() && a.screenControl.Checked(),
		RemoteMic:         a.screenView.Checked() && a.screenControl.Checked() && a.remoteMic != nil && a.remoteMic.Checked(),
		TCPForwards:       tunnel.FormatTCPForwards(a.forwards),
	}
}

func tcpForwardRows(forwards []tunnel.TCPForward) []string {
	rows := make([]string, 0, len(forwards))
	for _, forward := range forwards {
		rows = append(rows, fmt.Sprintf("%d  →  %s", forward.ForwardPort, forward.Target))
	}
	return rows
}

func (a *app) setForwards(forwards []tunnel.TCPForward, selectIndex int) {
	a.forwards = forwards
	if a.forwardList != nil {
		_ = a.forwardList.SetModel(tcpForwardRows(forwards))
		_ = a.forwardList.SetCurrentIndex(selectIndex)
	}
	a.updateForwardButtons()
}

func (a *app) forwardSelectionChanged() {
	index := a.forwardList.CurrentIndex()
	if index >= 0 && index < len(a.forwards) {
		a.forwardPort.SetText(fmt.Sprint(a.forwards[index].ForwardPort))
		a.forwardTarget.SetText(a.forwards[index].Target)
	}
	a.updateForwardButtons()
}

func (a *app) updateForwardButtons() {
	if a.forwardAdd == nil || a.forwardList == nil || a.forwardPort == nil || a.forwardTarget == nil {
		return
	}
	filled := strings.TrimSpace(a.forwardPort.Text()) != "" && strings.TrimSpace(a.forwardTarget.Text()) != ""
	selected := a.forwardList.CurrentIndex() >= 0 && a.forwardList.CurrentIndex() < len(a.forwards)
	a.forwardAdd.SetEnabled(filled)
	if a.forwardUpdate != nil {
		a.forwardUpdate.SetEnabled(filled && selected)
	}
	if a.forwardDelete != nil {
		a.forwardDelete.SetEnabled(selected)
	}
}

// forwardFromEditor validates the editor fields; ignored is the row being
// replaced, or -1.
func (a *app) forwardFromEditor(ignored int) (tunnel.TCPForward, error) {
	forward, err := tunnel.ParseTCPForward(strings.TrimSpace(a.forwardPort.Text()) + "=" + strings.TrimSpace(a.forwardTarget.Text()))
	if err != nil {
		return forward, err
	}
	for i, existing := range a.forwards {
		if i != ignored && existing.ForwardPort == forward.ForwardPort {
			return forward, fmt.Errorf("forward port %d is already listed", forward.ForwardPort)
		}
	}
	return forward, nil
}

func (a *app) addForward() {
	forward, err := a.forwardFromEditor(-1)
	if err != nil {
		a.showError(err)
		return
	}
	next := append(append([]tunnel.TCPForward(nil), a.forwards...), forward)
	a.setForwards(next, len(next)-1)
}

func (a *app) updateForward() {
	index := a.forwardList.CurrentIndex()
	if index < 0 || index >= len(a.forwards) {
		return
	}
	forward, err := a.forwardFromEditor(index)
	if err != nil {
		a.showError(err)
		return
	}
	next := append([]tunnel.TCPForward(nil), a.forwards...)
	next[index] = forward
	a.setForwards(next, index)
}

func (a *app) deleteForward() {
	index := a.forwardList.CurrentIndex()
	if index < 0 || index >= len(a.forwards) {
		return
	}
	next := append(append([]tunnel.TCPForward(nil), a.forwards[:index]...), a.forwards[index+1:]...)
	a.setForwards(next, min(index, len(next)-1))
	a.forwardPort.SetText("")
	a.forwardTarget.SetText("")
}

func composeRelayRoomURLs(bases []string, room string) []string {
	var out []string
	for _, base := range bases {
		if value, err := tunnel.RelayRoomURL(base, room); err == nil {
			out = append(out, value)
		}
	}
	return out
}

func (a *app) appendLog(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if a.log == nil {
		return
	}
	a.mw.Synchronize(func() {
		a.log.AppendText(time.Now().Format("15:04:05") + "  " + line + "\r\n")
	})
}

func (a *app) showError(err error) {
	if err == nil {
		return
	}
	walk.MsgBox(a.mw, appTitle(), err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
}

func hasElevatedAction(args []string) bool {
	return hasArg(args, "-elevated-action")
}

func hasArg(args []string, name string) bool {
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, name+"=") {
			return true
		}
	}
	return false
}

func runElevatedAction(args []string) {
	fs := flag.NewFlagSet("elevated-action", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	action := fs.String("elevated-action", "", "service action")
	installDir := fs.String("install-dir", "", "install directory")
	agentPath := fs.String("agent", "", "agent executable")
	relayURL := fs.String("relay-url", "", "relay URL")
	proxy := fs.String("proxy", "", "relay proxy")
	roomPasswordBlob := fs.String("room-password-blob", "", "DPAPI room password blob")
	clearRoomPassword := fs.Bool("clear-room-password", false, "clear room password")
	winrmAddr := fs.String("winrm", "", "WinRM target")
	smbAddr := fs.String("smb", "", "SMB target")
	smbAlias := fs.String("smb-alias", defaultSMBAlias, "SMB server alias")
	screenView := fs.Bool("screen-view", false, "allow authenticated screen viewing")
	screenControl := fs.Bool("screen-control", false, "allow remote mouse and keyboard control in live screen sessions")
	remoteMic := fs.Bool("remote-mic", false, "install VB-CABLE for a remote microphone")
	tcpForwards := fs.String("tcp-forward", "", "TCP forwards")
	noDialog := fs.Bool("no-dialog", false, "write the result to the console instead of displaying a dialog")
	resultFile := fs.String("result-file", "", "also write the result as JSON to this file, for a caller waiting on the elevated process")
	if err := fs.Parse(args); err != nil {
		reportElevatedResult(*noDialog, "", err)
		os.Exit(2)
	}
	message, err := performAction(*action, actionOptions{
		InstallDir:        *installDir,
		AgentPath:         *agentPath,
		RelayURL:          *relayURL,
		Proxy:             *proxy,
		RoomPasswordBlob:  *roomPasswordBlob,
		ClearRoomPassword: *clearRoomPassword,
		WinRMAddr:         *winrmAddr,
		SMBAddr:           *smbAddr,
		SMBAlias:          *smbAlias,
		ScreenView:        *screenView,
		ScreenControl:     *screenView && *screenControl,
		RemoteMic:         *screenView && *screenControl && *remoteMic,
		TCPForwards:       *tcpForwards,
	})
	writeElevatedResultFile(*resultFile, message, err)
	if err != nil {
		reportElevatedResult(*noDialog, "", err)
		os.Exit(1)
	}
	reportElevatedResult(*noDialog, message, nil)
}

func reportElevatedResult(noDialog bool, message string, err error) {
	if noDialog {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		} else {
			fmt.Fprintln(os.Stdout, message)
		}
		return
	}
	if err != nil {
		windowsMessageBox(appTitle(), err.Error(), windows.MB_OK|windows.MB_ICONERROR)
		return
	}
	windowsMessageBox(appTitle(), message, windows.MB_OK|windows.MB_ICONINFORMATION)
}

type relayURLFlags []string

func (values *relayURLFlags) String() string {
	return joinRelayURLs(*values)
}

func (values *relayURLFlags) Set(value string) error {
	urls := splitRelayURLs(value)
	if len(urls) == 0 {
		return errors.New("relay URL cannot be empty")
	}
	*values = append(*values, urls...)
	return nil
}

// tcpForwardFlags collects repeatable -tcp-forward values.
type tcpForwardFlags []string

func (values *tcpForwardFlags) String() string {
	return strings.Join(*values, ";")
}

func (values *tcpForwardFlags) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("TCP forward cannot be empty")
	}
	*values = append(*values, value)
	return nil
}

func parseCLIArgs(args []string, stdin io.Reader) (string, actionOptions, error) {
	var opts actionOptions
	var tcpForwards tcpForwardFlags
	var relayURLs relayURLFlags
	var relayBases relayURLFlags
	fs := flag.NewFlagSet("DeskFerry Work Services", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	action := fs.String("cli-action", "", "install, start, stop, restart, uninstall, or status")
	fs.StringVar(&opts.InstallDir, "install-dir", defaultInstallDir(), "agent installation directory")
	fs.StringVar(&opts.AgentPath, "agent", defaultAgentPath(), "work agent executable")
	fs.Var(&relayURLs, "relay-url", "relay room URL; repeat to configure multiple relays in priority order")
	fs.Var(&relayBases, "relay-base-url", "relay service base URL; repeat to configure multiple relays")
	room := fs.String("room", defaultRoomName, "room name appended to each relay service base URL")
	fs.StringVar(&opts.Proxy, "proxy", "env", "env, direct, or an HTTP(S) proxy URL")
	passwordStdin := fs.Bool("room-password-stdin", false, "read the room password from standard input")
	fs.StringVar(&opts.RoomPasswordBlob, "room-password-blob", "", "machine-scope DPAPI password blob to consume")
	fs.BoolVar(&opts.ClearRoomPassword, "clear-room-password", false, "remove the stored room password")
	fs.StringVar(&opts.WinRMAddr, "winrm", "", "WinRM target in host:port form")
	fs.StringVar(&opts.SMBAddr, "smb", "", "SMB target in host:port form")
	fs.StringVar(&opts.SMBAlias, "smb-alias", defaultSMBAlias, "SMB server alias")
	fs.BoolVar(&opts.ScreenView, "screen-view", false, "allow authenticated screen viewing")
	fs.BoolVar(&opts.ScreenControl, "screen-control", false, "allow remote mouse and keyboard control in live screen sessions")
	fs.Var(&tcpForwards, "tcp-forward", "TCP forward forwardPort=host:port; repeat for more forwards")
	if err := fs.Parse(args); err != nil {
		return "", opts, err
	}
	opts.TCPForwards = tcpForwards.String()
	if fs.NArg() != 0 {
		return "", opts, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if *action == "" {
		return "", opts, errors.New("-cli-action is required")
	}
	switch *action {
	case "install", "start", "stop", "restart", "uninstall", "status":
	default:
		return "", opts, fmt.Errorf("unknown CLI action %q", *action)
	}
	if *action != "install" {
		installOnly := map[string]bool{
			"agent": true, "relay-url": true, "relay-base-url": true, "room": true, "proxy": true, "room-password-stdin": true,
			"room-password-blob": true, "clear-room-password": true,
			"winrm": true, "smb": true, "smb-alias": true, "screen-view": true, "screen-control": true, "tcp-forward": true,
		}
		if *action != "uninstall" {
			installOnly["install-dir"] = true
		}
		var invalid string
		fs.Visit(func(option *flag.Flag) {
			if invalid == "" && installOnly[option.Name] {
				invalid = option.Name
			}
		})
		if invalid != "" {
			return "", opts, fmt.Errorf("-%s is only valid with -cli-action install", invalid)
		}
	}
	if *passwordStdin && opts.RoomPasswordBlob != "" {
		return "", opts, errors.New("-room-password-stdin and -room-password-blob cannot be used together")
	}
	if opts.ClearRoomPassword && (*passwordStdin || opts.RoomPasswordBlob != "") {
		return "", opts, errors.New("-clear-room-password cannot be combined with a password input")
	}
	if *passwordStdin {
		value, err := io.ReadAll(stdin)
		if err != nil {
			return "", opts, fmt.Errorf("read room password: %w", err)
		}
		password := string(value)
		for strings.HasPrefix(password, "\uFEFF") {
			password = strings.TrimPrefix(password, "\uFEFF")
		}
		opts.RoomPassword = strings.TrimSuffix(strings.TrimSuffix(password, "\n"), "\r")
		if opts.RoomPassword == "" {
			return "", opts, errors.New("room password from standard input is empty")
		}
	}
	if len(relayBases) > 0 {
		if len(relayURLs) > 0 {
			return "", opts, errors.New("use either -relay-url or -relay-base-url, not both")
		}
		var composed []string
		for _, base := range relayBases {
			value, err := tunnel.RelayRoomURL(base, *room)
			if err != nil {
				return "", opts, err
			}
			composed = append(composed, value)
		}
		opts.RelayURL = joinRelayURLs(composed)
	} else {
		opts.RelayURL = joinRelayURLs(relayURLs)
	}
	if *action == "install" {
		if err := validateInstallInputs(opts); err != nil {
			return "", opts, err
		}
	}
	return *action, opts, nil
}

func runCLI(args []string, stdin io.Reader, stdout io.Writer) error {
	if hasArg(args, "-cli-help") {
		printCLIUsage(stdout)
		return nil
	}
	action, opts, err := parseCLIArgs(args, stdin)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCLIUsage(stdout)
			return nil
		}
		return err
	}
	if action == "status" {
		info, err := queryServiceInfo()
		if err != nil {
			return err
		}
		if !info.Installed {
			fmt.Fprintln(stdout, "DeskFerry Agent is not installed.")
			return nil
		}
		fmt.Fprintf(stdout, "DeskFerry Agent is installed: state=%s pid=%d\n", serviceStateText(info.State), info.ProcessID)
		return nil
	}
	if !isElevated() {
		if err := relaunchElevatedAction(action, opts, true); err != nil {
			return fmt.Errorf("request elevation: %w", err)
		}
		fmt.Fprintf(stdout, "Elevation requested for %s.\n", action)
		return nil
	}
	message, err := performAction(action, opts)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, message)
	return nil
}

func printCLIUsage(output io.Writer) {
	fmt.Fprintln(output, "Usage: DeskFerry.exe -work-configurator -cli-action ACTION [options]")
	fmt.Fprintln(output, "Actions: install, start, stop, restart, uninstall, status")
	fmt.Fprintln(output, "Install options:")
	fmt.Fprintln(output, "  -install-dir PATH          Agent installation directory")
	fmt.Fprintln(output, "  -agent PATH                Work agent executable")
	fmt.Fprintln(output, "  -relay-base-url URL       Relay service base URL; repeat for multiple relays")
	fmt.Fprintln(output, "  -room NAME                Room name appended to every relay service base URL")
	fmt.Fprintln(output, "  -relay-url URL             Relay room URL; repeat for multiple relays")
	fmt.Fprintln(output, "  -proxy VALUE               env, direct, or an HTTP(S) proxy URL")
	fmt.Fprintln(output, "  -room-password-stdin       Read a new room password from standard input")
	fmt.Fprintln(output, "  -room-password-blob PATH   Consume a machine-scope DPAPI password blob")
	fmt.Fprintln(output, "  -clear-room-password       Remove the stored room password")
	fmt.Fprintln(output, "  -winrm HOST:PORT           WinRM target")
	fmt.Fprintln(output, "  -smb HOST:PORT             SMB target")
	fmt.Fprintln(output, "  -smb-alias NAME            SMB server alias (default deskferry-work)")
	fmt.Fprintln(output, "  -screen-view               Allow authenticated live screen viewing")
	fmt.Fprintln(output, "  -screen-control            Also allow remote mouse and keyboard control (requires -screen-view)")
	fmt.Fprintln(output, "  -tcp-forward PORT=HOST:PORT  Let Home apps reach HOST:PORT as forward PORT; repeat for more")
	fmt.Fprintln(output, "Omitting all password flags preserves the installed credential.")
}

func performAction(action string, opts actionOptions) (string, error) {
	switch action {
	case "install":
		message, err := installOrUpdate(opts)
		if err != nil {
			return message, err
		}
		return message + applyRemoteMic(opts), nil
	case "start":
		return startService()
	case "stop":
		return stopService()
	case "restart":
		if _, err := stopService(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return "", err
		}
		return startService()
	case "uninstall":
		return uninstallService(opts.InstallDir)
	default:
		return "", fmt.Errorf("unknown action %q", action)
	}
}

func installOrUpdate(opts actionOptions) (string, error) {
	if err := validateInstallInputs(opts); err != nil {
		return "", err
	}
	installDir, err := filepath.Abs(opts.InstallDir)
	if err != nil {
		return "", err
	}
	agentDest := installedPath(installDir)
	passwordDest := filepath.Join(installDir, "room-password.dpapi")
	if err := os.MkdirAll(installDir, 0755); err != nil {
		return "", fmt.Errorf("create install directory: %w", err)
	}

	m, err := mgr.Connect()
	if err != nil {
		return "", fmt.Errorf("connect to service manager: %w", err)
	}
	defer m.Disconnect()

	existed := false
	existingPasswordFile := ""
	existingExecutable := ""
	if s, err := m.OpenService(serviceName); err == nil {
		existed = true
		if currentConfig, configErr := s.Config(); configErr == nil {
			existingPasswordFile = serviceCommandLineOption(currentConfig.BinaryPathName, "-room-password-file")
			if args := serviceCommandLineArgs(currentConfig.BinaryPathName); len(args) > 0 {
				existingExecutable = args[0]
			}
		}
		if err := stopMgrService(s); err != nil {
			s.Close()
			return "", fmt.Errorf("stop existing service: %w", err)
		}
		s.Close()
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return "", fmt.Errorf("open existing service: %w", err)
	}

	if err := copyFile(opts.AgentPath, agentDest); err != nil {
		return "", fmt.Errorf("copy agent executable: %w", err)
	}
	if opts.RoomPasswordBlob != "" {
		defer os.Remove(opts.RoomPasswordBlob)
		if err := copyFile(opts.RoomPasswordBlob, passwordDest); err != nil {
			return "", fmt.Errorf("install room password: %w", err)
		}
	} else if opts.ClearRoomPassword {
		_ = os.Remove(passwordDest)
	} else if !fileExists(passwordDest) && fileExists(existingPasswordFile) {
		if err := copyFile(existingPasswordFile, passwordDest); err != nil {
			return "", fmt.Errorf("migrate installed room password: %w", err)
		}
	}
	if (opts.WinRMAddr != "" || opts.SMBAddr != "" || opts.ScreenView || opts.TCPForwards != "") && !fileExists(passwordDest) {
		return "", errors.New("WinRM, SMB, TCP forwards, and screen viewing require a room password")
	}
	args := []string{"-service", "-relay-url", opts.RelayURL}
	if opts.Proxy != "" {
		args = append(args, "-proxy", opts.Proxy)
	}
	if fileExists(passwordDest) {
		args = append(args, "-room-password-file", passwordDest)
	}
	if opts.WinRMAddr != "" {
		args = append(args, "-winrm", opts.WinRMAddr)
	}
	if opts.SMBAddr != "" {
		args = append(args, "-smb", opts.SMBAddr)
	}
	if opts.ScreenView {
		args = append(args, "-screen-view")
		if opts.ScreenControl {
			args = append(args, "-screen-control")
		}
	}
	if opts.TCPForwards != "" {
		args = append(args, "-tcp-forward", opts.TCPForwards)
	}
	if err := configureSMBAlias(installDir, opts.SMBAlias, opts.SMBAddr != ""); err != nil {
		return "", err
	}

	config := serviceConfig(agentDest, args)
	s, err := m.CreateService(serviceName, agentDest, config, args...)
	if err != nil {
		if !errors.Is(err, windows.ERROR_SERVICE_EXISTS) {
			return "", fmt.Errorf("create service: %w", err)
		}
		s, err = m.OpenService(serviceName)
		if err != nil {
			return "", fmt.Errorf("open service: %w", err)
		}
		if err := s.UpdateConfig(config); err != nil {
			s.Close()
			return "", fmt.Errorf("update service: %w", err)
		}
		existed = true
	}
	defer s.Close()

	_ = eventlog.InstallAsEventCreate(serviceName, eventlog.Info|eventlog.Warning|eventlog.Error)
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
	}, 86400)
	_ = s.SetRecoveryActionsOnNonCrashFailures(true)

	if err := startMgrService(s); err != nil {
		return "", err
	}
	if err := shortcut.Create("DeskFerry.lnk", installDir, "", "DeskFerry"); err != nil {
		return "", err
	}
	cleanupLegacyWorkInstall(existingExecutable, existingPasswordFile, agentDest, passwordDest)
	note := ""
	if opts.SMBAddr != "" {
		note = fmt.Sprintf(" SMB accepts the alias %s; restart Windows once if the Server service was already running.", opts.SMBAlias)
	}
	if existed {
		return fmt.Sprintf("Updated and started %s in %s.%s", serviceDisplayName, installDir, note), nil
	}
	return fmt.Sprintf("Installed and started %s in %s.%s", serviceDisplayName, installDir, note), nil
}

func cleanupLegacyWorkInstall(oldExecutable, oldPassword, newExecutable, newPassword string) {
	oldDir := filepath.Dir(strings.TrimSpace(oldExecutable))
	newDir := filepath.Dir(strings.TrimSpace(newExecutable))
	if oldDir == "." || newDir == "." || strings.EqualFold(oldDir, newDir) {
		return
	}
	for _, path := range []string{oldExecutable, oldPassword, filepath.Join(oldDir, "smb-alias.txt")} {
		path = strings.TrimSpace(path)
		if path == "" || strings.EqualFold(path, newExecutable) || strings.EqualFold(path, newPassword) {
			continue
		}
		_ = os.Remove(path)
	}
	_ = os.Remove(oldDir)
}

func serviceCommandLineOption(commandLine, option string) string {
	args := serviceCommandLineArgs(commandLine)
	for index := 0; index < len(args); index++ {
		if strings.EqualFold(args[index], option) && index+1 < len(args) {
			return strings.TrimSpace(args[index+1])
		}
		if strings.HasPrefix(strings.ToLower(args[index]), strings.ToLower(option)+"=") {
			return strings.TrimSpace(strings.SplitN(args[index], "=", 2)[1])
		}
	}
	return ""
}

func serviceCommandLineArgs(commandLine string) []string {
	commandLine = strings.TrimSpace(commandLine)
	if commandLine == "" {
		return nil
	}
	ptr, err := windows.UTF16PtrFromString(commandLine)
	if err != nil {
		return nil
	}
	var count int32
	argv, err := windows.CommandLineToArgv(ptr, &count)
	if err != nil {
		return nil
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argv)))
	args := make([]string, 0, count)
	for index := int32(0); index < count; index++ {
		args = append(args, windows.UTF16ToString(argv[index][:]))
	}
	return args
}

func startService() (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return "", err
	}
	defer s.Close()
	if err := startMgrService(s); err != nil {
		return "", err
	}
	return fmt.Sprintf("Started %s.", serviceDisplayName), nil
}

func stopService() (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return "", err
	}
	defer s.Close()
	if err := stopMgrService(s); err != nil {
		return "", err
	}
	return fmt.Sprintf("Stopped %s.", serviceDisplayName), nil
}

func uninstallService(installDir string) (string, error) {
	if strings.TrimSpace(installDir) == "" {
		installDir = defaultInstallDir()
	}
	if err := configureSMBAlias(installDir, "", false); err != nil {
		return "", err
	}
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return fmt.Sprintf("%s is not installed.", serviceDisplayName), nil
		}
		return "", err
	}
	defer s.Close()
	_ = stopMgrService(s)
	if err := s.Delete(); err != nil {
		return "", err
	}
	_ = eventlog.Remove(serviceName)
	return fmt.Sprintf("Uninstalled %s. Installed files were left in place.", serviceDisplayName), nil
}

func validateInstallInputs(opts actionOptions) error {
	if opts.InstallDir == "" {
		return errors.New("install directory is required")
	}
	if opts.AgentPath == "" {
		return errors.New("agent executable is required")
	}
	if opts.RelayURL == "" {
		return errors.New("at least one relay URL is required")
	}
	if opts.WinRMAddr != "" {
		if _, _, err := net.SplitHostPort(opts.WinRMAddr); err != nil {
			return fmt.Errorf("WinRM target must be host:port: %w", err)
		}
	}
	if opts.SMBAddr != "" {
		if _, _, err := net.SplitHostPort(opts.SMBAddr); err != nil {
			return fmt.Errorf("SMB target must be host:port: %w", err)
		}
		if !validSMBAlias(opts.SMBAlias) {
			return errors.New("SMB server alias must be a single DNS label containing only letters, numbers, and hyphens")
		}
	}
	if _, err := tunnel.ParseTCPForwards(opts.TCPForwards); err != nil {
		return err
	}
	if _, err := os.Stat(opts.AgentPath); err != nil {
		return fmt.Errorf("agent executable is not readable: %w", err)
	}
	return nil
}

func serviceConfig(exePath string, args []string) mgr.Config {
	return mgr.Config{
		ServiceType:    windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:      mgr.StartAutomatic,
		ErrorControl:   mgr.ErrorNormal,
		BinaryPathName: serviceBinaryPath(exePath, args),
		DisplayName:    serviceDisplayName,
		Description:    "Work-side RDP, WinRM, SMB, and optional screen-view backend for DeskFerry.",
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

func startMgrService(s *mgr.Service) error {
	status, err := s.Query()
	if err == nil && status.State == svc.Running {
		return nil
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("start service: %w", err)
	}
	return waitForState(s, svc.Running, 20*time.Second)
}

func stopMgrService(s *mgr.Service) error {
	status, err := s.Query()
	if err == nil && status.State == svc.Stopped {
		return nil
	}
	if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return fmt.Errorf("stop service: %w", err)
	}
	return waitForState(s, svc.Stopped, 20*time.Second)
}

func waitForState(s *mgr.Service, want svc.State, timeout time.Duration) error {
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
			return fmt.Errorf("timed out waiting for service state %s, current state is %s", serviceStateText(uint32(want)), serviceStateText(uint32(status.State)))
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func queryServiceInfo() (serviceInfo, error) {
	var info serviceInfo
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return info, fmt.Errorf("service manager: %w", err)
	}
	defer windows.CloseServiceHandle(scm)

	name, err := windows.UTF16PtrFromString(serviceName)
	if err != nil {
		return info, err
	}
	handle, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return info, nil
		}
		return info, fmt.Errorf("service: %w", err)
	}
	defer windows.CloseServiceHandle(handle)

	var status windows.SERVICE_STATUS_PROCESS
	var needed uint32
	err = windows.QueryServiceStatusEx(
		handle,
		windows.SC_STATUS_PROCESS_INFO,
		(*byte)(unsafe.Pointer(&status)),
		uint32(unsafe.Sizeof(status)),
		&needed,
	)
	if err != nil {
		return info, err
	}
	info.Installed = true
	info.State = status.CurrentState
	info.ProcessID = status.ProcessId
	return info, nil
}

func relaunchElevatedAction(action string, opts actionOptions, noDialog bool) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	args, temporaryPasswordBlob, err := elevatedActionArgs(action, opts, noDialog)
	if err != nil {
		return err
	}
	if err := shellExecute("runas", exePath, joinWindowsArgs(args), ""); err != nil {
		if temporaryPasswordBlob != "" {
			_ = os.Remove(temporaryPasswordBlob)
		}
		return err
	}
	return nil
}

// elevatedActionArgs returns the arguments that rerun action elevated. A new
// room password travels in a machine-scope DPAPI file the elevated process
// consumes; the caller removes that file if the process never starts.
func elevatedActionArgs(action string, opts actionOptions, noDialog bool) ([]string, string, error) {
	args := []string{"-work-configurator", "-elevated-action", action}
	if noDialog {
		args = append(args, "-no-dialog")
	}
	if opts.InstallDir != "" {
		args = append(args, "-install-dir", opts.InstallDir)
	}
	if opts.AgentPath != "" {
		args = append(args, "-agent", opts.AgentPath)
	}
	if opts.RelayURL != "" {
		args = append(args, "-relay-url", opts.RelayURL)
	}
	if opts.Proxy != "" {
		args = append(args, "-proxy", opts.Proxy)
	}
	if opts.WinRMAddr != "" {
		args = append(args, "-winrm", opts.WinRMAddr)
	}
	if opts.SMBAddr != "" {
		args = append(args, "-smb", opts.SMBAddr)
	}
	if opts.SMBAlias != "" {
		args = append(args, "-smb-alias", opts.SMBAlias)
	}
	if opts.ScreenView {
		args = append(args, "-screen-view")
		if opts.ScreenControl {
			args = append(args, "-screen-control")
			if opts.RemoteMic {
				args = append(args, "-remote-mic")
			}
		}
	}
	if opts.TCPForwards != "" {
		args = append(args, "-tcp-forward", opts.TCPForwards)
	}
	temporaryPasswordBlob := ""
	if opts.ClearRoomPassword {
		args = append(args, "-clear-room-password")
	} else if opts.RoomPassword != "" {
		blob, err := winsecret.ProtectMachine(opts.RoomPassword)
		if err != nil {
			return nil, "", err
		}
		file, err := os.CreateTemp("", "deskferry-room-password-*.dpapi")
		if err != nil {
			return nil, "", err
		}
		path := file.Name()
		if _, err := file.Write(blob); err != nil {
			file.Close()
			os.Remove(path)
			return nil, "", err
		}
		if err := file.Close(); err != nil {
			os.Remove(path)
			return nil, "", err
		}
		args = append(args, "-room-password-blob", path)
		temporaryPasswordBlob = path
	} else if opts.RoomPasswordBlob != "" {
		args = append(args, "-room-password-blob", opts.RoomPasswordBlob)
	}
	return args, temporaryPasswordBlob, nil
}

func relaunchCurrentArgsElevated(args []string) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	return shellExecute("runas", exePath, joinWindowsArgs(append([]string{"-work-configurator"}, args...)), "")
}

func shellOpen(path string) error {
	return shellExecute("open", path, "", "")
}

func shellExecute(verb, file, params, dir string) error {
	verbPtr, _ := windows.UTF16PtrFromString(verb)
	filePtr, _ := windows.UTF16PtrFromString(file)
	paramsPtr, _ := windows.UTF16PtrFromString(params)
	dirPtr, _ := windows.UTF16PtrFromString(dir)
	return windows.ShellExecute(0, verbPtr, filePtr, paramsPtr, dirPtr, windows.SW_SHOWNORMAL)
}

func isElevated() bool {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

func defaultInstallDir() string {
	if programFiles := os.Getenv("ProgramFiles"); programFiles != "" {
		return filepath.Join(programFiles, "DeskFerry")
	}
	if systemDrive := os.Getenv("SystemDrive"); systemDrive != "" {
		return filepath.Join(systemDrive+`\`, "Program Files", "DeskFerry")
	}
	return filepath.Join(`C:\`, "Program Files", "DeskFerry")
}

func defaultAgentPath() string {
	exePath, err := os.Executable()
	if err != nil {
		return ""
	}
	return exePath
}

func installedPath(installDir string) string {
	return filepath.Join(installDir, installedAgentName)
}

func copyFile(src, dst string) error {
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if strings.EqualFold(srcAbs, dstAbs) {
		return nil
	}
	in, err := os.Open(srcAbs)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dstAbs, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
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

func configureSMBAlias(installDir, alias string, enable bool) error {
	recordPath := filepath.Join(installDir, "smb-alias.txt")
	oldAlias := ""
	if data, err := os.ReadFile(recordPath); err == nil {
		oldAlias = strings.TrimSpace(string(data))
	}
	if !enable && oldAlias == "" {
		return nil
	}
	key, _, err := registry.CreateKey(
		registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Services\LanmanServer\Parameters`,
		registry.QUERY_VALUE|registry.SET_VALUE,
	)
	if err != nil {
		return fmt.Errorf("open SMB Server configuration: %w", err)
	}
	defer key.Close()

	aliases := readSMBOptionalNames(key)
	filtered := aliases[:0]
	for _, existing := range aliases {
		if oldAlias != "" && strings.EqualFold(existing, oldAlias) {
			continue
		}
		if alias != "" && strings.EqualFold(existing, alias) {
			continue
		}
		filtered = append(filtered, existing)
	}
	aliases = filtered
	if enable {
		alias = strings.TrimSpace(alias)
		aliases = append(aliases, alias)
		if err := key.SetDWordValue("DisableStrictNameChecking", 1); err != nil {
			return fmt.Errorf("allow the DeskFerry SMB alias: %w", err)
		}
	}
	if len(aliases) == 0 {
		if err := key.DeleteValue("OptionalNames"); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("remove DeskFerry SMB alias: %w", err)
		}
	} else if err := key.SetStringsValue("OptionalNames", aliases); err != nil {
		return fmt.Errorf("save SMB server aliases: %w", err)
	}
	if enable {
		if err := os.WriteFile(recordPath, []byte(alias+"\n"), 0600); err != nil {
			return fmt.Errorf("save managed SMB alias: %w", err)
		}
	} else {
		_ = os.Remove(recordPath)
	}
	return nil
}

func readSMBOptionalNames(key registry.Key) []string {
	values, _, err := key.GetStringsValue("OptionalNames")
	if err == nil {
		return uniqueSMBAliases(values)
	}
	value, _, err := key.GetStringValue("OptionalNames")
	if err != nil {
		return nil
	}
	return uniqueSMBAliases(strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\r' || r == '\n'
	}))
}

func uniqueSMBAliases(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool)
	for _, value := range values {
		value = strings.TrimSpace(value)
		key := strings.ToLower(value)
		if value != "" && !seen[key] {
			seen[key] = true
			result = append(result, value)
		}
	}
	return result
}

func validSMBAlias(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 1 || len(value) > 63 || value[0] == '-' || value[len(value)-1] == '-' {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func serviceStateText(state uint32) string {
	switch state {
	case windows.SERVICE_STOPPED:
		return "stopped"
	case windows.SERVICE_START_PENDING:
		return "start pending"
	case windows.SERVICE_STOP_PENDING:
		return "stop pending"
	case windows.SERVICE_RUNNING:
		return "running"
	case windows.SERVICE_CONTINUE_PENDING:
		return "continue pending"
	case windows.SERVICE_PAUSE_PENDING:
		return "pause pending"
	case windows.SERVICE_PAUSED:
		return "paused"
	default:
		return fmt.Sprintf("unknown(%d)", state)
	}
}

func joinWindowsArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, syscall.EscapeArg(arg))
	}
	return strings.Join(quoted, " ")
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

func windowsMessageBox(title, text string, style uint32) {
	titlePtr, _ := windows.UTF16PtrFromString(title)
	textPtr, _ := windows.UTF16PtrFromString(text)
	_, _ = windows.MessageBox(0, textPtr, titlePtr, style)
}

// serviceStatusTexts returns the status sentence and the short chip word for
// the Work service.
func serviceStatusTexts(info serviceInfo, err error) (string, string) {
	if err != nil {
		return "Could not query the service: " + err.Error(), "Error"
	}
	if !info.Installed {
		return "Not installed. Home features remain available.", "Not installed"
	}
	text := "Service " + serviceStateText(info.State)
	if info.ProcessID != 0 {
		text += fmt.Sprintf(" (pid %d)", info.ProcessID)
	}
	return text + ".", serviceChipText(info.State)
}

func serviceChipText(state uint32) string {
	switch state {
	case windows.SERVICE_RUNNING:
		return "Running"
	case windows.SERVICE_STOPPED:
		return "Stopped"
	case windows.SERVICE_START_PENDING, windows.SERVICE_CONTINUE_PENDING:
		return "Starting"
	case windows.SERVICE_STOP_PENDING:
		return "Stopping"
	case windows.SERVICE_PAUSE_PENDING, windows.SERVICE_PAUSED:
		return "Paused"
	default:
		return "Unknown"
	}
}

// applyRemoteMic installs VB-CABLE when the remote microphone is wanted, and
// removes a copy DeskFerry installed when it is not. It returns a note for
// the result message; failures are reported there too, since the service
// itself is already installed.
func applyRemoteMic(opts actionOptions) string {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	tunnel.ConfigureHTTPTransport(transport, opts.Proxy)
	client := &http.Client{Transport: transport, Timeout: 2 * time.Minute}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	const gap = "\r\n\r\n"
	switch {
	case opts.RemoteMic && !vbcable.Installed():
		restart, err := vbcable.Install(ctx, client, log.Printf)
		if err != nil {
			return gap + "The remote microphone was not set up: " + err.Error()
		}
		note := gap + "Installed VB-CABLE for the remote microphone. " + vbcable.Attribution
		if restart {
			note += " Restart this PC to finish installing it."
		}
		return note
	case !opts.RemoteMic && vbcable.InstalledByDeskFerry():
		if err := vbcable.Uninstall(ctx, client); err != nil {
			return gap + "VB-CABLE was not removed: " + err.Error()
		}
		return gap + "Removed VB-CABLE. Restart this PC to finish removing it."
	}
	return ""
}
