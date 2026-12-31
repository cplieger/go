package health

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// invalidWarns counts the health.series.invalid_id records naming code.
func invalidWarns(out, code string) int {
	return strings.Count(out, "level=WARN msg=health.series.invalid_id code="+code+"\n")
}

var invalidCodes = Codes{
	{Name: "connection_failing", Subject: "connection", Level: LevelWarning, Meaning: "m"},
	{Name: "source_failing", Subject: "source", Level: LevelWarning, Meaning: "m"},
	{Name: "store_full", Level: LevelProblem, Meaning: "m"},
}

// TestSeriesInvalidID pins Series' fallback for an id outside the grammar,
// configured only on one code and active only on another: each is emitted as
// the id "INVALID", and each code gets its own WARN, naming the code and never
// the id. A code with no subject keeps its one series whatever id it carries.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesInvalidID(t *testing.T) {
	buf := captureLogs(t)
	configured := map[string][]string{"connection": {"github", "Owner/tok3n-one"}, "source": {"jellyfin"}}
	active := []Condition{{Code: "source_failing", ID: "Owner/tok3n-two"}, {Code: "store_full", ID: "Owner/tok3n-three"}}

	got := invalidCodes.Series(active, configured)
	want := []Series{
		{Code: "connection_failing", ID: "INVALID"},
		{Code: "connection_failing", ID: "github"},
		{Code: "source_failing", ID: "INVALID", Active: true},
		{Code: "source_failing", ID: "jellyfin"},
		{Code: "store_full", Active: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Series() = %v, want %v", got, want)
	}
	out := buf.String()
	for _, code := range []string{"connection_failing", "source_failing"} {
		if n := invalidWarns(out, code); n != 1 {
			t.Errorf("logged %d invalid_id WARNs for %s, want 1:\n%s", n, code, out)
		}
	}
	if n := strings.Count(out, "msg=health.series.invalid_id"); n != 2 {
		t.Errorf("logged %d invalid_id lines, want 2:\n%s", n, out)
	}
	if strings.Contains(out, "tok3n") {
		t.Errorf("log = %q, carries an id", out)
	}
}

// TestSeriesInvalidIDKeepsAnInstanceNamedInvalid pins why the fallback id is
// outside the grammar: an instance a setting names "invalid" keeps its own
// series at its own state beside the INVALID series that a bad id of the same
// code sets.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesInvalidIDKeepsAnInstanceNamedInvalid(t *testing.T) {
	captureLogs(t)
	configured := map[string][]string{"connection": {"invalid"}}
	active := []Condition{{Code: "connection_failing", ID: "Owner/tok3n"}}

	got := invalidCodes.Series(active, configured)
	want := []Series{
		{Code: "connection_failing", ID: "INVALID", Active: true},
		{Code: "connection_failing", ID: "invalid"},
		{Code: "store_full"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Series() = %v, want %v", got, want)
	}
}

// TestSeriesInvalidIDWarnsOncePerCall pins the WARN's cadence: one record
// for each code per call, however many of its ids are invalid, and one again
// on the next call while the fault lasts.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesInvalidIDWarnsOncePerCall(t *testing.T) {
	buf := captureLogs(t)
	configured := map[string][]string{"connection": {"Owner/tok3n-one", "Owner/tok3n-two"}}
	active := []Condition{{Code: "connection_failing", ID: "Owner/tok3n-three"}}

	for call := range 2 {
		buf.Reset()
		invalidCodes.Series(active, configured)
		lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
		if len(lines) != 1 || !strings.HasSuffix(lines[0], " level=WARN msg=health.series.invalid_id code=connection_failing") {
			t.Errorf("call %d logged %q, want one WARN with code=connection_failing alone", call+1, buf)
		}
	}
}

// handlerFunc is called for each line, whatever it says.
type handlerFunc func()

func (handlerFunc) Enabled(context.Context, slog.Level) bool { return true }

func (f handlerFunc) Handle(context.Context, slog.Record) error { f(); return nil }

func (f handlerFunc) WithAttrs([]slog.Attr) slog.Handler { return f }

func (f handlerFunc) WithGroup(string) slog.Handler { return f }

// An app's log handler may read the figures itself, so the warning about an id
// must not be written under the keeper's lock.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesKeeper_WarnsOutsideItsLock(t *testing.T) {
	captureLogs(t) // for what it puts back
	k := NewSeriesKeeper(invalidCodes)
	inner := make(chan int, 1)
	slog.SetDefault(slog.New(handlerFunc(func() { inner <- len(k.Series(nil, nil)) })))
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.Series(nil, map[string][]string{"connection": {"not an id"}})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Series() hangs when a reader of the figures handles its warning")
	}
	if got := <-inner; got != 1 {
		t.Errorf("the handler's own read gave %d series, want the one of store_full", got)
	}
}
