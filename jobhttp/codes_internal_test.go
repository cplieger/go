package jobhttp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// TestStoreRefusalCarriesNoStoreText checks that storeRefusal's answer
// keeps the classes a row's codes are matched by and none of the store's
// own text, whatever later renders it.
func TestStoreRefusalCarriesNoStoreText(t *testing.T) {
	const mark = "/srv/storemarker/jobs.db"
	errDisk := errors.New("disk on fire")
	cases := []struct {
		name  string
		err   error
		class error
		also  error
	}{
		{"a store fault", fmt.Errorf("open %s: %w", mark, errDisk), scheduler.ErrStoreUnavailable, errDisk},
		{"a store path error", fmt.Errorf("get: %w", &fs.PathError{Op: "open", Path: mark, Err: fs.ErrPermission}), scheduler.ErrStoreUnavailable, fs.ErrPermission},
		{"a sentinel the store wraps", fmt.Errorf("get %s: %w", mark, scheduler.ErrUnknownJob), scheduler.ErrStoreUnavailable, scheduler.ErrUnknownJob},
		{"a decorated cancellation", fmt.Errorf("history at %s: %w", mark, context.Canceled), context.Canceled, nil},
		{"a decorated deadline", fmt.Errorf("history at %s: %w", mark, context.DeadlineExceeded), context.DeadlineExceeded, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := storeRefusal(tc.err)
			if got.Error() != tc.class.Error() {
				t.Errorf("storeRefusal(%q) renders %q, want only its class %q", tc.err, got, tc.class)
			}
			if _, ok := errors.AsType[*fs.PathError](got); ok {
				t.Errorf("storeRefusal(%q) hands back the store's *fs.PathError", tc.err)
			}
			if !errors.Is(got, tc.class) {
				t.Errorf("storeRefusal(%q) = %v, want errors.Is %v", tc.err, got, tc.class)
			}
			if tc.also != nil && !errors.Is(got, tc.also) {
				t.Errorf("storeRefusal(%q) = %v, want errors.Is %v", tc.err, got, tc.also)
			}
			if _, ok := errors.AsType[*httpwire.Error](got); ok {
				t.Errorf("storeRefusal(%q) reaches an *httpwire.Error", tc.err)
			}
		})
	}
	// An exact context error is the request's own ending and stays as it is.
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		if got := storeRefusal(err); got != err {
			t.Errorf("storeRefusal(%v) = %v, want it unchanged", err, got)
		}
	}
}

// TestStoreRefusalHidesAWrappedAnswer checks that a store error wrapping
// an *httpwire.Error never becomes the row's answer.
func TestStoreRefusalHidesAWrappedAnswer(t *testing.T) {
	err := fmt.Errorf("store: %w", &httpwire.Error{Code: "job_running", Message: "storemarker"})
	if _, ok := errors.AsType[*httpwire.Error](storeRefusal(err)); ok {
		t.Error("storeRefusal let a wrapped *httpwire.Error through")
	}
}

// TestStartFuncErrorHandsBackOnlyRecentError checks that errors.As finds
// through a StartFunc's error only the *scheduler.RecentError a start row
// answers, never another error whose text can carry the caller's operands.
func TestStartFuncErrorHandsBackOnlyRecentError(t *testing.T) {
	recent := &scheduler.RecentError{}
	err := startFuncError{fmt.Errorf("scan: %w", errors.Join(recent, &fs.PathError{Op: "open", Path: "/srv/storemarker", Err: fs.ErrNotExist}))}
	if got, ok := errors.AsType[*scheduler.RecentError](err); !ok || got != recent {
		t.Errorf("errors.As found %v, %v, want the StartFunc's RecentError", got, ok)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Error("errors.As hands back the StartFunc's *fs.PathError")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Error("errors.Is lost a sentinel the StartFunc's error carries")
	}
	if _, ok := errors.AsType[*scheduler.RecentError](startFuncError{errors.New("no scan")}); ok {
		t.Error("errors.As found a RecentError the StartFunc's error does not carry")
	}
}
