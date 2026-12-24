package tunnel

import (
	"errors"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

func TestValidateSessionOffer(t *testing.T) {
	now := time.Now().UTC()
	offer := ControlMessage{
		Type:            MessageSessionOffer,
		SessionID:       "0123456789abcdef0123456789abcdef",
		Room:            "workdesk",
		Service:         ServiceScreen,
		AgentID:         "agent-1",
		CreatedAt:       now,
		ExpiresAt:       now.Add(8 * time.Second),
		ProtocolVersion: ProtocolVersion2,
		Resumable:       true,
		Heartbeat:       true,
	}
	if err := ValidateSessionOffer(offer, "workdesk", "agent-1"); err != nil {
		t.Fatal(err)
	}
	if !offer.Heartbeat {
		t.Fatal("heartbeat capability was not preserved")
	}
	offer.ExpiresAt = now.Add(-time.Millisecond)
	if err := ValidateSessionOffer(offer, "workdesk", "agent-1"); err == nil {
		t.Fatal("expired session offer was accepted")
	}
	offer.ExpiresAt = time.Time{}
	if err := ValidateSessionOffer(offer, "workdesk", "agent-1"); err == nil {
		t.Fatal("session offer without a deadline was accepted")
	}
}

// TestSessionOfferIgnoresTheAgentsClock: the agent compared the relay's
// deadline with its own clock, so a PC whose clock ran eight seconds fast
// refused every connection as expired.
func TestSessionOfferIgnoresTheAgentsClock(t *testing.T) {
	for _, skew := range []time.Duration{0, 9 * time.Second, -9 * time.Second, 2 * time.Hour, -48 * time.Hour} {
		relayNow := time.Now().UTC().Add(-skew)
		offer := ControlMessage{Type: MessageSessionOffer, SessionID: "0123456789abcdef0123456789abcdef", Room: "workdesk", Service: ServiceWinRM,
			CreatedAt: relayNow, ExpiresAt: relayNow.Add(8 * time.Second), ProtocolVersion: ProtocolVersion2}
		if err := ValidateSessionOffer(offer, "workdesk", "agent-1"); err != nil {
			t.Errorf("clock off by %s: %v", skew, err)
		}
		if lifetime := OfferLifetime(offer); lifetime != 8*time.Second {
			t.Errorf("clock off by %s: lifetime %s", skew, lifetime)
		}
		offer.ExpiresAt = relayNow.Add(time.Hour)
		if lifetime := OfferLifetime(offer); lifetime != maxOfferLifetime {
			t.Errorf("an hour's offer lasts %s, want %s", lifetime, maxOfferLifetime)
		}
	}
}

func TestTypedSessionResultsClassifyFallback(t *testing.T) {
	for _, result := range []string{MessageNoAgent, MessageBusy, MessageTimeout} {
		err := &SessionResultError{Result: result}
		if !err.RetryNextRelay() {
			t.Fatalf("%s should select the next relay", result)
		}
	}
	for _, result := range []string{MessageAuthFailed, MessageServiceDisabled, MessageInvalidRequest} {
		err := &SessionResultError{Result: result}
		if err.RetryNextRelay() {
			t.Fatalf("%s should be terminal", result)
		}
	}
}

func TestUnknownSessionCloseIsTerminal(t *testing.T) {
	err := websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "unknown resumable session"}
	if !IsTerminalSessionError(err) {
		t.Fatal("unknown-session policy close was not terminal")
	}
	if IsTerminalSessionError(errors.New("temporary network reset")) {
		t.Fatal("temporary transport error was terminal")
	}
}
