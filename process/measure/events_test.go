package measure

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// logRecords is a slog.Handler keeping every record it is handed.
type logRecords struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (*logRecords) Enabled(context.Context, slog.Level) bool { return true }

func (h *logRecords) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r.Clone())
	return nil
}

func (h *logRecords) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *logRecords) WithGroup(string) slog.Handler      { return h }

// only returns the one record with message msg, failing unless exactly one
// was logged.
func (h *logRecords) only(t *testing.T, msg string) slog.Record {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var got []slog.Record
	for _, r := range h.recs {
		if r.Message == msg {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		msgs := make([]string, len(h.recs))
		for i, r := range h.recs {
			msgs[i] = r.Level.String() + " " + r.Message
		}
		t.Fatalf("%d records with message %q, want 1; logged %q", len(got), msg, msgs)
	}
	return got[0]
}

// attrs returns r's attributes by key.
func attrs(r slog.Record) map[string]slog.Value {
	m := map[string]slog.Value{}
	r.Attrs(func(a slog.Attr) bool {
		m[a.Key] = a.Value
		return true
	})
	return m
}

// captureRecords points slog.Default at a recording handler for the test.
// captureDebugLogs registers the cleanup that restores slog and the log
// package; callers stay serial.
func captureRecords(t *testing.T) *logRecords {
	t.Helper()
	captureDebugLogs(t)
	h := &logRecords{}
	slog.SetDefault(slog.New(h))
	return h
}

// documentedEvents reads the event and level columns of the "Log events"
// table in docs/how-it-works.md, the list a log query or an alert keys on.
func documentedEvents(t *testing.T) map[string]string {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("docs", "how-it-works.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "\n## Log events\n")
	if !ok {
		t.Fatal(`docs/how-it-works.md has no "## Log events" section`)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	events := map[string]string{}
	for line := range strings.SplitSeq(section, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 4 || !strings.HasPrefix(strings.TrimSpace(cells[1]), "`") {
			continue
		}
		events[strings.Trim(strings.TrimSpace(cells[1]), "`")] = strings.TrimSpace(cells[2])
	}
	if len(events) == 0 {
		t.Fatal(`the "Log events" table lists no event`)
	}
	return events
}

// eventTrigger makes one call site log its event: through log when the site
// writes to a registry's logger, or to slog.Default, which the test captures.
type eventTrigger struct {
	event string
	site  string
	fire  func(t *testing.T, log *slog.Logger)
}

// switchedCollector registers a collector on a registry logging to log. Its
// runs fail until set(false): with a returned error when readErr, otherwise
// with a sample dropped for its wrong number of label values.
func switchedCollector(t *testing.T, log *slog.Logger, readErr bool) (c *Collector, scrape func(), set func(bad bool)) {
	var mu sync.Mutex
	bad := true
	d := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	c = NewCollector(func(_ context.Context, e *Emitter) error {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case bad && readErr:
			return errors.New("read failed")
		case bad:
			e.Emit(d, 1)
		default:
			e.Emit(d, 1, "v")
		}
		return nil
	}, d)
	r := NewRegistry("", WithLogger(log))
	r.MustRegister(c)
	scrape = func() { _, _ = r.Gather(t.Context()) }
	set = func(b bool) {
		mu.Lock()
		bad = b
		mu.Unlock()
	}
	return c, scrape, set
}

func failThenRecover(readErr bool) func(*testing.T, *slog.Logger) {
	return func(t *testing.T, log *slog.Logger) {
		_, scrape, set := switchedCollector(t, log, readErr)
		scrape()
		set(false)
		scrape()
	}
}

// eventTriggers names each event as docs/how-it-works.md "Log events" lists it.
var eventTriggers = []eventTrigger{
	{"measure.collector.problem_found", "collector problem", failThenRecover(false)},
	{"measure.collector.problem_cleared", "collector problem", failThenRecover(false)},
	{"measure.collector.read_failed", "collector read", failThenRecover(true)},
	{"measure.collector.read_recovered", "collector read", failThenRecover(true)},
	{"measure.metric.record_dropped", "inert metric", func(*testing.T, *slog.Logger) {
		NewCounter("bad name", "h", UnitCount).Inc()
	}},
	{"measure.label_value.sanitized", "labeled instrument", func(*testing.T, *slog.Logger) {
		NewLabeledCounter("c_total", "h", UnitCount, []string{"k"}).Inc("\xff")
	}},
	{"measure.label_value.sanitized", "info series", func(*testing.T, *slog.Logger) {
		NewInfo("build_info", "h", []string{"k"}).Set("\xff")
	}},
	{"measure.series.threshold_reached", "labeled instrument", func(*testing.T, *slog.Logger) {
		lc := NewLabeledCounter("c_total", "h", UnitCount, []string{"k"})
		for i := range cardinalityWarnThreshold {
			lc.Inc(fmt.Sprint(i))
		}
	}},
	{"measure.help.sanitized", "constructor", func(*testing.T, *slog.Logger) {
		NewCounter("c_total", "\xff", UnitCount)
	}},
	{"measure.process.collection_degraded", "process transition", func(*testing.T, *slog.Logger) {
		logProcTransition(procOKAll&^procOKCPU, time.Time{})
	}},
	{"measure.process.collection_recovered", "process transition", func(*testing.T, *slog.Logger) {
		logProcTransition(procOKAll, time.Now())
	}},
	{"measure.process.read_failed", "descriptor directory open", func(t *testing.T, _ *slog.Logger) {
		readOpenFDs(filepath.Join(t.TempDir(), "missing"), 0)
	}},
	{"measure.process.read_failed", "descriptor directory listing", func(t *testing.T, _ *slog.Logger) {
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		readOpenFDs(file, 0)
	}},
	{"measure.exposition.write_failed", "handler", func(_ *testing.T, log *slog.Logger) {
		NewRegistry("", WithLogger(log)).Handler()(&failWriter{}, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	}},
}

// TestLogEventsMatchTheDocs pins every call site's event name and level to
// the docs table, and every documented event to a call site that logs it.
func TestLogEventsMatchTheDocs(t *testing.T) {
	docs := documentedEvents(t)
	var fired []string
	for _, tr := range eventTriggers {
		fired = append(fired, tr.event)
		t.Run(tr.event+"/"+tr.site, func(t *testing.T) {
			level, ok := docs[tr.event]
			if !ok {
				t.Fatalf("%s is not in the docs table", tr.event)
			}
			h := captureRecords(t)
			tr.fire(t, slog.New(h))
			if got := h.only(t, tr.event).Level.String(); got != level {
				t.Errorf("%s logged at %s, the docs table says %s", tr.event, got, level)
			}
		})
	}
	for event := range docs {
		if !slices.Contains(fired, event) {
			t.Errorf("documented event %s has no trigger in this test", event)
		}
	}
}

// clearedAfter runs one failing scrape, calls age on the collector, then one
// succeeding scrape, and returns the duration the end event end carries.
func clearedAfter(t *testing.T, end string, readErr bool, age func(c *Collector)) time.Duration {
	t.Helper()
	h := &logRecords{}
	c, scrape, set := switchedCollector(t, slog.New(h), readErr)
	scrape()
	age(c)
	set(false)
	scrape()
	got, ok := attrs(h.only(t, end))["duration"]
	if !ok || got.Kind() != slog.KindDuration {
		t.Fatalf("%s duration = %v, want a time.Duration", end, got)
	}
	return got.Duration()
}

// TestEndLinesCarryTheStateDuration checks that each end of a standing state
// logs how long the state stood, from when it began.
func TestEndLinesCarryTheStateDuration(t *testing.T) {
	for _, tc := range []struct {
		end     string
		readErr bool
	}{
		{"measure.collector.problem_cleared", false},
		{"measure.collector.read_recovered", true},
	} {
		t.Run(tc.end, func(t *testing.T) {
			before := time.Now()
			d := clearedAfter(t, tc.end, tc.readErr, func(*Collector) {})
			if took := time.Since(before).Round(time.Millisecond); d < 0 || d > took {
				t.Errorf("duration = %v, want at most the %v the test took, in milliseconds", d, took)
			}
			hourAgo := func(c *Collector) {
				c.mu.Lock()
				defer c.mu.Unlock()
				for k := range c.active {
					c.active[k] = time.Now().Add(-time.Hour)
				}
			}
			if d := clearedAfter(t, tc.end, tc.readErr, hourAgo); d < time.Hour {
				t.Errorf("duration = %v, want at least the hour the state stood", d)
			}
		})
	}
	t.Run("measure.process.collection_recovered", func(t *testing.T) {
		h := captureRecords(t)
		logProcTransition(procOKAll, time.Now().Add(-time.Hour))
		got, ok := attrs(h.only(t, "measure.process.collection_recovered"))["duration"]
		if !ok || got.Kind() != slog.KindDuration || got.Duration() < time.Hour {
			t.Errorf("recovery duration = %v, want at least the hour the degradation stood", got)
		}
	})
}

// endSleep is how long slowEnds holds up the lines queued behind its first end line.
const endSleep = 200 * time.Millisecond

// slowEnds is a logRecords that sleeps endSleep on the first end line it is handed.
type slowEnds struct {
	logRecords
	slept bool
}

func (h *slowEnds) Handle(ctx context.Context, r slog.Record) error {
	if !h.slept && (r.Message == eventCollectorProblemCleared || r.Message == eventCollectorReadRecovered) {
		h.slept = true
		time.Sleep(endSleep)
	}
	return h.logRecords.Handle(ctx, r)
}

func (h *slowEnds) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *slowEnds) WithGroup(string) slog.Handler      { return h }

// TestEndDurationsIgnoreASlowHandler checks that every end line one scrape
// queues carries the duration at the scrape, not when a slow handler gets to it.
func TestEndDurationsIgnoreASlowHandler(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs []func(e *Emitter, d1, d2 *Desc) error // the last clears every problem the others raised
	}{
		{"two problems cleared", []func(e *Emitter, d1, d2 *Desc) error{
			func(e *Emitter, d1, d2 *Desc) error { e.Emit(d1, 1); e.Emit(d2, 1); return nil },
			func(e *Emitter, d1, d2 *Desc) error { e.Emit(d1, 1, "v"); e.Emit(d2, 1, "v"); return nil },
		}},
		{"read recovered beside a problem cleared", []func(e *Emitter, d1, d2 *Desc) error{
			func(e *Emitter, d1, _ *Desc) error { e.Emit(d1, 1); return nil },
			func(*Emitter, *Desc, *Desc) error { return errors.New("read failed") },
			func(e *Emitter, d1, _ *Desc) error { e.Emit(d1, 1, "v"); return nil },
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d1 := NewGaugeDesc("g1", "h", UnitNone, []string{"k"})
			d2 := NewGaugeDesc("g2", "h", UnitNone, []string{"k"})
			run := 0
			c := NewCollector(func(_ context.Context, e *Emitter) error { return tc.runs[run](e, d1, d2) }, d1, d2)
			h := &slowEnds{}
			r := NewRegistry("", WithLogger(slog.New(h)))
			r.MustRegister(c)
			for run = range tc.runs {
				_, _ = r.Gather(t.Context())
			}
			var durs []time.Duration
			for _, rec := range h.recs {
				if d, ok := attrs(rec)["duration"]; ok {
					durs = append(durs, d.Duration())
				}
			}
			if len(durs) != 2 || slices.Max(durs) >= endSleep/2 {
				t.Errorf("end durations = %v, want two, each under %v", durs, endSleep/2)
			}
		})
	}
}

// TestProcStateKeepsTheDegradationStart checks that a change of the failing
// set keeps the degradation's start, and a recovery hands it back and clears it.
func TestProcStateKeepsTheDegradationStart(t *testing.T) {
	s := procState{mask: procOKAll}
	start := time.Now().Add(-time.Hour)
	if _, began := s.transition(procOKAll&^procOKCPU, start); !began.IsZero() {
		t.Errorf("degraded edge began = %v, want zero", began)
	}
	if _, began := s.transition(procOKAll&^procOKRSS, time.Now()); !began.Equal(start) {
		t.Errorf("detail change began = %v, want the degradation's start %v", began, start)
	}
	if _, began := s.transition(procOKAll, time.Now()); !began.Equal(start) {
		t.Errorf("recovery began = %v, want the degradation's start %v", began, start)
	}
	if !s.since.IsZero() {
		t.Errorf("start after recovery = %v, want zero", s.since)
	}
}

// readFailedSite makes one process read log measure.process.read_failed,
// with the op and error_type it must carry; fire returns the path it read.
type readFailedSite struct {
	op, errorType string
	fire          func(t *testing.T) string
}

var readFailedSites = []readFailedSite{
	{"open", "not_exist", func(t *testing.T) string {
		missing := filepath.Join(t.TempDir(), "missing")
		readOpenFDs(missing, 0)
		return missing
	}},
	{"readdir", "other", func(t *testing.T) string {
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		readOpenFDs(file, 0)
		return file
	}},
}

// TestProcessReadFailedFields checks the Debug line names the path and the
// step, and classes the error instead of rendering it.
func TestProcessReadFailedFields(t *testing.T) {
	for _, site := range readFailedSites {
		t.Run(site.op, func(t *testing.T) {
			h := captureRecords(t)
			path := site.fire(t)
			a := attrs(h.only(t, "measure.process.read_failed"))
			if a["path"].String() != path || a["op"].String() != site.op || a["error_type"].String() != site.errorType {
				t.Errorf("read_failed fields = %v, want path %s, op %s, error_type %s", a, path, site.op, site.errorType)
			}
			if _, ok := a["error"]; ok {
				t.Errorf("read_failed carries error %v, want only its class", a["error"])
			}
		})
	}
}

// TestFailedReadLogsEachClassChange checks that a failed read logs again when
// its error's class changes, not when the same class repeats, that its
// recovery measures from the first failure, and that a later failure starts anew.
func TestFailedReadLogsEachClassChange(t *testing.T) {
	var mu sync.Mutex
	var cause error
	d := NewGaugeDesc("g", "h", UnitNone, nil)
	c := NewCollector(func(_ context.Context, e *Emitter) error {
		mu.Lock()
		defer mu.Unlock()
		e.Emit(d, 1)
		return cause
	}, d)
	h := &logRecords{}
	r := NewRegistry("", WithLogger(slog.New(h)))
	r.MustRegister(c)
	scrapeWith := func(err error) {
		mu.Lock()
		cause = err
		mu.Unlock()
		_, _ = r.Gather(t.Context())
	}
	scrapeWith(nil)
	scrapeWith(fmt.Errorf("read: %w", context.DeadlineExceeded))
	c.mu.Lock()
	for k := range c.active {
		c.active[k] = time.Now().Add(-time.Hour)
	}
	c.mu.Unlock()
	scrapeWith(fmt.Errorf("read again: %w", context.DeadlineExceeded))
	scrapeWith(errors.New("store read failed"))
	scrapeWith(nil)
	scrapeWith(errors.New("store read failed again"))

	var got []string
	for _, rec := range h.recs {
		a := attrs(rec)
		switch rec.Message {
		case "measure.collector.read_failed":
			got = append(got, rec.Message+" "+a["error_type"].String())
		case "measure.collector.read_recovered":
			got = append(got, rec.Message)
			if a["duration"].Duration() < time.Hour {
				t.Errorf("read_recovered duration = %v, want at least the hour since the first failure", a["duration"])
			}
		default:
			got = append(got, rec.Message)
		}
	}
	want := []string{
		"measure.collector.read_failed deadline",
		"measure.collector.read_failed other",
		"measure.collector.read_recovered",
		"measure.collector.read_failed other",
	}
	if !slices.Equal(got, want) {
		t.Errorf("logged %q, want %q", got, want)
	}
}

func TestErrorClass(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fs.ErrNotExist, "not_exist"},
		{&fs.PathError{Op: "open", Path: "/x", Err: fs.ErrPermission}, "permission"},
		{os.ErrDeadlineExceeded, "deadline"},
		{fmt.Errorf("write: %w", context.DeadlineExceeded), "deadline"},
		{context.Canceled, "canceled"},
		{errors.New("broken pipe"), "other"},
	} {
		if got := errorClass(tc.err); got != tc.want {
			t.Errorf("errorClass(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func init() {
	eventTriggers = append(eventTriggers, eventTrigger{"measure.process.read_failed", "proc file", func(t *testing.T, _ *slog.Logger) {
		readProcFile(filepath.Join(t.TempDir(), "missing"))
	}})
	readFailedSites = append(readFailedSites, readFailedSite{"read", "not_exist", func(t *testing.T) string {
		missing := filepath.Join(t.TempDir(), "missing")
		readProcFile(missing)
		return missing
	}})
}
