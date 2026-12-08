//go:build windows

package homewindows

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deskferry/internal/screenagent"
)

func agentArgs(t *testing.T, values map[string]any) screenagent.Args {
	t.Helper()
	args := screenagent.Args{}
	for key, value := range values {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		args[key] = data
	}
	return args
}

func TestAgentToolTableIsWellFormed(t *testing.T) {
	server := newAgentHost(agentModeOptions{}).server("test")
	seen := map[string]bool{}
	for _, tool := range server.Tools {
		if seen[tool.Name] {
			t.Errorf("duplicate tool %s", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Description == "" || tool.Title == "" || tool.Run == nil {
			t.Errorf("tool %s lacks a title, description or handler", tool.Name)
		}
		if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != false {
			t.Errorf("tool %s schema = %v", tool.Name, tool.InputSchema)
		}
		if _, ok := tool.Annotations["readOnlyHint"]; !ok {
			t.Errorf("tool %s has no readOnlyHint", tool.Name)
		}
	}
	for _, name := range []string{
		"list_destinations", "select_destination", "add_destination", "update_destination", "remove_destination",
		"get_proxy", "set_proxy", "save_windows_login", "forget_windows_login", "relay_status",
		"rdp_start", "rdp_stop", "local_listeners", "tcp_forward_open", "tcp_forward_close",
		"winrm_run", "work_file_list", "work_file_read", "work_file_write",
		"work_service_status", "work_service_configure", "work_service_control",
		"home_network_status", "home_network_use_destination", "home_network_configure",
		"rdp_decoding_status", "set_rdp_decoding_mode",
		"screenshot", "left_click", "type", "key", "ui_tree", "clipboard_get", "screen_status", "screen_close",
	} {
		if !seen[name] {
			t.Errorf("missing tool %s", name)
		}
	}
	// Tools that delete, uninstall or restart something demand confirm and
	// say they are destructive.
	for _, name := range []string{"remove_destination", "forget_windows_login", "work_service_configure", "home_network_configure"} {
		for _, tool := range server.Tools {
			if tool.Name != name {
				continue
			}
			required, _ := tool.InputSchema["required"].([]string)
			if !strings.Contains(strings.Join(required, ","), "confirm") {
				t.Errorf("%s does not require confirm: %v", name, required)
			}
			if tool.Annotations["destructiveHint"] != true {
				t.Errorf("%s is not marked destructive", name)
			}
		}
	}
	for _, tool := range server.Tools {
		if tool.Name == "screenshot" {
			properties := tool.InputSchema["properties"].(map[string]any)
			if _, ok := properties["destination"]; !ok {
				t.Error("screen tools have no destination argument")
			}
		}
	}
}

func TestAgentDestinationToolsNeverReturnPasswords(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	// No SMB network component: selecting a destination must not show a UAC prompt.
	t.Setenv("ProgramData", t.TempDir())
	host := newAgentHost(agentModeOptions{})
	defer host.Close()
	ctx := context.Background()
	server := host.server("test")
	call := func(name string, values map[string]any) (screenagent.Result, error) {
		return server.Call(ctx, name, agentArgs(t, values))
	}
	const secret = "pa55-Wörd-secret"
	if _, err := call("add_destination", map[string]any{"name": "Lab", "room": "lab-room", "room_password": secret, "relay_bases": []string{"https://relay.example/relay"}, "tcp_forwards": "15432=5432"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call("add_destination", map[string]any{"name": "lab", "room": "x"}); screenagent.Code(err) != "bad_request" {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := call("add_destination", map[string]any{"name": "local", "room": "x"}); screenagent.Code(err) != "bad_request" {
		t.Fatalf("reserved name: %v", err)
	}
	listed, err := call("list_destinations", nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(listed.Data)
	if strings.Contains(listed.Text, secret) || strings.Contains(string(encoded), secret) {
		t.Fatal("list_destinations returned the room password")
	}
	var lab map[string]any
	for _, destination := range listed.Data.(map[string]any)["destinations"].([]agentDestinationInfo) {
		if destination.Name == "Lab" {
			if !destination.RoomPasswordSaved || destination.Room != "lab-room" || len(destination.TCPForwards) != 1 || destination.TCPForwards[0] != "15432=5432" {
				t.Fatalf("Lab = %+v", destination)
			}
			lab = map[string]any{"found": true}
		}
	}
	if lab == nil {
		t.Fatalf("Lab missing: %s", listed.Text)
	}
	cfg, err := host.destinationConfig("Lab")
	if err != nil || cfg.screenKey() == "" || cfg.Proxy != "env" {
		t.Fatalf("Lab config = %+v, %v", cfg, err)
	}

	if _, err := call("set_proxy", map[string]any{"destination": "Lab", "proxy": "ftp://nope"}); screenagent.Code(err) != "bad_request" {
		t.Fatalf("bad proxy: %v", err)
	}
	if _, err := call("set_proxy", map[string]any{"destination": "Lab", "proxy": "http://proxy.example:3128"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := host.destinationConfig("Lab"); cfg.Proxy != "http://proxy.example:3128" {
		t.Fatalf("proxy = %q", cfg.Proxy)
	}

	updated, err := call("update_destination", map[string]any{"destination": "Lab", "room": "other-room", "name": "Lab 2"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(updated.Text, "cleared") {
		t.Fatalf("room change did not say the password was cleared: %s", updated.Text)
	}
	if cfg, err := host.destinationConfig("Lab 2"); err != nil || cfg.screenKey() != "" {
		t.Fatalf("renamed destination = %+v, %v", cfg, err)
	}
	if _, err := call("select_destination", map[string]any{"destination": "Lab 2"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := host.loadConfig(); cfg.SelectedDestination != "Lab 2" || cfg.Proxy != "http://proxy.example:3128" {
		t.Fatalf("selected = %q proxy = %q", cfg.SelectedDestination, cfg.Proxy)
	}

	if _, err := call("remove_destination", map[string]any{"destination": "Lab 2"}); screenagent.Code(err) != "confirmation_required" {
		t.Fatalf("remove without confirm: %v", err)
	}
	if _, err := call("remove_destination", map[string]any{"destination": "Lab 2", "confirm": true}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := host.loadConfig(); len(cfg.Destinations) != 1 || cfg.SelectedDestination == "Lab 2" {
		t.Fatalf("after remove: %+v", cfg.Destinations)
	}
	if _, err := call("remove_destination", map[string]any{"destination": cfg.SelectedDestination, "confirm": true}); err == nil {
		t.Fatal("removed the last destination")
	}
	// Destination tools refuse the local screen name.
	if _, err := call("relay_status", map[string]any{"destination": "local"}); screenagent.Code(err) != "bad_request" {
		t.Fatalf("relay_status local: %v", err)
	}
}

func TestAgentJSONLinesServesAppTools(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	// No SMB network component: selecting a destination must not show a UAC prompt.
	t.Setenv("ProgramData", t.TempDir())
	host := newAgentHost(agentModeOptions{})
	defer host.Close()
	var output bytes.Buffer
	input := `{"id":1,"action":"list_destinations"}` + "\n" + `{"id":2,"action":"local_listeners"}` + "\n" + `{"id":3,"action":"bogus"}` + "\n"
	if err := host.server("test").ServeJSONLines(context.Background(), strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"ok":true`) || !strings.Contains(lines[1], `"ok":true`) || !strings.Contains(lines[2], `"ok":false`) {
		t.Fatalf("responses = %s", output.String())
	}
}

// runLocalPowerShell runs a wrapped script the way the WinRM worker returns
// it (output formatted with Out-String), on this PC.
func runLocalPowerShell(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "script.ps1")
	if err := os.WriteFile(path, []byte("\xef\xbb\xbf& {\n"+script+"\n} | Out-String -Width 240"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", path).CombinedOutput()
	if err != nil {
		t.Fatalf("powershell: %v\n%s", err, output)
	}
	return string(output)
}

func TestAgentCommandScriptReportsOutputAndExitCode(t *testing.T) {
	if testing.Short() {
		t.Skip("starts PowerShell")
	}
	output := runLocalPowerShell(t, commandScript("Write-Output 'héllo { }'\ncmd /c exit 3"))
	var result struct {
		Output   string `json:"output"`
		ExitCode int    `json:"exit_code"`
	}
	if _, ok := parseResult(output, &result); !ok || !strings.Contains(result.Output, "héllo { }") || result.ExitCode != 3 {
		t.Fatalf("result = %+v from %q", result, output)
	}
	output = runLocalPowerShell(t, commandScript("throw 'boom'"))
	result = struct {
		Output   string `json:"output"`
		ExitCode int    `json:"exit_code"`
	}{}
	if _, ok := parseResult(output, &result); !ok || result.ExitCode != 1 || !strings.Contains(result.Output, "boom") {
		t.Fatalf("throw result = %+v from %q", result, output)
	}
}

func TestAgentFileScriptsRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("starts PowerShell")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "data.bin")
	payload := []byte("first\x00\xff part ✓")
	var written struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	if _, ok := parseResult(runLocalPowerShell(t, fileWriteScript(path, payload, false, true)), &written); !ok || written.Size != int64(len(payload)) {
		t.Fatalf("write = %+v", written)
	}
	if _, ok := parseResult(runLocalPowerShell(t, fileWriteScript(path, []byte("+more"), true, false)), &written); !ok || written.Size != int64(len(payload)+5) {
		t.Fatalf("append = %+v", written)
	}
	var read struct {
		Size   int64  `json:"size"`
		Offset int64  `json:"offset"`
		Data   string `json:"data"`
	}
	if _, ok := parseResult(runLocalPowerShell(t, fileReadScript(path, 6, 4)), &read); !ok {
		t.Fatal("read failed")
	}
	data, err := base64Decode(read.Data)
	if err != nil || string(data) != string(payload[6:10]) || read.Size != int64(len(payload)+5) || read.Offset != 6 {
		t.Fatalf("read = %+v %q %v", read, data, err)
	}
	var listing struct {
		Entries []map[string]any `json:"entries"`
	}
	if _, ok := parseResult(runLocalPowerShell(t, fileListScript(filepath.Join(dir, "sub"))), &listing); !ok || len(listing.Entries) != 1 || listing.Entries[0]["name"] != "data.bin" {
		t.Fatalf("list = %+v", listing)
	}
}

func TestLocalScreenDestinationNeedsMatchingRoomPassword(t *testing.T) {
	cfg := config{Destinations: []destinationProfile{{Name: "Work", Room: "workdesk"}, {Name: "This PC", Room: "Mine", RoomProof: "proof"}}}
	if name, err := localScreenDestination(cfg, "mine"); err != nil || name != "This PC" {
		t.Fatalf("matching room = %q, %v", name, err)
	}
	if _, err := localScreenDestination(cfg, "workdesk"); err == nil || !strings.Contains(err.Error(), "no saved room password") {
		t.Fatalf("room without password = %v", err)
	}
	if _, err := localScreenDestination(cfg, "elsewhere"); err == nil {
		t.Fatal("unknown room accepted")
	}
}
