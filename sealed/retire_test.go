package sealed

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestRetireRefusal checks RetireRefusalError against the refusal table in
// docs/rotation.md: each sentinel's wire code, errors.Is and errors.As
// through a wrap, and an Error text that carries every fact.
func TestRetireRefusal(t *testing.T) {
	codes := []struct {
		err  error
		code string
	}{
		{ErrNoRotation, "key_no_rotation"},
		{ErrRotationIncomplete, "key_rotation_incomplete"},
		{ErrCopyMismatch, "key_copy_mismatch"},
		{ErrRetireWait, "key_retire_wait"},
		{ErrValuesPending, "key_values_pending"},
	}
	for _, c := range codes {
		t.Run(c.code, func(t *testing.T) {
			r := &RetireRefusalError{Err: c.err}
			if got := r.Code(); got != c.code {
				t.Errorf("Code() = %q, want %q", got, c.code)
			}
			wrapped := fmt.Errorf("admin: %w", r)
			if !errors.Is(wrapped, c.err) {
				t.Errorf("errors.Is(wrapped, %v) = false", c.err)
			}
			for _, o := range codes {
				if o.err != c.err && errors.Is(wrapped, o.err) {
					t.Errorf("errors.Is(wrapped, %v) = true for a refusal of %v", o.err, c.err)
				}
			}
			var got *RetireRefusalError
			if !errors.As(wrapped, &got) || got != r {
				t.Errorf("errors.As(wrapped) = %v, want the refusal", got)
			}
		})
	}
	t.Run("other", func(t *testing.T) {
		for _, err := range []error{nil, ErrNoKey, ErrMisuse} {
			if got := (&RetireRefusalError{Err: err}).Code(); got != "" {
				t.Errorf("Code() of a refusal of %v = %q, want empty", err, got)
			}
		}
		if (&RetireRefusalError{}).Error() == "" {
			t.Error("zero RetireRefusalError's Error() is empty")
		}
	})
	t.Run("facts", func(t *testing.T) {
		cur, prev := recordIDs()
		at := time.Date(2026, 12, 8, 15, 4, 5, 0, time.UTC)
		r := &RetireRefusalError{
			Err: ErrValuesPending, Current: cur, Previous: prev, NotBefore: at,
			Pending: []HolderCount{{Holder: "accounts.users", Count: 2}, {Holder: "product.settings", Count: -1}},
		}
		msg := r.Error()
		for _, want := range []string{ErrValuesPending.Error(), cur, prev, "2026-12-08T15:04:05Z", "accounts.users", " 2", "product.settings", " -1"} {
			if !strings.Contains(msg, want) {
				t.Errorf("Error() = %q, missing %q", msg, want)
			}
		}
	})
	t.Run("copy", func(t *testing.T) {
		cur, prev := recordIDs()
		for _, copyName := range []string{"before", "after", "retired"} {
			msg := (&RetireRefusalError{Err: ErrCopyMismatch, Current: cur, Previous: prev, Copy: copyName}).Error()
			for _, want := range []string{ErrCopyMismatch.Error(), cur, prev, copyName} {
				if !strings.Contains(msg, want) {
					t.Errorf("Error() = %q, missing %q", msg, want)
				}
			}
		}
	})
}
