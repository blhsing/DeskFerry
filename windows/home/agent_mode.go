//go:build windows

package homewindows

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"

	"deskferry/internal/buildinfo"
	"deskferry/internal/localscreen"
	"deskferry/internal/screenagent"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/internal/winservice"
	workconfigurator "deskferry/windows/workui"
)

// agentModeOptions configures -agent-mcp and -agent-json.
type agentModeOptions struct {
	MCP    bool
	MinFPS int
	// Local makes this PC's own screen, served by its Work service over the
	// local screen pipe, the default target of the screen tools.
	Local bool
	// Destination is the -destination flag: the default destination for
	// tools whose destination argument is omitted.
	Destination string
	Screen      screenagent.Options
}

// runScreenAgent serves DeskFerry to an AI agent over standard input and
// output, as an MCP server or as JSON lines: the screen tools for any saved
// destination (or this PC's own screen) plus tools for the rest of the app.
func runScreenAgent(ctx context.Context, opts agentModeOptions) error {
	if opts.MinFPS < 0 || opts.MinFPS > screenview.MaxMinFPS {
		return fmt.Errorf("-agent-min-fps must be from 0 to %d", screenview.MaxMinFPS)
	}
	host := newAgentHost(opts)
	defer host.Close()
	if opts.Local {
		if _, err := host.localScreenConfig(); err != nil {
			log.Printf("local screen mode: %v", err)
		}
	} else if cfg, err := host.destinationConfig(""); err != nil {
		return err
	} else if cfg.screenKey() == "" {
		log.Printf("destination %q has no saved room password; its screen tools will fail until one is saved", cfg.SelectedDestination)
	}
	server := host.server(buildinfo.Version)
	log.Printf("agent ready mode=%s local=%t default_destination=%q tools=%d", map[bool]string{true: "mcp", false: "json"}[opts.MCP], opts.Local, opts.Destination, len(server.Tools))
	if opts.MCP {
		return server.ServeMCP(ctx, os.Stdin, os.Stdout)
	}
	return server.ServeJSONLines(ctx, os.Stdin, os.Stdout)
}

func agentName(local bool) string {
	hostname, _ := os.Hostname()
	if local {
		return "AI agent on this PC (" + hostname + ")"
	}
	return "AI agent on " + hostname
}

// relayScreenConnector opens a destination's screen through its relays.
func relayScreenConnector(cfg config, minFPS int) screenagent.Connector {
	return func(ctx context.Context) (*screenview.LiveClient, error) {
		conn, route, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
		if err != nil {
			return nil, err
		}
		log.Printf("agent screen session destination=%q relay=%s proxy=%s protocol=%s", cfg.SelectedDestination, route.RelayAddr, route.Proxy, route.Protocol)
		client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{ScreenKey: cfg.screenKey(), MinFPS: &minFPS, Client: "agent", Name: agentName(false)})
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return client, nil
	}
}

// localScreenConnector opens this PC's own screen through the Work
// service's local screen pipe, offline and without a relay. cfg selects the
// destination whose saved room password matches this PC's Work room.
func localScreenConnector(cfg config, minFPS int) screenagent.Connector {
	return func(ctx context.Context) (*screenview.LiveClient, error) {
		conn, err := localscreen.Dial(ctx, localscreen.PipeName, true)
		if err != nil {
			return nil, explainLocalScreenError(err)
		}
		log.Printf("agent screen session local pipe=%s destination=%q", localscreen.PipeName, cfg.SelectedDestination)
		client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{ScreenKey: cfg.screenKey(), MinFPS: &minFPS, Client: "agent", Name: agentName(true)})
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return client, nil
	}
}

// explainLocalScreenError says why this PC's Work service did not serve its
// screen locally.
func explainLocalScreenError(err error) error {
	var refusal *localscreen.Error
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case "screen_view_off":
			return screenagent.Errorf("screen_view_off", "%s. Turn on screen viewing in Work Services (work_service_configure screen_view=true) to use local mode", refusal.Message)
		case "access_denied":
			return screenagent.Errorf("access_denied", "this PC's Work service refused the local screen session: %s", refusal.Message)
		}
		return screenagent.Errorf("work_offline", "this PC's Work service refused the local screen session: %s", refusal.Message)
	}
	if !errors.Is(err, localscreen.ErrUnavailable) {
		return err
	}
	status, statusErr := workconfigurator.InstalledAgentStatus()
	switch {
	case statusErr != nil:
		return fmt.Errorf("%w: %v", err, statusErr)
	case !status.Installed:
		return screenagent.Errorf("work_offline", "DeskFerry Work services are not installed on this PC, so local mode has nothing to connect to; install them with work_service_configure")
	case status.State != "running":
		return screenagent.Errorf("work_offline", "this PC's DeskFerry Work service is %s; start it with work_service_control action=start", status.State)
	}
	return screenagent.Errorf("unsupported", "this PC's DeskFerry Work service does not offer its screen locally; it runs an older DeskFerry, so update Work services to 0.18.0 or later")
}

// installedWorkRoom returns the room of this PC's installed Work service.
func installedWorkRoom() (string, error) {
	commandLine, installed, err := winservice.CommandLine("DeskFerryAgent")
	if err != nil {
		return "", err
	}
	if !installed {
		return "", errors.New("DeskFerry Work services are not installed on this PC")
	}
	relays := splitRelayURLs(commandLineOption(windowsCommandLineArgs(commandLine), "-relay-url"))
	if len(relays) == 0 {
		return "", errors.New("this PC's Work service has no relay room configured")
	}
	return tunnel.RelayRoomToken(relays[0], ""), nil
}

// localScreenDestination returns the saved destination whose room is this
// PC's Work room and that has a saved room password. The live protocol key
// for a local session comes from that password, exactly as for a relay
// session to the same room.
func localScreenDestination(cfg config, room string) (string, error) {
	fallback := ""
	for _, profile := range cfg.Destinations {
		if !strings.EqualFold(profile.Room, room) {
			continue
		}
		if strings.TrimSpace(profile.RoomProof) != "" {
			return profile.Name, nil
		}
		fallback = profile.Name
	}
	if fallback != "" {
		return "", fmt.Errorf("destination %q is this PC's Work room %q but has no saved room password; save it (update_destination room_password=...) to use local mode", fallback, room)
	}
	return "", fmt.Errorf("no saved destination uses this PC's Work room %q; add one with its room password (add_destination) to use local mode", room)
}
