package httpclient

import (
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"
)

// secretive is an error of an API's client that keeps the network's to itself.
type secretive struct {
	below error
	says  func() Cause
}

func (secretive) Error() string   { return "the call failed" }
func (e secretive) Cause() Cause  { return e.says() }
func (e secretive) Unwrap() error { return e.below }

func names(c Cause, below error) error {
	return secretive{below: below, says: func() Cause { return c }}
}

func TestCauseOf_anErrorThatNamesIt(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want Cause
	}{
		"nothing below it":              {names(CauseRefused, nil), CauseRefused},
		"wrapped":                       {fmt.Errorf("list: %w", names(CauseDNS, nil)), CauseDNS},
		"it knows better than the tree": {names(CauseRefused, io.ErrUnexpectedEOF), CauseRefused},
		"the outermost first":           {names(CauseTimeout, names(CauseDNS, nil)), CauseTimeout},
		"beside another":                {errors.Join(errors.New("other"), names(CauseTLS, nil)), CauseTLS},
		"it does not know":              {names(CauseUnknown, syscall.ECONNRESET), CauseReset},
		"no such cause":                 {names(Cause(99), syscall.ECONNRESET), CauseReset},
		"a method that panics":          {secretive{below: syscall.ECONNRESET, says: func() Cause { panic("no") }}, CauseReset},
	} {
		t.Run(name, func(t *testing.T) {
			if got := CauseOf(c.err); got != c.want {
				t.Errorf("CauseOf = %v, want %v", got, c.want)
			}
			if got := CauseOf(LogSafeError(c.err)); got != c.want {
				t.Errorf("CauseOf after LogSafeError = %v, want %v", got, c.want)
			}
			if got, want := Describe(c.err), c.want.Describe(); got != want {
				t.Errorf("Describe = %q, want %q", got, want)
			}
		})
	}
	if got := CauseWord(names(CauseRefused, nil)); got != "refused" {
		t.Errorf("CauseWord = %q", got)
	}
}

// A name for the log sends nothing a second time.
func TestIsTransient_aNamedCauseIsNoReason(t *testing.T) {
	if IsTransient(names(CauseRefused, nil)) {
		t.Error("an error is tried again because of the cause it names")
	}
	if !IsTransient(names(CauseTLS, syscall.ECONNREFUSED)) {
		t.Error("an error is not tried again because of the cause it names")
	}
}
