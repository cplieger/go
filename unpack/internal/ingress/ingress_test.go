package ingress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
)

var errFailed = errors.New("failed")

// script returns each step's bytes and error in turn and counts the reads.
type script struct {
	steps []step
	reads int
}

type step struct {
	data string
	err  error
}

func (s *script) Read(p []byte) (int, error) {
	if s.reads >= len(s.steps) {
		s.reads++
		return 0, nil
	}
	st := s.steps[s.reads]
	s.reads++
	return copy(p, st.data), st.err
}

func live() error { return nil }

func TestReader_EndsOnlyAtEOFItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		n    int
		want error
	}{
		"io.EOF":         {io.EOF, 2, io.EOF},
		"wrapped EOF":    {fmt.Errorf("x: %w", io.EOF), 0, errFailed},
		"foreign error":  {errors.New("/secret/path"), 0, errFailed},
		"own cancelling": {context.Canceled, 0, errFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &script{steps: []step{{"ab", tc.err}}}
			g := New(s, live, errFailed)
			p := make([]byte, 8)
			if n, err := g.Read(p); n != tc.n || err != tc.want { //nolint:errorlint // the values themselves
				t.Errorf("Read = %d, %v; want %d, %v", n, err, tc.n, tc.want)
			}
			if n, err := g.Read(p); n != 0 || err != tc.want || s.reads != 1 { //nolint:errorlint // the values themselves
				t.Errorf("second Read = %d, %v after %d source reads; want 0, %v after 1", n, err, s.reads, tc.want)
			}
		})
	}
}

func TestReader_DoneWins(t *testing.T) {
	t.Parallel()
	stop := errors.New("stop")
	t.Run("before the read", func(t *testing.T) {
		t.Parallel()
		s := &script{steps: []step{{"ab", nil}}}
		g := New(s, func() error { return stop }, errFailed)
		if n, err := g.Read(make([]byte, 8)); n != 0 || err != stop || s.reads != 0 { //nolint:errorlint // the value itself
			t.Errorf("Read = %d, %v after %d source reads; want 0, stop after none", n, err, s.reads)
		}
	})
	t.Run("during the read", func(t *testing.T) {
		t.Parallel()
		s := &script{steps: []step{{"ab", io.EOF}}}
		g := New(s, func() error {
			if s.reads > 0 {
				return stop
			}
			return nil
		}, errFailed)
		for range 2 { // the read's bytes and its end are dropped, and the stop is kept
			if n, err := g.Read(make([]byte, 8)); n != 0 || err != stop || s.reads != 1 { //nolint:errorlint // the value itself
				t.Errorf("Read = %d, %v after %d source reads; want 0, stop after 1", n, err, s.reads)
			}
		}
	})
}
