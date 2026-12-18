package errtree_test

import (
	"errors"
	"testing"

	"github.com/cplieger/go/callgate/internal/errtree"
)

// TestFindSkipsNil: Find never returns a nil T, whether the tree holds one
// or an As method gives one.
func TestFindSkipsNil(t *testing.T) {
	want := &codeErr{code: "b"}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"in_the_tree", errors.Join((*codeErr)(nil), want)},
		{"from_an_as_method", errors.Join(nilAs{}, want)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := errtree.Find(tc.err, func(*codeErr) bool { return true })
			if !ok || got != want {
				t.Errorf("Find = %p, %v; want %p, true", got, ok, want)
			}
		})
	}
}

func TestWalkVisitsNoNil(t *testing.T) {
	for _, err := range []error{nil, nilChild{}} {
		if errtree.Walk(err, func(e error) bool { return e == nil }) {
			t.Errorf("Walk(%v) visited a nil error", err)
		}
	}
}

type nilChild struct{}

func (nilChild) Error() string { return "nil child" }

func (nilChild) Unwrap() error { return nil }

type codeErr struct{ code string }

func (e *codeErr) Error() string { return e.code }

// nilAs answers As for a *codeErr with a nil one.
type nilAs struct{}

func (nilAs) Error() string { return "nil as" }

func (nilAs) As(target any) bool {
	p, ok := target.(**codeErr)
	if ok {
		*p = nil
	}
	return ok
}
