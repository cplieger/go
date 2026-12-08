package httpserver

import (
	"context"
	"log"
	"log/slog"
	"sync"
	"testing"
)

// TestCheckedCode covers the substitution and its diagnostic: a well-formed
// code passes through, a malformed one becomes InvalidErrorCode rather than
// being repaired into something no client contract contains, and the offender is
// reported once per process, not per request, which is where this runs.
// errcode's own tests pin the grammar itself.
//
// The package-level warnOnce is reset here so the assertion holds whichever
// tests ran before this one, and restored afterwards.
func TestCheckedCode(t *testing.T) {
	logCap := &captureMessages{}
	swapDefaultLogger(t, slog.New(logCap))
	malformedCodeWarn = warnOnce{}
	t.Cleanup(func() { malformedCodeWarn = warnOnce{} })

	if !InvalidErrorCode.Valid() {
		t.Errorf("InvalidErrorCode = %q, which is not a code: the substitute must itself be well-formed", InvalidErrorCode)
	}

	if got := checkedCode("rate_limited"); got != "rate_limited" {
		t.Errorf("checkedCode(rate_limited) = %q, want it unchanged", got)
	}
	if got := logCap.snapshot(); len(got) != 0 {
		t.Errorf("well-formed codes logged %d records, want none", len(got))
	}

	if got := checkedCode("rate limit exceeded"); got != InvalidErrorCode {
		t.Errorf("checkedCode(a sentence) = %q, want %q", got, InvalidErrorCode)
	}
	recs := logCap.snapshot()
	if len(recs) != 1 {
		t.Fatalf("got %d records for one malformed code, want 1", len(recs))
	}
	if recs[0].Level != slog.LevelWarn {
		t.Errorf("level = %v, want Warn", recs[0].Level)
	}
	attrs := map[string]any{}
	recs[0].Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	if attrs["code"] != "rate limit exceeded" {
		t.Errorf("code attr = %v, want the offending code verbatim (that is what makes it findable)", attrs["code"])
	}
	if attrs["replacement"] != string(InvalidErrorCode) {
		t.Errorf("replacement attr = %v, want %q", attrs["replacement"], InvalidErrorCode)
	}

	if got := checkedCode("another bad one"); got != InvalidErrorCode {
		t.Errorf("second malformed code = %q, want %q", got, InvalidErrorCode)
	}
	if got := logCap.snapshot(); len(got) != 1 {
		t.Errorf("got %d records after a second malformed code, want still 1 (bounded per process)", len(got))
	}
}

// TestWarnOnce pins that the bound is per INSTANCE, so one silenced diagnostic
// cannot silence an unrelated one.
func TestWarnOnce(t *testing.T) {
	logCap := &captureMessages{}
	swapDefaultLogger(t, slog.New(logCap))

	var w warnOnce
	w.warn("first")
	w.warn("second")

	var other warnOnce
	other.warn("other instance")

	var msgs []string
	for _, r := range logCap.snapshot() {
		msgs = append(msgs, r.Message)
	}
	if len(msgs) != 2 || msgs[0] != "first" || msgs[1] != "other instance" {
		t.Errorf("messages = %v, want [first, other instance]", msgs)
	}
}

// swapDefaultLogger is this package's copy of the three-global restore; the
// reason log's writer and flags travel with slog's is on helpers_test.go's
// swapDefaultLogger.
func swapDefaultLogger(t *testing.T, logger *slog.Logger) {
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(logger)
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
}

// captureMessages is a minimal concurrency-safe slog.Handler recording every
// record. The external test package has its own richer captureHandler; this one
// serves the internal package.
type captureMessages struct {
	mu      sync.Mutex
	records []slog.Record
}

func (*captureMessages) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureMessages) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

func (h *captureMessages) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureMessages) WithGroup(string) slog.Handler      { return h }

func (h *captureMessages) snapshot() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]slog.Record, len(h.records))
	copy(out, h.records)
	return out
}
