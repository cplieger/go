package health

import (
	"slices"
	"strings"
	"testing"
)

// resetWarnedInvalid clears Series' process-wide warn memory for the test.
func resetWarnedInvalid(t *testing.T) {
	t.Helper()
	forget := func() {
		warnedInvalid.Lock()
		warnedInvalid.codes = make(map[string]bool)
		warnedInvalid.Unlock()
	}
	forget()
	t.Cleanup(forget)
}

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
// the id "invalid", and each code gets its own WARN, naming the code and never
// the id. A code with no subject keeps its one series whatever id it carries.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesInvalidID(t *testing.T) {
	resetWarnedInvalid(t)
	buf := captureLogs(t)
	configured := map[string][]string{"connection": {"github", "Owner/tok3n-one"}, "source": {"jellyfin"}}
	active := []Condition{{Code: "source_failing", ID: "Owner/tok3n-two"}, {Code: "store_full"}}

	got := invalidCodes.Series(active, configured)
	want := []Series{
		{Code: "connection_failing", ID: "github"},
		{Code: "connection_failing", ID: "invalid"},
		{Code: "source_failing", ID: "invalid", Active: true},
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

// TestSeriesInvalidIDWarnsOncePerFault pins the warn memory: a fault that
// persists across calls warns once, and warns again only after a call in
// which the code had no invalid id.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesInvalidIDWarnsOncePerFault(t *testing.T) {
	resetWarnedInvalid(t)
	buf := captureLogs(t)
	bad := map[string][]string{"connection": {"Owner/tok3n"}}
	good := map[string][]string{"connection": {"github"}}

	for range 3 {
		invalidCodes.Series(nil, bad)
	}
	if n := invalidWarns(buf.String(), "connection_failing"); n != 1 {
		t.Fatalf("after 3 faulty calls: %d WARNs, want 1:\n%s", n, buf)
	}
	invalidCodes.Series(nil, good)
	invalidCodes.Series(nil, bad)
	if n := invalidWarns(buf.String(), "connection_failing"); n != 2 {
		t.Errorf("after the fault cleared and came back: %d WARNs, want 2:\n%s", n, buf)
	}
}
