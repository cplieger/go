package callgate_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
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
// other, and still unwraps to the error it carries, as children a reader
// that follows Unwrap alone reaches too.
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
			for _, want := range tc.want {
				if !reaches(err, want) {
					t.Errorf("%v does not reach %v through Unwrap alone, want it a child", err, want)
				}
			}
			for name, s := range sentinels {
				if !slices.Contains(tc.want, s) && reaches(err, s) {
					t.Errorf("%v reaches %s through Unwrap alone, want it absent", err, name)
				}
			}
		})
	}
}

func TestRefusedErrorUnwrap(t *testing.T) {
	if u := errors.Unwrap(&callgate.RefusedError{Code: callgate.CodeGateRemoved}); u != nil {
		t.Errorf("errors.Unwrap(a bare gate_removed refusal) = %v, want nil", u)
	}
	for _, tc := range []struct {
		name string
		re   *callgate.RefusedError
		want error
	}{
		{"bare_held", &callgate.RefusedError{Code: callgate.CodeHeld}, callgate.ErrHeld},
		{"gate_removed", &callgate.RefusedError{Code: callgate.CodeGateRemoved, Err: callgate.ErrRemoved}, callgate.ErrRemoved},
		{"write_redirect", &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Err: callgate.ErrWriteRedirect}, callgate.ErrWriteRedirect},
		{"destination_refused", &callgate.RefusedError{Code: callgate.CodeDestinationRefused, Err: callgate.ErrDestinationRefused}, callgate.ErrDestinationRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if u := errors.Unwrap(tc.re); u != tc.want { //nolint:errorlint // the one child itself
				t.Errorf("errors.Unwrap = %v, want %v itself", u, tc.want)
			}
		})
	}
	again := fmt.Errorf("again: %w", callgate.ErrHeld)
	for _, tc := range []struct {
		name string
		re   *callgate.RefusedError
		want []error
	}{
		{"store_unavailable", &callgate.RefusedError{Code: callgate.CodeStoreUnavailable, Err: errBusy}, []error{callgate.ErrStoreUnavailable, errBusy}},
		{"cause_wrapping_its_sentinel", &callgate.RefusedError{Code: callgate.CodeHeld, Err: again}, []error{callgate.ErrHeld, again}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := errors.Unwrap(tc.re)
			if j, ok := u.(interface{ Unwrap() []error }); !ok || !slices.Equal(j.Unwrap(), tc.want) { //nolint:errorlint // the joined children themselves
				t.Errorf("errors.Unwrap = %v, want %v joined in that order", u, tc.want)
			}
		})
	}
}

// TestHiddenCause: a store error that holds a callgate refusal or sentinel
// keeps its text and every branch that holds none, for errors.Is and for a
// reader that follows Unwrap alone, and hides the sentinels from both.
func TestHiddenCause(t *testing.T) {
	errDisk := errors.New("disk full")
	inner := &callgate.RefusedError{Code: callgate.CodeHeld, Err: fmt.Errorf("read: %w", errDisk)}
	tests := []struct {
		name   string
		cause  error
		reach  []error
		hidden []error
	}{
		{"inner_refusal", fmt.Errorf("store: %w", inner), []error{errDisk}, []error{callgate.ErrHeld}},
		{"bare_sentinel", fmt.Errorf("store: %w", callgate.ErrRemoved), nil, []error{callgate.ErrRemoved}},
		{"joined", errors.Join(callgate.ErrClosed, errDisk), []error{errDisk}, []error{callgate.ErrClosed}},
		{"matched_by_a_method", heldBy{errDisk}, []error{errDisk}, []error{callgate.ErrHeld}},
		{"nested_refusals", fmt.Errorf("outer: %w", &callgate.RefusedError{Code: callgate.CodeCooling, Err: fmt.Errorf("again: %w", inner)}), []error{errDisk}, []error{callgate.ErrCooling, callgate.ErrHeld}},
	}
	capWrites := func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: &writeStore{addErr: errDisk}, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
	}
	inBubble(t, "plain_store_error", func(t *testing.T) {
		re := refusedAdmit(t, t.Context(), newGate(t, newStore(), hookFed, capWrites), knownWrite, "store_unavailable")
		if re.Err != errDisk { //nolint:errorlint // the value itself
			t.Errorf("Err = %v, want the store's error itself when it holds no callgate sentinel", re.Err)
		}
	})
	for _, tc := range tests {
		inBubble(t, tc.name, func(t *testing.T) {
			ws := &writeStore{addErr: tc.cause}
			g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
			})
			re := refusedAdmit(t, t.Context(), g, knownWrite, "store_unavailable")
			if want := "store_unavailable: " + tc.cause.Error(); !strings.HasSuffix(re.Error(), want) {
				t.Errorf("Error() = %q, want it to end with %q", re.Error(), want)
			}
			for _, w := range append([]error{callgate.ErrStoreUnavailable}, tc.reach...) {
				if !errors.Is(re, w) || !reaches(re, w) {
					t.Errorf("errors.Is %v, reaches %v for %v, want both true", errors.Is(re, w), reaches(re, w), w)
				}
			}
			for _, h := range tc.hidden {
				if errors.Is(re, h) || reaches(re, h) {
					t.Errorf("errors.Is %v, reaches %v for %v, want both false", errors.Is(re, h), reaches(re, h), h)
				}
			}
		})
	}
}

// TestHiddenCauseUnwrapIsACopy: a reader that rewrites the parts a hidden
// cause unwrapped to changes nothing the next reader sees.
func TestHiddenCauseUnwrapIsACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &callgate.RefusedError{Code: callgate.CodeHeld, Err: errBusy}
		ws := &writeStore{addErr: fmt.Errorf("store: %w", inner)}
		g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
		})
		re := refusedAdmit(t, t.Context(), g, knownWrite, "store_unavailable")
		h, ok := re.Err.(interface{ Unwrap() []error }) //nolint:errorlint // the cause's own links
		if !ok {
			t.Fatalf("Err = %T, want a cause that unwraps to its parts", re.Err)
		}
		if parts := h.Unwrap(); len(parts) > 0 {
			parts[0] = callgate.ErrHeld
		}
		if errors.Is(re, callgate.ErrHeld) || reaches(re, callgate.ErrHeld) {
			t.Error("a rewritten copy of the parts reached the hidden ErrHeld")
		}
	})
}

// TestHiddenCauseHoldsNoNilChild: a store error that matches a callgate
// sentinel by its own Is and unwraps to nil leaves its hidden cause no nil
// child, which errors forbids in an Unwrap() []error.
func TestHiddenCauseHoldsNoNilChild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{addErr: heldBy{}}
		g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
		})
		re := refusedAdmit(t, t.Context(), g, knownWrite, "store_unavailable")
		h, ok := re.Err.(interface{ Unwrap() []error }) //nolint:errorlint // the cause's own links
		if !ok {
			t.Fatalf("Err = %T, want a cause that unwraps to its parts", re.Err)
		}
		if parts := h.Unwrap(); len(parts) != 0 {
			t.Errorf("hidden cause unwraps to %v, want no child", parts)
		}
	})
}

func TestNilRefusalAnswer(t *testing.T) {
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service}
	tests := []struct {
		name   string
		err    error
		result string
	}{
		{"alone", nilAs{}, "error"},
		{"beside_a_refusal", errors.Join(nilAs{}, held), "upstream_held"},
		{"beside_a_typed_nil_refusal", errors.Join((*callgate.RefusedError)(nil), nilAs{}, held), "upstream_held"},
	}
	for _, tc := range tests {
		inBubble(t, "call_"+tc.name, func(t *testing.T) {
			obs, result := callResult()
			b := newGate(t, newStore(), obs).Bind(t.Context(), secret("key-a"))
			if err := b.Call(t.Context(), callgate.Person, returns(tc.err)); err != tc.err || *result != tc.result { //nolint:errorlint // fn's error itself
				t.Errorf("Call = %v, observed %q; want fn's own error, observed %q", err, *result, tc.result)
			}
		})
		inBubble(t, "probe_"+tc.name, func(t *testing.T) {
			obs, result := callResult()
			if called, cleared, err := probe(t, newGate(t, newStore(), obs), "key-a", tc.err); !called || cleared || err != tc.err || *result != tc.result { //nolint:errorlint // fn's error itself
				t.Errorf("Probe: ran %v, cleared %v, err %v, observed %q; want fn's own error, nothing cleared, observed %q", called, cleared, err, *result, tc.result)
			}
		})
	}
}

func callResult() (func(*callgate.Config), *string) {
	var result string
	return func(c *callgate.Config) {
		c.Observer.Call = func(_ string, _ callgate.Class, r string, _ time.Duration) { result = r }
	}, &result
}

// heldBy is a foreign error whose own Is method matches ErrHeld.
type heldBy struct{ err error }

func (heldBy) Error() string { return "held by a store error" }

func (e heldBy) Unwrap() error { return e.err }

func (heldBy) Is(target error) bool { return target == callgate.ErrHeld } //nolint:errorlint // the sentinel itself

// reaches reports whether target is in err's tree by identity, through
// Unwrap() error and Unwrap() []error alone and never an Is or As method,
// as a reader such as httpclient's LogSafeError walks it.
func reaches(err, target error) bool {
	if err == nil {
		return false
	}
	if reflect.TypeOf(err).Comparable() && err == target { //nolint:errorlint // identity is the test
		return true
	}
	switch u := err.(type) { //nolint:errorlint // the tree's own links
	case interface{ Unwrap() error }:
		return reaches(u.Unwrap(), target)
	case interface{ Unwrap() []error }:
		for _, c := range u.Unwrap() {
			if reaches(c, target) {
				return true
			}
		}
	}
	return false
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
