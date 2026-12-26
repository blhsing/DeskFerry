package tunnel

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Relays forward a rejection's Reason unchanged but drop fields they do not
// know, so the wait travels at the end of the reason, where older Home apps
// show it as plain text.
var retryAfterPattern = regexp.MustCompile(`; retry in (\d{1,3})s$`)

// maxReasonBytes keeps a reason within a WebSocket close frame, which relays
// also put it in.
const maxReasonBytes = 120

// RetryAfterReason is a rejection reason that asks the Home app to try again
// by itself after wait, rounded up to whole seconds.
func RetryAfterReason(text string, wait time.Duration) string {
	seconds := max(1, int((wait+time.Second-1)/time.Second))
	return fmt.Sprintf("%s; retry in %ds", text, seconds)
}

// CleanReason makes text fit for a rejection reason: one line of printable
// ASCII, short enough for a WebSocket close frame.
func CleanReason(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, line)
	if len(line) > maxReasonBytes {
		line = line[:maxReasonBytes]
	}
	return line
}

// RetryAfter reports the wait a Work PC asked for with RetryAfterReason, and
// the reason without it.
func (e *SessionResultError) RetryAfter() (text string, wait time.Duration, ok bool) {
	if e.Result != MessageServiceDisabled {
		return "", 0, false
	}
	match := retryAfterPattern.FindStringSubmatchIndex(e.Reason)
	if match == nil {
		return "", 0, false
	}
	seconds, err := strconv.Atoi(e.Reason[match[2]:match[3]])
	if err != nil || seconds < 1 {
		return "", 0, false
	}
	return e.Reason[:match[0]], time.Duration(seconds) * time.Second, true
}

// RejectionText is err for people: only the Work PC's own words when it
// refused the session and said why.
func RejectionText(err error) string {
	var rejected *SessionResultError
	if errors.As(err, &rejected) && rejected.Result == MessageServiceDisabled && rejected.Reason != "" {
		return rejected.Reason
	}
	return err.Error()
}

// DialWithRetryAfter calls dial, and again each time the Work PC asks to be
// retried after a wait. onWait is called every second of a wait with the
// reason and the seconds left. It returns dial's other results as they are,
// and ctx's error when ctx ends during a wait.
func DialWithRetryAfter(ctx context.Context, dial func() error, onWait func(text string, seconds int)) error {
	for {
		err := dial()
		var rejected *SessionResultError
		if err == nil || !errors.As(err, &rejected) {
			return err
		}
		text, wait, ok := rejected.RetryAfter()
		if !ok {
			return err
		}
		until := time.Now().Add(wait)
		for left := time.Until(until); left > 0; left = time.Until(until) {
			onWait(text, int((left+time.Second-1)/time.Second))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(left, time.Second)):
			}
		}
	}
}
