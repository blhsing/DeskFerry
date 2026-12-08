//go:build windows

package workconfigurator

import (
	"strings"
	"testing"
)

func TestChangedOptionsRejectsInconsistentChanges(t *testing.T) {
	off, on, empty := false, true, ""
	for _, test := range []struct {
		name   string
		change AgentChange
		want   string
	}{
		{"control without view", AgentChange{ScreenView: &off, ScreenControl: &on}, "screen_control requires screen_view"},
		{"mic without control", AgentChange{ScreenView: &on, ScreenControl: &off, RemoteMic: &on}, "remote_mic requires"},
		{"password and clear", AgentChange{RoomPassword: "x", ClearRoomPassword: true}, "not both"},
		{"empty room", AgentChange{Room: &empty}, "room must not be empty"},
		{"bad forward", AgentChange{TCPForwards: ptr("nope")}, ""},
	} {
		_, err := changedOptions(test.change)
		if err == nil {
			t.Errorf("%s: accepted", test.name)
			continue
		}
		if test.want != "" && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %q does not mention %q", test.name, err, test.want)
		}
	}
}

func TestChangedOptionsComposesRoomURLs(t *testing.T) {
	room := "lab-room"
	opts, err := changedOptions(AgentChange{Room: &room, RelayBases: []string{"https://relay.example/relay", "http://203.0.113.5/relay"}, ScreenView: ptrBool(false), WinRMTarget: ptr(""), SMBTarget: ptr(""), TCPForwards: ptr("")})
	if err != nil {
		t.Fatal(err)
	}
	if opts.RelayURL != "https://relay.example/relay/lab-room;http://203.0.113.5/relay/lab-room" {
		t.Fatalf("relay URL = %q", opts.RelayURL)
	}
	if opts.ScreenControl || opts.RemoteMic || opts.WinRMAddr != "" || opts.SMBAddr != "" {
		t.Fatalf("options = %+v", opts)
	}
}

func ptr(value string) *string { return &value }

func ptrBool(value bool) *bool { return &value }
