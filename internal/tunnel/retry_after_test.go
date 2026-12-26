package tunnel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRetryAfterReason(t *testing.T) {
	reason := RetryAfterReason("Remote Desktop just closed", 57200*time.Millisecond)
	if reason != "Remote Desktop just closed; retry in 58s" || CleanReason(reason) != reason {
		t.Fatalf("reason = %q", reason)
	}
	text, wait, ok := (&SessionResultError{Result: MessageServiceDisabled, Reason: reason}).RetryAfter()
	if !ok || text != "Remote Desktop just closed" || wait != 58*time.Second {
		t.Fatalf("got %q %s %t", text, wait, ok)
	}
	for _, e := range []SessionResultError{
		{Result: MessageServiceDisabled, Reason: "local service unavailable"},
		{Result: MessageServiceDisabled, Reason: "x; retry in 0s"},
		{Result: MessageAuthFailed, Reason: reason},
	} {
		if _, _, ok := e.RetryAfter(); ok {
			t.Fatalf("%+v asked for a retry", e)
		}
	}
}

func TestCleanReason(t *testing.T) {
	if got := CleanReason("first\u4e2d\tline\nsecond"); got != "firstline" {
		t.Fatalf("got %q", got)
	}
	if got := CleanReason(strings.Repeat("a", 500)); len(got) != maxReasonBytes {
		t.Fatalf("%d bytes", len(got))
	}
}

func TestDialWithRetryAfter(t *testing.T) {
	refusal := func(reason string) error {
		return fmt.Errorf("wrapped: %w", &SessionResultError{Result: MessageServiceDisabled, Reason: reason})
	}
	calls, waits := 0, 0
	err := DialWithRetryAfter(context.Background(), func() error {
		calls++
		if calls == 1 {
			return refusal(RetryAfterReason("busy", time.Second))
		}
		return nil
	}, func(text string, seconds int) {
		waits++
		if text != "busy" || seconds != 1 {
			t.Errorf("wait %q %d", text, seconds)
		}
	})
	if err != nil || calls != 2 || waits == 0 {
		t.Fatalf("err=%v calls=%d waits=%d", err, calls, waits)
	}
	// Any other refusal is final, and shown in the Work PC's own words.
	err = DialWithRetryAfter(context.Background(), func() error { return refusal("nobody is signed in") }, nil)
	if err == nil || RejectionText(err) != "nobody is signed in" {
		t.Fatalf("err = %v", err)
	}
	// Stopping ends the wait.
	ctx, cancel := context.WithCancel(context.Background())
	err = DialWithRetryAfter(ctx, func() error { return refusal(RetryAfterReason("busy", time.Minute)) }, func(string, int) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
