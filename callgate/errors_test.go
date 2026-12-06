package callgate_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
)

// TestRefusedErrorText: the message names what the error holds, the code,
// the service, the end in UTC and the cause, and nothing it lacks.
func TestRefusedErrorText(t *testing.T) {
	until := time.Date(2026, 3, 1, 10, 30, 0, 0, time.FixedZone("CET", 3600))
	t.Run("every_field", func(t *testing.T) {
		got := (&callgate.RefusedError{Code: callgate.CodeHeld, Service: "github", Until: until, Err: errBusy}).Error()
		for _, want := range []string{"upstream_held", "github ", "2026-03-01T09:30:00Z", ": " + errBusy.Error()} {
			if !strings.Contains(got, want) {
				t.Errorf("Error() = %q, want it to contain %q", got, want)
			}
		}
	})
	t.Run("code_only", func(t *testing.T) {
		got := (&callgate.RefusedError{Code: callgate.CodeHeld}).Error()
		if !strings.HasSuffix(got, "upstream_held") {
			t.Errorf("Error() = %q, want it to end with the code, no cause after it", got)
		}
		for _, absent := range []string{"until", "  "} {
			if strings.Contains(got, absent) {
				t.Errorf("Error() = %q, want no %q for a field it lacks", got, absent)
			}
		}
	})
}
