package toasttest

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

var serviceStart = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)

// flakyStore is a MemStore whose Update or View fails while its flag is set.
type flakyStore struct {
	*MemStore
	failUpdate atomic.Bool
	failView   atomic.Bool
	failed     atomic.Int64 // Updates refused
}

var errFlaky = errors.New("flaky store: unavailable")

func (f *flakyStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	if f.failUpdate.Load() {
		f.failed.Add(1)
		return errFlaky
	}
	return f.MemStore.Update(ctx, fn)
}

func (f *flakyStore) View(ctx context.Context, fn func(toast.Tx) error) error {
	if f.failView.Load() {
		return errFlaky
	}
	return f.MemStore.View(ctx, fn)
}

// logRecord is one captured log line: its level, message and attributes.
type logRecord struct {
	attrs map[string]string
	msg   string
	level slog.Level
}

// capture is a slog.Handler that keeps every line.
type capture struct {
	lines *[]logRecord
	mu    *sync.Mutex
}

func newCapture() *capture { return &capture{lines: &[]logRecord{}, mu: &sync.Mutex{}} }

func (*capture) Enabled(context.Context, slog.Level) bool { return true }
func (c *capture) WithAttrs([]slog.Attr) slog.Handler     { return c }
func (c *capture) WithGroup(string) slog.Handler          { return c }

func (c *capture) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{msg: r.Message, level: r.Level, attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	*c.lines = append(*c.lines, rec)
	return nil
}

// named answers the captured lines whose message is msg.
func (c *capture) named(msg string) []logRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []logRecord
	for _, r := range *c.lines {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

func withLogger(c *capture) HarnessOption {
	return WithConfig(func(cfg *toast.Config) { cfg.Logger = slog.New(c) })
}

func serverKey(t *testing.T, s toast.Store) (toast.ServerKeyRow, bool) {
	t.Helper()
	var (
		row   toast.ServerKeyRow
		found bool
	)
	if err := s.View(t.Context(), func(tx toast.Tx) error {
		var err error
		row, found, err = tx.ServerKey()
		return err
	}); err != nil {
		t.Fatalf("View: %v", err)
	}
	return row, found
}

// loopRecord is a testhook AddLoops that records each loop and answers the
// Harness's idle Beats.
type loopRecord struct {
	ids    []string
	leases []health.Lease
	beats  []*fakeBeat
	mu     sync.Mutex
}

func (r *loopRecord) add(specs []health.LoopSpec) ([]testhook.Beat, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	beats, err := idleLoops(specs)
	for i, sp := range specs {
		r.ids = append(r.ids, sp.ID)
		r.leases = append(r.leases, sp.Lease)
		r.beats = append(r.beats, beats[i].(*fakeBeat))
	}
	return beats, err
}

// newLoops answers a health.Loops over a Status of its own.
func newLoops(t *testing.T) (*health.Loops, *health.Status) {
	t.Helper()
	status := health.NewStatus(health.WithLogger(slog.New(slog.DiscardHandler)))
	loops, err := health.NewLoops(status, health.LoopsOptions{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("NewLoops: %v", err)
	}
	return loops, status
}

// baseConfig is a Config New accepts, adding its loops to a Loops of its own.
func baseConfig(t *testing.T) toast.Config {
	t.Helper()
	loops, _ := newLoops(t)
	return toast.Config{
		Table:        testdata.Table(),
		Store:        NewMemStore(0, NewClock(serviceStart).Now),
		Sealer:       testdata.Sealer(),
		Push:         toast.PushConfig{Contact: fixtureContact},
		Authorize:    testdata.NewRights().Authorize,
		Active:       func(context.Context, string) (bool, error) { return true, nil },
		Members:      func(context.Context, string) ([]string, error) { return nil, nil },
		FilterValues: testdata.NewOwners().FilterValues,
		Head:         func(context.Context) (uint64, error) { return 0, nil },
		Loops:        loops,
	}
}

// toastLoops are the ids of the loops New adds, in the order it adds them.
var toastLoops = []string{"toast_delivery", "toast_sender_1", "toast_sender_2", "toast_sender_3", "toast_sender_4", "toast_calendar"}

func TestNewAddsLoops(t *testing.T) {
	t.Run("each loop is in Config.Loops", func(t *testing.T) {
		cfg := baseConfig(t)
		if _, err := toast.New(cfg); err != nil {
			t.Fatalf("New: %v", err)
		}
		lease := health.Lease{Interval: time.Second, Cycles: 2}
		for _, id := range toastLoops {
			if _, err := cfg.Loops.Add(id, lease); err == nil || !strings.Contains(err.Error(), "twice") {
				t.Errorf("Add(%s) after New = %v, want health's refusal of a second Add", id, err)
			}
		}
		if _, err := cfg.Loops.Add("toast_other", lease); err != nil {
			t.Errorf("Add(toast_other) after New = %v, want nil", err)
		}
	})
	t.Run("each loop gets its lease", func(t *testing.T) {
		r := &loopRecord{}
		if _, err := testhook.New(baseConfig(t), testhook.Hooks{Clock: NewClock(serviceStart).m, AddLoops: r.add}); err != nil {
			t.Fatalf("testhook.New: %v", err)
		}
		if !slices.Equal(r.ids, toastLoops) {
			t.Errorf("loop ids = %v, want %v", r.ids, toastLoops)
		}
		sender := health.Lease{Interval: 5 * time.Second, Timeout: 15 * time.Second, Cycles: 2, Attempts: 1}
		wantLeases := []health.Lease{
			{Interval: 5 * time.Second, Timeout: 30 * time.Second, Cycles: 2, Attempts: 1},
			sender, sender, sender, sender,
			{Interval: time.Minute, Timeout: 30 * time.Second, Cycles: 2, Attempts: 1},
		}
		if !slices.Equal(r.leases, wantLeases) {
			t.Errorf("loop leases = %v, want %v", r.leases, wantLeases)
		}
	})
	t.Run("a New that fails on its config adds no loop", func(t *testing.T) {
		cfg := baseConfig(t)
		cfg.Table = nil
		if _, err := toast.New(cfg); !errors.Is(err, toast.ErrConfig) {
			t.Fatalf("New with a nil Table = %v, want ErrConfig", err)
		}
		lease := health.Lease{Interval: time.Second, Cycles: 2}
		for _, id := range toastLoops {
			if _, err := cfg.Loops.Add(id, lease); err != nil {
				t.Errorf("Add(%s) after a failed New = %v, want nil", id, err)
			}
		}
	})
	t.Run("an Add error makes New answer ErrConfig naming the loop", func(t *testing.T) {
		cfg := baseConfig(t)
		if _, err := cfg.Loops.Add("toast_sender_3", health.Lease{Interval: time.Second, Cycles: 2}); err != nil {
			t.Fatalf("Add: %v", err)
		}
		_, err := toast.New(cfg)
		if !errors.Is(err, toast.ErrConfig) || !strings.Contains(err.Error(), "toast_sender_3") {
			t.Errorf("New = %v, want ErrConfig naming toast_sender_3", err)
		}
	})
}

func TestNewRefusedLeavesLoops(t *testing.T) {
	lease := health.Lease{Interval: time.Second, Cycles: 2}
	t.Run("an id already taken", func(t *testing.T) {
		cfg := baseConfig(t)
		if _, err := cfg.Loops.Add("toast_calendar", lease); err != nil {
			t.Fatalf("Add: %v", err)
		}
		if _, err := toast.New(cfg); !errors.Is(err, toast.ErrConfig) || !strings.Contains(err.Error(), "toast_calendar") {
			t.Fatalf("New = %v, want ErrConfig naming toast_calendar", err)
		}
		others := make([]health.LoopSpec, 0, len(toastLoops)-1)
		for _, id := range toastLoops[:len(toastLoops)-1] {
			others = append(others, health.LoopSpec{ID: id, Lease: lease})
		}
		if _, err := cfg.Loops.AddAll(others...); err != nil {
			t.Errorf("AddAll of toast's other ids after a refused New = %v, want nil", err)
		}
	})
	t.Run("Run has begun", func(t *testing.T) {
		cfg := baseConfig(t)
		loops, status := newLoops(t)
		cfg.Loops = loops
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- loops.Run(ctx) }()
		defer func() {
			cancel()
			<-done
		}()
		eventually(t, "Loops.Run's first Set", status.Healthy)
		_, err := toast.New(cfg)
		if !errors.Is(err, toast.ErrConfig) || strings.Count(err.Error(), "after Run") != 1 {
			t.Errorf("New after Loops.Run = %v, want ErrConfig with health's after-Run refusal once", err)
		}
	})
}

func TestNewConfig(t *testing.T) {
	t.Run("every missing field is reported at once", func(t *testing.T) {
		_, err := toast.New(toast.Config{})
		if !errors.Is(err, toast.ErrConfig) {
			t.Fatalf("New(zero) = %v, want ErrConfig", err)
		}
		for _, field := range []string{"Table", "Store", "Sealer", "Authorize", "Active", "Head", "Loops", "Contact"} {
			if !strings.Contains(err.Error(), field) {
				t.Errorf("New(zero) = %q, missing %s", err, field)
			}
		}
	})
	t.Run("a table with filters needs FilterValues", func(t *testing.T) {
		cfg := baseConfig(t)
		cfg.FilterValues = nil
		if _, err := toast.New(cfg); !errors.Is(err, toast.ErrConfig) || !strings.Contains(err.Error(), "FilterValues") {
			t.Errorf("New = %v, want ErrConfig naming FilterValues", err)
		}
	})
	t.Run("a table with a Role kind needs Members", func(t *testing.T) {
		cfg := baseConfig(t)
		cfg.Members = nil
		if _, err := toast.New(cfg); !errors.Is(err, toast.ErrConfig) || !strings.Contains(err.Error(), "Members") {
			t.Errorf("New = %v, want ErrConfig naming Members", err)
		}
	})
	t.Run("a table CheckTable refuses", func(t *testing.T) {
		cfg := baseConfig(t)
		cfg.Table.Presets = nil
		if _, err := toast.New(cfg); !errors.Is(err, toast.ErrConfig) {
			t.Errorf("New = %v, want ErrConfig", err)
		}
	})
}

// TestNewRefusesFIPSOnly re-runs itself with GODEBUG=fips140=only, which
// the process reads only at start: webpush cannot send there, so New
// answers ErrConfig instead of a key open that retries forever.
func TestNewRefusesFIPSOnly(t *testing.T) {
	if os.Getenv("TOAST_FIPS_CHILD") == "1" {
		_, err := toast.New(baseConfig(t))
		msg := "<nil>"
		if err != nil {
			msg = err.Error()
		}
		fmt.Printf("NEW_CONFIG=%v\nNEW_ERR=%q\n", errors.Is(err, toast.ErrConfig), msg)
		return
	}
	// run answers the child's errors.Is(err, ErrConfig) and its error text.
	run := func(t *testing.T, godebug string) (isConfig bool, msg string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNewRefusesFIPSOnly$", "-test.count=1")
		cmd.Env = append(os.Environ(), "TOAST_FIPS_CHILD=1", "GODEBUG="+godebug)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child: %v\n%s", err, out)
		}
		line := func(key string) string {
			_, rest, ok := strings.Cut("\n"+string(out), "\n"+key+"=")
			if !ok {
				t.Fatalf("child printed no %s line:\n%s", key, out)
			}
			v, _, _ := strings.Cut(rest, "\n")
			return v
		}
		msg, err = strconv.Unquote(line("NEW_ERR"))
		if err != nil {
			t.Fatalf("child's NEW_ERR line: %v\n%s", err, out)
		}
		return line("NEW_CONFIG") == "true", msg
	}
	t.Run("fips140 only", func(t *testing.T) {
		isConfig, msg := run(t, "fips140=only")
		if !isConfig || !strings.Contains(msg, "fips140=only") {
			t.Errorf("New under fips140=only = %q (wraps ErrConfig %v), want ErrConfig naming fips140=only", msg, isConfig)
		}
	})
	t.Run("default", func(t *testing.T) {
		if _, msg := run(t, ""); msg != "<nil>" {
			t.Errorf("New by default = %q, want <nil>", msg)
		}
	})
}

func TestOnChangeAndRun(t *testing.T) {
	newService := func(t *testing.T) *toast.Service {
		t.Helper()
		s, err := toast.New(baseConfig(t))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return s
	}
	t.Run("a second OnChange answers ErrConfig", func(t *testing.T) {
		s := newService(t)
		if err := s.OnChange(func(string) {}); err != nil {
			t.Fatalf("OnChange: %v", err)
		}
		if err := s.OnChange(func(string) {}); !errors.Is(err, toast.ErrConfig) {
			t.Errorf("second OnChange = %v, want ErrConfig", err)
		}
	})
	t.Run("Run returns once ctx ends, and OnChange and Run after it answer ErrConfig", func(t *testing.T) {
		s := newService(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Run(ctx); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if err := s.OnChange(func(string) {}); !errors.Is(err, toast.ErrConfig) {
			t.Errorf("OnChange after Run = %v, want ErrConfig", err)
		}
		if err := s.Run(ctx); !errors.Is(err, toast.ErrConfig) {
			t.Errorf("second Run = %v, want ErrConfig", err)
		}
	})
	t.Run("Ready follows MarkReady", func(t *testing.T) {
		s := newService(t)
		if s.Ready() {
			t.Error("Ready before MarkReady")
		}
		s.MarkReady()
		if !s.Ready() {
			t.Error("not Ready after MarkReady")
		}
	})
}

func TestMetrics(t *testing.T) {
	newHarness := func(t *testing.T) (*measure.Registry, *flakyStore) {
		t.Helper()
		clk := NewClock(serviceStart)
		s := &flakyStore{MemStore: NewMemStore(0, clk.Now)}
		h := NewHarness(t, testdata.Table(), clk, s, s.Expire)
		reg := measure.NewRegistry("fixture", measure.WithLogger(slog.New(slog.DiscardHandler)))
		for _, m := range h.Service().Metrics() {
			if err := reg.Register(m); err != nil {
				t.Fatalf("Register: %v", err)
			}
		}
		return reg, s
	}
	gather := func(t *testing.T, reg *measure.Registry) []measure.Family {
		t.Helper()
		fams, err := reg.Gather(t.Context())
		if err != nil {
			t.Fatalf("Gather: %v", err)
		}
		return fams
	}
	t.Run("every labelled combination reads 0 before any raise", func(t *testing.T) {
		reg, _ := newHarness(t)
		fams := gather(t, reg)
		for name, values := range map[string][]string{
			"fixture_toast_raised_total":  {"critical", "important", "info"},
			"fixture_toast_dropped_total": {"unknown_kind", "subject", "fact_missing", "filter_value", "route", "receiver_rule", "bound"},
			"fixture_toast_push_total":    {"accepted", "retried", "failed", "expired", "pruned", "capped", "unauthorized"},
		} {
			f, ok := measure.Find(fams, name)
			if !ok {
				t.Errorf("%s not gathered", name)
				continue
			}
			if len(f.Samples) != len(values) {
				t.Errorf("%s has %d series, want %d", name, len(f.Samples), len(values))
			}
			for _, v := range values {
				if s, ok := f.Sample(v); !ok || s.Value != 0 {
					t.Errorf("%s{%s} = %v (present %v), want 0", name, v, s.Value, ok)
				}
			}
		}
		for _, name := range []string{"fixture_toast_delivery_deadline_timestamp_seconds", "fixture_toast_delivery_last_success_timestamp_seconds"} {
			if _, ok := measure.Find(fams, name); !ok {
				t.Errorf("%s not gathered", name)
			}
		}
	})
	subscriptions := func(t *testing.T, fams []measure.Family) []measure.Sample {
		t.Helper()
		f, ok := measure.Find(fams, "fixture_toast_subscriptions")
		if !ok {
			t.Fatal("fixture_toast_subscriptions not gathered")
		}
		return f.Samples
	}
	addSubscriptions := func(t *testing.T, s toast.Store, ids ...string) {
		t.Helper()
		if err := s.Update(t.Context(), func(tx toast.Tx) error {
			for _, id := range ids {
				if err := tx.PutSubscription(toast.SubscriptionRow{ID: id, Endpoint: "https://fcm.googleapis.com/fcm/send/" + id}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("Update: %v", err)
		}
	}
	t.Run("toast_subscriptions counts the stored subscriptions at a gather", func(t *testing.T) {
		reg, s := newHarness(t)
		addSubscriptions(t, s, "s1", "s2")
		if got := subscriptions(t, gather(t, reg)); len(got) != 1 || got[0].Value != 2 {
			t.Errorf("toast_subscriptions = %+v, want one sample of 2", got)
		}
		addSubscriptions(t, s, "s3")
		if got := subscriptions(t, gather(t, reg)); len(got) != 1 || got[0].Value != 3 {
			t.Errorf("toast_subscriptions after a third = %+v, want 3", got)
		}
	})
	t.Run("a failed read serves the last good count, and none before the first", func(t *testing.T) {
		reg, s := newHarness(t)
		read := func() []measure.Sample {
			fams, err := reg.Gather(t.Context())
			if err != nil {
				t.Fatalf("Gather: %v", err)
			}
			return subscriptions(t, fams)
		}
		addSubscriptions(t, s, "s1", "s2")
		s.failView.Store(true)
		if got := read(); len(got) != 0 {
			t.Errorf("toast_subscriptions before any good read = %+v, want no sample", got)
		}
		s.failView.Store(false)
		if got := read(); len(got) != 1 || got[0].Value != 2 {
			t.Fatalf("toast_subscriptions = %+v, want 2", got)
		}
		addSubscriptions(t, s, "s3")
		s.failView.Store(true)
		if got := read(); len(got) != 1 || got[0].Value != 2 {
			t.Errorf("toast_subscriptions on a failed read = %+v, want the last good 2", got)
		}
	})
}

func TestKey(t *testing.T) {
	t.Run("a first start makes a sealed P-256 pair and one sender over it", func(t *testing.T) {
		clk := NewClock(serviceStart)
		store := NewMemStore(0, clk.Now)
		f := &FakeSender{}
		NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f))
		row, found := serverKey(t, store)
		if !found {
			t.Fatal("no server key stored")
		}
		if len(row.Public) != 65 || row.Public[0] != 4 {
			t.Errorf("Public is %d bytes, want a 65-byte uncompressed point", len(row.Public))
		}
		plain, current, err := testdata.Sealer().OpenAtRest("toast/server-key", row.Private)
		if err != nil || !current || len(plain) != 32 {
			t.Errorf("OpenAtRest = %d bytes, current %v, %v; want 32 current bytes", len(plain), current, err)
		}
		if len(row.KeyID) != 32 || !row.CreatedAt.Equal(serviceStart) {
			t.Errorf("KeyID %q, CreatedAt %v; want 32 hex characters at the start", row.KeyID, row.CreatedAt)
		}
		if got, want := f.built(), []string{base64.RawURLEncoding.EncodeToString(row.Public)}; !slices.Equal(got, want) {
			t.Errorf("senders built over %v, want %v", got, want)
		}
	})
	t.Run("a restart opens the stored pair", func(t *testing.T) {
		clk := NewClock(serviceStart)
		store := NewMemStore(0, clk.Now)
		f := &FakeSender{}
		NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f))
		first, _ := serverKey(t, store)
		clk.Advance(time.Hour)
		NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f))
		if second, _ := serverKey(t, store); !same(first, second) {
			t.Errorf("the restart wrote the key %+v, want %+v kept", second, first)
		}
		if got := f.built(); len(got) != 2 || got[0] != got[1] {
			t.Errorf("senders built over %v, want the same key twice", got)
		}
	})
	t.Run("a key that no longer opens makes a new pair and ends every grant", func(t *testing.T) {
		testKeyReplaced(t)
	})
	t.Run("a key sealed under a previous key is sealed again in place", func(t *testing.T) {
		testKeyResealed(t)
	})
	t.Run("a subscription that no longer opens is deleted at the key open", func(t *testing.T) {
		testKeyUnopenable(t)
	})
	t.Run("a store error retries with backoff and logs the outage once", func(t *testing.T) {
		testKeyUnavailable(t)
	})
}

func testKeyReplaced(t *testing.T) {
	clk := NewClock(serviceStart)
	store := NewMemStore(0, clk.Now)
	f := &FakeSender{}
	NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f))
	old, _ := serverKey(t, store)
	stopped := serviceStart.Add(-time.Hour)
	if err := store.Update(t.Context(), func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(toast.InstallationRow{ID: inst1, Account: receiver1, StoppedAt: stopped}),
			tx.PutInstallation(toast.InstallationRow{ID: inst2, Account: receiver1}),
			tx.PutSubscription(toast.SubscriptionRow{ID: sub1, Account: receiver1, Installation: inst1, Endpoint: "https://fcm.googleapis.com/a"}),
			tx.PutSubscription(toast.SubscriptionRow{ID: sub2, Account: receiver1, Installation: inst2, Endpoint: "https://fcm.googleapis.com/b"}),
			tx.PutToast(toast.ToastRow{ID: toast1, Receiver: receiver1, Kind: testdata.KindImport, Subject: subjectA, State: toast.Open, Push: toast.Push{State: toast.PushSent}}),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending, NextAt: serviceStart}),
		)
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	clk.Advance(time.Minute)
	logs := newCapture()
	NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f), withLogger(logs),
		WithConfig(func(cfg *toast.Config) { cfg.Sealer = testdata.OtherSealer() }))
	row, _ := serverKey(t, store)
	if row.KeyID == old.KeyID {
		t.Error("the key id did not change")
	}
	if _, _, err := testdata.OtherSealer().OpenAtRest("toast/server-key", row.Private); err != nil {
		t.Errorf("the new key does not open under the new sealer: %v", err)
	}
	if got := f.built(); len(got) != 2 || got[1] != base64.RawURLEncoding.EncodeToString(row.Public) {
		t.Errorf("senders built over %v, want a second sender over the new key", got)
	}
	now := clk.Now()
	if err := store.View(t.Context(), func(tx toast.Tx) error {
		if n, err := tx.SubscriptionCount(); err != nil || n != 0 {
			t.Errorf("SubscriptionCount = %d, %v; want 0", n, err)
		}
		ds, err := tx.DeliveriesOf(toast1)
		if err != nil || len(ds) != 1 || ds[0].State != toast.DeliveryExpired || !ds[0].SettledAt.Equal(now) {
			t.Errorf("deliveries = %+v, %v; want one expired now", ds, err)
		}
		for _, id := range []string{inst1, inst2} {
			inst, found, err := tx.Installation(id)
			if err != nil || !found || !inst.EndedAt.Equal(now) {
				t.Errorf("installation %s = %+v (found %v, %v); want kept with ended_at now", id, inst, found, err)
			}
		}
		if inst, _, _ := tx.Installation(inst1); !inst.StoppedAt.Equal(stopped) {
			t.Errorf("the stop marker = %v, want %v kept", inst.StoppedAt, stopped)
		}
		return nil
	}); err != nil {
		t.Fatalf("View: %v", err)
	}
	lines := logs.named("toast.key.replaced")
	if len(lines) != 1 || lines[0].level != slog.LevelWarn || lines[0].attrs["subscriptions"] != "2" || lines[0].attrs["key_id"] != row.KeyID {
		t.Errorf("toast.key.replaced lines = %+v, want one warn with 2 subscriptions and the new key id", lines)
	}
}

func testKeyUnopenable(t *testing.T) {
	clk := NewClock(serviceStart)
	store := NewMemStore(0, clk.Now)
	NewHarness(t, testdata.Table(), clk, store, store.Expire)
	if err := store.Update(t.Context(), func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(toast.InstallationRow{ID: inst1, Account: receiver1}),
			tx.PutInstallation(toast.InstallationRow{ID: inst2, Account: receiver1}),
			tx.PutSubscription(toast.SubscriptionRow{ID: sub1, Account: receiver1, Installation: inst1, Endpoint: "https://fcm.googleapis.com/a"}),
			tx.PutSubscription(toast.SubscriptionRow{ID: sub2, Account: receiver1, Installation: inst2, Endpoint: "https://fcm.googleapis.com/b"}),
			tx.PutToast(toast.ToastRow{ID: toast1, Receiver: receiver1, Kind: testdata.KindImport, Subject: subjectA, State: toast.Open, Push: toast.Push{State: toast.PushSent}}),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending, NextAt: serviceStart.Add(time.Hour)}),
		)
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := store.markUnopenable(t.Context(), sub1); err != nil {
		t.Fatalf("markUnopenable: %v", err)
	}
	clk.Advance(time.Minute)
	logs := newCapture()
	NewHarness(t, testdata.Table(), clk, store, store.Expire, withLogger(logs))
	now := clk.Now()
	if err := store.View(t.Context(), func(tx toast.Tx) error {
		if n, err := tx.SubscriptionCount(); err != nil || n != 1 {
			t.Errorf("SubscriptionCount = %d, %v; want the one that opens", n, err)
		}
		ds, err := tx.DeliveriesOf(toast1)
		if err != nil || len(ds) != 1 || ds[0].State != toast.DeliveryExpired || !ds[0].SettledAt.Equal(now) {
			t.Errorf("deliveries = %+v, %v; want one expired now", ds, err)
		}
		if inst, found, err := tx.Installation(inst1); err != nil || !found || !inst.EndedAt.Equal(now) {
			t.Errorf("installation %s = %+v (found %v, %v); want kept with ended_at now", inst1, inst, found, err)
		}
		if inst, _, err := tx.Installation(inst2); err != nil || !inst.EndedAt.IsZero() {
			t.Errorf("installation %s = %+v, %v; want no ended_at", inst2, inst, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("View: %v", err)
	}
	if lines := logs.named("toast.subscription.unopenable"); len(lines) != 1 || lines[0].level != slog.LevelWarn || lines[0].attrs["count"] != "1" {
		t.Errorf("toast.subscription.unopenable lines = %+v, want one warn with count 1", lines)
	}
	if lines := logs.named("toast.key.replaced"); len(lines) != 0 {
		t.Errorf("toast.key.replaced lines = %+v, want none: the key opened", lines)
	}
}

func testKeyResealed(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	keys, err := sealed.OpenKeyFile(ctx, filepath.Join(dir, "sealing.key"))
	if err != nil {
		t.Fatalf("OpenKeyFile: %v", err)
	}
	t.Cleanup(func() { _ = keys.Close() })
	if err := keys.Create(ctx); err != nil {
		t.Fatalf("Create: %v", err)
	}
	clk := NewClock(serviceStart)
	store := NewMemStore(0, clk.Now)
	useKeys := WithConfig(func(cfg *toast.Config) { cfg.Sealer = keys.Sealer() })
	NewHarness(t, testdata.Table(), clk, store, store.Expire, useKeys)
	before, _ := serverKey(t, store)
	idle := sealed.ResealHook{
		Pending: func(context.Context, sealed.ResealInput) (sealed.ResealPending, error) {
			return sealed.ResealPending{}, nil
		},
		Reseal: func(context.Context, sealed.ResealInput) (int, error) { return 0, nil },
	}
	var stderr strings.Builder
	rotate := sealed.RotateInput{KeyFile: keys, Hooks: map[string]sealed.ResealHook{"fixture.idle": idle}}
	if code := sealed.RunRotateKey(ctx, rotate, nil, &strings.Builder{}, &stderr); code != 0 {
		t.Fatalf("RunRotateKey = %d: %s", code, stderr.String())
	}
	if _, current, err := keys.Sealer().OpenAtRest("toast/server-key", before.Private); err != nil || current {
		t.Fatalf("before the restart the key opens current %v, %v; want a stale open", current, err)
	}
	NewHarness(t, testdata.Table(), clk, store, store.Expire, useKeys)
	after, _ := serverKey(t, store)
	if after.Private == before.Private {
		t.Fatal("the key was not sealed again")
	}
	if _, current, err := keys.Sealer().OpenAtRest("toast/server-key", after.Private); err != nil || !current {
		t.Errorf("after the restart the key opens current %v, %v; want current", current, err)
	}
	if after.KeyID != before.KeyID || !slices.Equal(after.Public, before.Public) {
		t.Error("sealing again changed the key pair")
	}
}

func testKeyUnavailable(t *testing.T) {
	clk := NewClock(serviceStart)
	store := &flakyStore{MemStore: NewMemStore(0, clk.Now)}
	store.failUpdate.Store(true)
	logs := newCapture()
	f := &FakeSender{}
	h := NewHarness(t, testdata.Table(), clk, store, store.Expire, WithSender(f), withLogger(logs))
	if _, found := serverKey(t, store); found {
		t.Fatal("a key was stored through a failing store")
	}
	for range 63 {
		h.Advance(time.Second)
	}
	// The key's open and the delivery loop's pass each try at 0, 1, 3, 7,
	// 15, 31 and 61 s: the wait doubles from 1 s and is capped at 30 s, so
	// the next is at 91 s. The calendar passes at 0 and 60 s.
	if got := store.failed.Load(); got != 16 {
		t.Errorf("Updates in the first 63 s = %d, want 7 by the key, 7 by the delivery loop and 2 by the calendar", got)
	}
	if lines := logs.named("toast.store.unavailable"); len(lines) != 1 || lines[0].level != slog.LevelWarn {
		t.Errorf("toast.store.unavailable lines = %+v, want one warn line for the loop's outage", lines)
	}
	if lines := logs.named("toast.key.unavailable"); len(lines) != 1 || lines[0].level != slog.LevelError || lines[0].attrs["code"] != "store" {
		t.Errorf("toast.key.unavailable lines = %+v, want one error with code store", lines)
	}
	if lines := logs.named("toast.calendar.failing"); len(lines) != 1 || lines[0].level != slog.LevelWarn || lines[0].attrs["code"] != "store" {
		t.Errorf("toast.calendar.failing lines = %+v, want one warn line with code store for the calendar's two failed passes", lines)
	}
	store.failUpdate.Store(false)
	h.Advance(27 * time.Second)
	if _, found := serverKey(t, store); found {
		t.Error("the key opened before its 30 s backoff ended")
	}
	h.Advance(time.Second)
	row, found := serverKey(t, store)
	if !found {
		t.Fatal("the key did not open once the store recovered and the 30 s backoff passed")
	}
	if lines := logs.named("toast.key.ready"); len(lines) != 1 || lines[0].attrs["key_id"] != row.KeyID {
		t.Errorf("toast.key.ready lines = %+v, want one with the key id", lines)
	}
	if lines := logs.named("toast.store.available"); len(lines) != 1 || lines[0].attrs["duration_seconds"] == "" {
		t.Errorf("toast.store.available lines = %+v, want one with the outage's duration", lines)
	}
	if len(f.built()) != 1 {
		t.Errorf("senders built %d, want 1", len(f.built()))
	}
	if lines := logs.named("toast.calendar.working"); len(lines) != 0 {
		t.Errorf("toast.calendar.working lines = %+v before the calendar's next pass at 120 s, want none", lines)
	}
	h.Advance(29 * time.Second)
	if lines := logs.named("toast.calendar.working"); len(lines) != 1 || lines[0].attrs["duration_seconds"] != "120" {
		t.Errorf("toast.calendar.working lines = %+v, want one at 120 s with the 120 s the calendar failed", lines)
	}
}
