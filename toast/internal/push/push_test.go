package push

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestError(t *testing.T) {
	marker := errors.New("https://fcm.googleapis.com/secret-path")
	err := NewError("fcm.googleapis.com", ReasonTransport, "timeout", fmt.Errorf("dial: %w", context.DeadlineExceeded))
	t.Run("text names the host, reason and cause", func(t *testing.T) {
		if got, want := err.Error(), "webpush: fcm.googleapis.com: transport: timeout"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})
	t.Run("a refusal has no cause name", func(t *testing.T) {
		if got, want := NewError("", ReasonEndpoint, "", nil).Error(), "webpush: : endpoint_invalid"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})
	t.Run("Is reaches the cause", func(t *testing.T) {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Error("errors.Is did not reach the cause")
		}
	})
	t.Run("nothing unwraps", func(t *testing.T) {
		if errors.Unwrap(err) != nil {
			t.Error("Unwrap answered a cause")
		}
	})
	t.Run("every verb writes Error()", func(t *testing.T) {
		withMarker := NewError("h", ReasonTransport, "reset", marker)
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if got := fmt.Sprintf(verb, withMarker); strings.Contains(got, "secret-path") || got != withMarker.Error() {
				t.Errorf("%s wrote %q", verb, got)
			}
		}
	})
}

func TestUnwired(t *testing.T) {
	for name, err := range map[string]error{
		"New":               func() error { _, err := Unwired.New(Config{}); return err }(),
		"CheckSubscription": func() error { _, err := Unwired.CheckSubscription(Subscription{}); return err }(),
	} {
		t.Run(name, func(t *testing.T) {
			var pe *Error
			if !errors.As(err, &pe) || pe.Reason != ReasonTransport || pe.Cause() != "unwired" {
				t.Errorf("%s = %v, want a transport Error caused by unwired", name, err)
			}
		})
	}
}
