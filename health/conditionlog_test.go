package health

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

var logCodes = Codes{
	{Name: "store_full", Level: LevelProblem, Facts: []FactSpec{
		{Name: "in_use_bytes", Kind: FactNumber, Reading: true}, {Name: "max_bytes", Kind: FactNumber},
	}},
	{Name: "key_refused", Subject: "connection", Level: LevelWarning, Facts: []FactSpec{{Name: "reason", Kind: FactText}}},
}

func full(use, limit float64) Condition {
	c := Condition{Code: "store_full", Level: LevelProblem, Since: epoch.Add(-time.Minute)}
	c.Facts.SetNumber("in_use_bytes", use)
	c.Facts.SetNumber("max_bytes", limit)
	return c
}

func refusedKey(id, reason string) Condition {
	c := Condition{Code: "key_refused", ID: id, Level: LevelWarning}
	c.Facts.SetText("reason", Text(reason))
	return c
}

// lines answers what log wrote since the last call, each as its level, its
// event and its fields.
func lines(t *testing.T, log *bytes.Buffer) (out []map[string]any) {
	t.Helper()
	for d := json.NewDecoder(log); ; {
		var line map[string]any
		if err := d.Decode(&line); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		delete(line, "time")
		out = append(out, line)
	}
}

func newConditionLog(t *testing.T, o ConditionLogOptions) (*ConditionLog, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	o.Logger = slog.New(slog.NewJSONHandler(&log, nil))
	l, err := NewConditionLog(logCodes, o)
	if err != nil {
		t.Fatal(err)
	}
	return l, &log
}

func wantLines(t *testing.T, step string, got []map[string]any, want ...map[string]any) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: wrote\n%v\nwant\n%v", step, got, want)
	}
}

func TestConditionLog(t *testing.T) {
	c := useClock(t)
	l, log := newConditionLog(t, ConditionLogOptions{Detail: func(code string) string {
		return map[string]string{"store_full": "The store takes nothing more."}[code]
	}})
	said := func(level, event string, standing, stood, use, limit float64) map[string]any {
		return map[string]any{
			"level": level, "msg": event, "code": "store_full", "id": "", "condition_level": "problem", "standing": standing, "stood_seconds": stood,
			"detail": "The store takes nothing more.", "facts": map[string]any{"in_use_bytes": use, "max_bytes": limit},
		}
	}
	l.Record(nil)
	wantLines(t, "nothing is wrong", lines(t, log))
	l.Record([]Condition{full(9, 10)})
	wantLines(t, "it begins", lines(t, log), said("ERROR", "condition.state.began", 1, 60, 9, 10))
	c.advance(time.Hour)
	l.Record([]Condition{full(8, 10)})
	wantLines(t, "a reading moves", lines(t, log))
	l.Record([]Condition{full(7, 20)})
	wantLines(t, "another fact changes", lines(t, log), said("ERROR", "condition.state.changed", 1, 3660, 7, 20))
	c.advance(time.Hour)
	l.Record([]Condition{full(6, 20)})
	c.advance(time.Second)
	l.Record(nil)
	wantLines(t, "it ends", lines(t, log), said("INFO", "condition.state.ended", 0, 7261, 6, 20))
	l.Record(nil)
	wantLines(t, "it has ended", lines(t, log))
	l.Record([]Condition{full(9, 10)})
	if got := lines(t, log); len(got) != 1 || got[0]["msg"] != "condition.state.began" {
		t.Errorf("it begins anew: %v", got)
	}
}

// Two of one code are two conditions, and one that does not say since when it
// stands does since it was first there.
func TestConditionLogTellsInstancesApart(t *testing.T) {
	c := useClock(t)
	l, log := newConditionLog(t, ConditionLogOptions{})
	said := func(level, event, id string, standing, stood float64) map[string]any {
		return map[string]any{
			"level": level, "msg": event, "code": "key_refused", "id": id, "condition_level": "warning", "standing": standing, "stood_seconds": stood,
			"facts": map[string]any{"reason": "expired"},
		}
	}
	l.Record([]Condition{refusedKey("work", "expired"), refusedKey("home", "expired"), refusedKey("home", "twice")})
	wantLines(t, "both begin", lines(t, log), said("WARN", "condition.state.began", "home", 1, 0), said("WARN", "condition.state.began", "work", 1, 0))
	c.advance(30 * time.Second)
	l.Record([]Condition{refusedKey("work", "expired")})
	wantLines(t, "one ends", lines(t, log), said("INFO", "condition.state.ended", "home", 0, 30))
	c.advance(30 * time.Second)
	l.Record(nil)
	wantLines(t, "the other ends", lines(t, log), said("INFO", "condition.state.ended", "work", 0, 60))
}

// What could not be asked is not over, and what is there although its code could
// not be asked is there.
func TestConditionLogWhatNobodyCouldAsk(t *testing.T) {
	c := useClock(t)
	l, log := newConditionLog(t, ConditionLogOptions{})
	l.Record([]Condition{refusedKey("home", "expired")})
	lines(t, log)
	c.advance(time.Minute)
	l.Record([]Condition{full(9, 10)}, "key_refused", "store_full")
	if got := lines(t, log); len(got) != 1 || got[0]["code"] != "store_full" || got[0]["msg"] != "condition.state.began" {
		t.Errorf("while the keys cannot be asked: %v, want the full store alone", got)
	}
	c.advance(time.Minute)
	l.Record(nil, "store_full")
	if got := lines(t, log); len(got) != 1 || got[0]["code"] != "key_refused" || got[0]["msg"] != "condition.state.ended" || got[0]["stood_seconds"] != 120.0 {
		t.Errorf("once they can be asked again: %v, want the key's end after two minutes", got)
	}
}

func TestConditionLogRepeats(t *testing.T) {
	c := useClock(t)
	l, log := newConditionLog(t, ConditionLogOptions{Repeat: 5 * time.Minute})
	events := func() string {
		var out []string
		for _, line := range lines(t, log) {
			out = append(out, line["level"].(string)+" "+strings.TrimPrefix(line["msg"].(string), "condition.state."))
		}
		return strings.Join(out, ", ")
	}
	for i, step := range []struct {
		after time.Duration
		c     Condition
		want  string
	}{
		{0, full(9, 10), "ERROR began"},
		{5*time.Minute - 1, full(9, 10), ""},
		{1, full(8, 10), "INFO stands"},
		{4 * time.Minute, full(8, 11), "ERROR changed"},
		{4 * time.Minute, full(8, 11), ""}, // counted from the change
		{time.Minute, full(8, 11), "INFO stands"},
	} {
		c.advance(step.after)
		l.Record([]Condition{step.c})
		if got := events(); got != step.want {
			t.Errorf("step %d wrote %q, want %q", i, got, step.want)
		}
	}
}

func TestConditionLogLeavesOutWhatIsNoCondition(t *testing.T) {
	useClock(t)
	l, log := newConditionLog(t, ConditionLogOptions{})
	l.Record([]Condition{{Code: "nobody_knows", Level: LevelProblem}, refusedKey("/home/alice", "a\nb\u202ec")})
	got := lines(t, log)
	if len(got) != 1 || got[0]["id"] != "INVALID" {
		t.Fatalf("wrote %v, want the one of the list with its id left out", got)
	}
	if reason := got[0]["facts"].(map[string]any)["reason"].(string); strings.Contains(reason, "\u202e") {
		t.Errorf("the fact %q can turn the line around", reason)
	}
}

// The app keeps its facts, and may write into them afterwards.
func TestConditionLogKeepsFactsOfItsOwn(t *testing.T) {
	useClock(t)
	l, log := newConditionLog(t, ConditionLogOptions{})
	c := full(9, 10)
	l.Record([]Condition{c})
	lines(t, log)
	c.Facts.SetNumber("max_bytes", 20)
	l.Record([]Condition{c})
	if got := lines(t, log); len(got) != 1 || got[0]["msg"] != "condition.state.changed" {
		t.Errorf("wrote %v, want the change", got)
	}
}

// unlocked is a handler that finds the log's lock free while it writes.
type unlocked struct {
	slog.Handler
	t *testing.T
	l *ConditionLog
}

func (h *unlocked) Handle(context.Context, slog.Record) error {
	if !h.l.mu.TryLock() {
		h.t.Error("the lock is held while a line is written")
		return nil
	}
	h.l.mu.Unlock()
	return nil
}

// The app may set its logger after it has made the log, and that logger may do as it likes.
func TestConditionLogWritesToTheLoggerOfTheMoment(t *testing.T) {
	useClock(t)
	l, err := NewConditionLog(logCodes, ConditionLogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	l.Record([]Condition{full(9, 10)})
	if got := lines(t, &log); len(got) != 1 {
		t.Errorf("wrote %v to the logger that was set later, want one line", got)
	}
	slog.SetDefault(slog.New(&unlocked{Handler: slog.NewTextHandler(io.Discard, nil), t: t, l: l}))
	l.Record(nil)
}

func TestNewConditionLogRefusesANegativeRepeat(t *testing.T) {
	if _, err := NewConditionLog(logCodes, ConditionLogOptions{Repeat: -1}); err == nil || !strings.HasPrefix(err.Error(), "health: ") {
		t.Errorf("err = %v, want a refusal of health", err)
	}
}
