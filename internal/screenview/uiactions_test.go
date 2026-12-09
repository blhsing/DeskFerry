package screenview

import (
	"testing"
	"time"
)

func TestAutomationTimeoutLimits(t *testing.T) {
	if got := automationTimeout(Command{}); got != AutomationDefaultTimeout {
		t.Fatalf("no timeout asked: %s, want %s", got, AutomationDefaultTimeout)
	}
	if got := automationTimeout(Command{TimeoutMS: 5000}); got != 5*time.Second {
		t.Fatalf("5 s asked: %s", got)
	}
	if got := automationTimeout(Command{TimeoutMS: int(time.Hour / time.Millisecond)}); got != AutomationMaxTimeout {
		t.Fatalf("an hour asked: %s, want the %s limit", got, AutomationMaxTimeout)
	}
}

func TestElementRefEmpty(t *testing.T) {
	if !(ElementRef{Window: "claude"}).Empty() {
		t.Fatal("a window alone names no element")
	}
	for _, ref := range []ElementRef{{Ref: "42.1"}, {AutomationID: "OK"}, {Name: "Save"}, {Role: "Button"}} {
		if ref.Empty() {
			t.Fatalf("%+v names an element", ref)
		}
	}
}
