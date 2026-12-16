package health

import (
	"slices"
	"strings"
	"testing"
)

// TestSeriesInvalidID pins Series' fallback for an id outside the grammar,
// configured or active: it is emitted as the id "invalid", and the call logs
// one health.series.invalid_id WARN per code that had one, naming the code
// and never the id.
//
// Not parallel: captureLogs swaps the process-wide slog default.
func TestSeriesInvalidID(t *testing.T) {
	buf := captureLogs(t)
	codes := Codes{
		{Name: "connection_failing", Subject: "connection", Level: LevelWarning, Meaning: "m"},
		{Name: "store_full", Level: LevelProblem, Meaning: "m"},
	}
	configured := map[string][]string{"connection": {"github", "Owner/tok3n-one"}}
	active := []Condition{{Code: "connection_failing", ID: "Owner/tok3n-two"}, {Code: "store_full", ID: "Ignored/tok3n"}}

	got := codes.Series(active, configured)
	want := []Series{
		{Code: "connection_failing", ID: "github"},
		{Code: "connection_failing", ID: "invalid", Active: true},
		{Code: "store_full", Active: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Series() = %v, want %v", got, want)
	}
	out := buf.String()
	if n := strings.Count(out, "msg=health.series.invalid_id"); n != 1 {
		t.Errorf("logged %d health.series.invalid_id lines, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "level=WARN msg=health.series.invalid_id code=connection_failing") {
		t.Errorf("log = %q, want the WARN naming connection_failing", out)
	}
	if strings.Contains(out, "tok3n") {
		t.Errorf("log = %q, carries an id", out)
	}
}
