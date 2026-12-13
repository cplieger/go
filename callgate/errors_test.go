package callgate_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/errcode"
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

// sentinels is every exported sentinel the callgate package declares.
var sentinels = map[string]error{
	"ErrHeld":               callgate.ErrHeld,
	"ErrCooling":            callgate.ErrCooling,
	"ErrCredentialWait":     callgate.ErrCredentialWait,
	"ErrCredentialDisabled": callgate.ErrCredentialDisabled,
	"ErrReserve":            callgate.ErrReserve,
	"ErrPaced":              callgate.ErrPaced,
	"ErrWriteCapReached":    callgate.ErrWriteCapReached,
	"ErrCooldownActive":     callgate.ErrCooldownActive,
	"ErrStoreUnavailable":   callgate.ErrStoreUnavailable,
	"ErrOutcomeUnknown":     callgate.ErrOutcomeUnknown,
	"ErrReleased":           callgate.ErrReleased,
	"ErrActionClass":        callgate.ErrActionClass,
	"ErrWriteRedirect":      callgate.ErrWriteRedirect,
	"ErrDestinationRefused": callgate.ErrDestinationRefused,
	"ErrWriteUnclassified":  callgate.ErrWriteUnclassified,
	"ErrRemoved":            callgate.ErrRemoved,
	"ErrClosed":             callgate.ErrClosed,
}

// TestRefusedErrorIs: a refusal matches its own code's sentinel and no
// other, and still unwraps to the error it carries.
func TestRefusedErrorIs(t *testing.T) {
	clientErr := errors.New("client at its reserve")
	tests := []struct {
		name string
		err  *callgate.RefusedError
		want []error
	}{
		{"upstream_held", &callgate.RefusedError{Code: callgate.CodeHeld}, []error{callgate.ErrHeld}},
		{"upstream_cooling", &callgate.RefusedError{Code: callgate.CodeCooling}, []error{callgate.ErrCooling}},
		{"upstream_credential_wait", &callgate.RefusedError{Code: callgate.CodeCredentialWait}, []error{callgate.ErrCredentialWait}},
		{"upstream_credential_disabled", &callgate.RefusedError{Code: callgate.CodeCredentialDisabled}, []error{callgate.ErrCredentialDisabled}},
		{"upstream_reserve", &callgate.RefusedError{Code: callgate.CodeReserve}, []error{callgate.ErrReserve}},
		{"upstream_reserve_client_error", &callgate.RefusedError{Code: callgate.CodeReserve, Err: clientErr}, []error{callgate.ErrReserve, clientErr}},
		{"upstream_paced", &callgate.RefusedError{Code: callgate.CodePaced}, []error{callgate.ErrPaced}},
		{"write_cap_reached", &callgate.RefusedError{Code: callgate.CodeWriteCapReached}, []error{callgate.ErrWriteCapReached}},
		{"cooldown_active", &callgate.RefusedError{Code: callgate.CodeCooldownActive}, []error{callgate.ErrCooldownActive}},
		{"store_unavailable", &callgate.RefusedError{Code: callgate.CodeStoreUnavailable, Err: errBusy}, []error{callgate.ErrStoreUnavailable, errBusy}},
		{"write_unclassified", &callgate.RefusedError{Code: callgate.CodeWriteUnclassified}, []error{callgate.ErrWriteUnclassified}},
		{"write_redirect", &callgate.RefusedError{Code: callgate.CodeWriteRedirect}, []error{callgate.ErrWriteRedirect}},
		{"write_redirect_wrapping_its_sentinel", &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Err: callgate.ErrWriteRedirect}, []error{callgate.ErrWriteRedirect}},
		{"destination_refused", &callgate.RefusedError{Code: callgate.CodeDestinationRefused}, []error{callgate.ErrDestinationRefused}},
		{"binding_released", &callgate.RefusedError{Code: callgate.CodeBindingReleased}, []error{callgate.ErrReleased}},
		{"gate_removed_no_err", &callgate.RefusedError{Code: callgate.CodeGateRemoved}, nil},
		{"gate_removed_removed", &callgate.RefusedError{Code: callgate.CodeGateRemoved, Err: callgate.ErrRemoved}, []error{callgate.ErrRemoved}},
		{"gate_removed_closed", &callgate.RefusedError{Code: callgate.CodeGateRemoved, Err: callgate.ErrClosed}, []error{callgate.ErrClosed}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := fmt.Errorf("forge: %w", tc.err)
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Errorf("errors.Is(%v, %v) = false, want true", err, want)
				}
			}
			for name, s := range sentinels {
				if !slices.Contains(tc.want, s) && errors.Is(err, s) {
					t.Errorf("errors.Is(%v, %s) = true, want false", err, name)
				}
			}
		})
	}
}

// TestEveryCodeHasASentinel: each code but gate_removed, whose two
// sentinels its Err carries, has one sentinel a bare refusal matches.
func TestEveryCodeHasASentinel(t *testing.T) {
	codes := []errcode.Code{
		callgate.CodeHeld, callgate.CodeCooling, callgate.CodeCredentialWait,
		callgate.CodeCredentialDisabled, callgate.CodeReserve, callgate.CodePaced,
		callgate.CodeWriteCapReached, callgate.CodeCooldownActive,
		callgate.CodeStoreUnavailable, callgate.CodeWriteUnclassified,
		callgate.CodeWriteRedirect, callgate.CodeDestinationRefused,
		callgate.CodeBindingReleased,
	}
	for _, c := range codes {
		t.Run(string(c), func(t *testing.T) {
			var matched []string
			for name, s := range sentinels {
				if errors.Is(&callgate.RefusedError{Code: c}, s) {
					matched = append(matched, name)
				}
			}
			if len(matched) != 1 {
				t.Errorf("a bare %s refusal matches %v, want exactly one sentinel", c, matched)
			}
		})
	}
}
