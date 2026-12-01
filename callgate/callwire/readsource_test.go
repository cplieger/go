package callwire_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/callwire"
	"github.com/cplieger/go/httpwire"
)

func TestReadSource(t *testing.T) {
	type row struct{ Title string }
	fail := errors.New("read failed")
	cases := []struct {
		read     func(context.Context) (row, bool, error)
		err      error
		name     string
		answer   httpwire.CheckAnswer
		want     row
		deadline time.Duration
	}{
		{
			name:     "found_is_updated",
			read:     func(context.Context) (row, bool, error) { return row{Title: "Show"}, true, nil },
			deadline: 10 * time.Second,
			answer:   httpwire.CheckUpdated,
			want:     row{Title: "Show"},
		},
		{
			name:     "not_found_is_gone",
			read:     func(context.Context) (row, bool, error) { return row{Title: "stale"}, false, nil },
			deadline: 10 * time.Second,
			answer:   httpwire.CheckGone,
		},
		{
			name:     "failed_read_is_error",
			read:     func(context.Context) (row, bool, error) { return row{}, false, fail },
			deadline: 10 * time.Second,
			answer:   httpwire.CheckError,
			err:      fail,
		},
		{
			name:     "no_deadline_is_no_answer",
			read:     func(context.Context) (row, bool, error) { return row{Title: "Show"}, true, nil },
			deadline: 0,
			answer:   "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got, answer, err := callwire.ReadSource(t.Context(), tc.deadline, bind(t), tc.read)
				if answer != tc.answer || got != tc.want {
					t.Errorf("ReadSource = %+v, %q; want %+v, %q", got, answer, tc.want, tc.answer)
				}
				switch {
				case tc.deadline <= 0 && err == nil:
					t.Error("ReadSource with no deadline answered no error")
				case tc.deadline > 0 && !errors.Is(err, tc.err):
					t.Errorf("ReadSource error = %v, want %v", err, tc.err)
				}
			})
		})
	}
}

func TestReadSourceGateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := bind(t)
		_ = b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Limited, RetryAfter: time.Minute}}))
		_, answer, err := callwire.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (string, bool, error) {
			return "row", true, nil
		})
		if answer != httpwire.CheckError {
			t.Errorf("ReadSource during a hold answered %q, want error", answer)
		}
		refusal(t, err, callgate.CodeHeld)
	})
}

func TestReadSourceCallerLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		_, answer, err := callwire.ReadSource(ctx, 10*time.Second, bind(t), func(context.Context) (string, bool, error) {
			cancel()
			return "row", true, nil
		})
		if answer != "" || !errors.Is(err, context.Canceled) {
			t.Errorf("ReadSource whose caller left = %q, %v; want no answer and the context's error", answer, err)
		}
	})
}
