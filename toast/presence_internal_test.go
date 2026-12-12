package toast

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/toast/internal/clock"
)

var presenceStart = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)

func presenceService() (*Service, *clock.Manual) {
	clk := clock.NewManual(presenceStart)
	return &Service{clock: clk}, clk
}

func report(t *testing.T, s *Service, account, client string, visible, focused bool) {
	t.Helper()
	if err := s.Report(t.Context(), Principal{Account: account}, client, visible, focused); err != nil {
		t.Fatalf("Report(%s): %v", client, err)
	}
}

func TestPresenceLooking(t *testing.T) {
	cases := []struct {
		name             string
		visible, focused bool
		after            time.Duration
		want             bool
	}{
		{name: "visible and focused is looking", visible: true, focused: true, want: true},
		{name: "still looking 29 s later", visible: true, focused: true, after: 29 * time.Second, want: true},
		{name: "silent for 30 s is away", visible: true, focused: true, after: 30 * time.Second, want: false},
		{name: "hidden is away", visible: false, focused: true, want: false},
		{name: "blurred is away", visible: true, focused: false, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, clk := presenceService()
			report(t, s, "alice", "page-1", c.visible, c.focused)
			clk.Advance(c.after)
			if got, _ := s.looking("alice", clk.Now()); got != c.want {
				t.Errorf("looking = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("no report is away", func(t *testing.T) {
		s, clk := presenceService()
		if got, last := s.looking("alice", clk.Now()); got || !last.IsZero() {
			t.Errorf("looking = %v, last %v; want away with no report", got, last)
		}
	})
	t.Run("a later hidden report on the page ends looking", func(t *testing.T) {
		s, clk := presenceService()
		report(t, s, "alice", "page-1", true, true)
		clk.Advance(5 * time.Second)
		report(t, s, "alice", "page-1", false, false)
		got, last := s.looking("alice", clk.Now())
		if got || !last.Equal(presenceStart) {
			t.Errorf("looking = %v, last %v; want away, last looking at the first report", got, last)
		}
	})
	t.Run("one looking page of a person makes them looking", func(t *testing.T) {
		s, clk := presenceService()
		report(t, s, "alice", "desk", true, true)
		report(t, s, "alice", "phone", false, false)
		if got, _ := s.looking("alice", clk.Now()); !got {
			t.Error("a person looking at one page reads away")
		}
		if got, _ := s.looking("bob", clk.Now()); got {
			t.Error("another person reads looking")
		}
	})
}

func TestPresenceLimits(t *testing.T) {
	t.Run("a 17th client drops the least recently reported", func(t *testing.T) {
		s, clk := presenceService()
		report(t, s, "alice", "first", true, true)
		for i := range 16 {
			clk.Advance(time.Second)
			report(t, s, "alice", "page-"+strconv.Itoa(i), false, false)
		}
		if got, _ := s.looking("alice", clk.Now()); got {
			t.Error("the dropped client still counts as looking")
		}
		if n := len(s.presence.people["alice"]); n != 16 {
			t.Errorf("%d clients kept, want 16", n)
		}
	})
	t.Run("an 11th report in a minute answers RateLimitError", func(t *testing.T) {
		s, clk := presenceService()
		for range 10 {
			report(t, s, "alice", "page", true, true)
			clk.Advance(time.Second)
		}
		err := s.Report(t.Context(), Principal{Account: "alice"}, "page", true, true)
		rl, ok := errors.AsType[*RateLimitError](err)
		if !ok || rl.RetryAfter != 50*time.Second {
			t.Fatalf("11th Report = %v, want a RateLimitError with 50 s to wait", err)
		}
		if err := s.Report(t.Context(), Principal{Account: "alice"}, "other", true, true); err != nil {
			t.Errorf("another client of the person = %v, want accepted", err)
		}
		clk.Advance(50 * time.Second)
		report(t, s, "alice", "page", true, true)
	})
	t.Run("rotating client ids past 160 reports in a minute answers RateLimitError", func(t *testing.T) {
		s, clk := presenceService()
		for i := range 160 {
			report(t, s, "alice", "page-"+strconv.Itoa(i%17), true, true)
			clk.Advance(100 * time.Millisecond)
		}
		err := s.Report(t.Context(), Principal{Account: "alice"}, "page-new", true, true)
		rl, ok := errors.AsType[*RateLimitError](err)
		if !ok || rl.RetryAfter != 44*time.Second {
			t.Fatalf("161st Report = %v, want a RateLimitError with 44 s to wait", err)
		}
		if err := s.Report(t.Context(), Principal{Account: "bob"}, "page-new", true, true); err != nil {
			t.Errorf("another person's report = %v, want accepted", err)
		}
		clk.Advance(44 * time.Second)
		report(t, s, "alice", "page-new", true, true)
	})
	for _, c := range []struct {
		name, client string
		code         errcode.Code
	}{
		{name: "an empty client", client: "", code: errcode.FieldRequired},
		{name: "a client off the pattern", client: "a b", code: errcode.FieldMalformed},
		{name: "a client over 64 bytes", client: strings.Repeat("a", 65), code: errcode.FieldMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := presenceService()
			err := s.Report(t.Context(), Principal{Account: "alice"}, c.client, true, true)
			fs, ok := errors.AsType[errcode.FieldErrors](err)
			if !ok || len(fs) != 1 || fs[0].Path != "client" || fs[0].Code != c.code || !fs[0].Valid() {
				t.Errorf("Report = %v, want one valid client field with %s", err, c.code)
			}
		})
	}
}
