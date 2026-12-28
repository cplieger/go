package toasttest

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// The accounts and role the raise tests use.
const (
	alice  = "alice"
	bob    = "bob"
	admins = "admins"
)

// rig is a Harness over a file with a log capture and a registry, for
// the tests that call the raise entries.
type rig struct {
	t     *testing.T
	h     *Harness
	db    *sqlitestore.DB
	bound int
	clock *Clock
	log   *capture
	reg   *measure.Registry
	svc   *toast.Service
}

func newRig(t *testing.T, opts ...HarnessOption) *rig {
	t.Helper()
	return newRigOn(t, testdata.Table(), 0, opts...)
}

func newRigOn(t *testing.T, table *toast.Table, bound int, opts ...HarnessOption) *rig {
	t.Helper()
	return newRigAt(t, serviceStart, table, bound, opts...)
}

// newRigAt is newRigOn with its clock starting at start.
func newRigAt(t *testing.T, start time.Time, table *toast.Table, bound int, opts ...HarnessOption) *rig {
	t.Helper()
	clk := NewClock(start)
	r := &rig{t: t, clock: clk, log: newCapture(), db: newDB(t), bound: bound}
	r.h = r.harness(table, opts...)
	r.svc = r.h.Service()
	r.reg = measure.NewRegistry("fixture", measure.WithLogger(slog.New(slog.DiscardHandler)))
	for _, m := range r.svc.Metrics() {
		if err := r.reg.Register(m); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	return r
}

// newDB is a file with toast's tables, a copy of one made once: the race
// detector makes the tables slow to make.
func newDB(t *testing.T) *sqlitestore.DB {
	t.Helper()
	made.once.Do(func() {
		dir, err := os.MkdirTemp("", "toast")
		if err != nil {
			t.Fatal(err)
		}
		made.dir = dir
		set, err := sqlitestore.Create(t.Context(), config(dir))
		if err == nil {
			err = set.Close(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
	})
	set, err := sqlitestore.Open(t.Context(), config(storetest.Folder(t, made.dir)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close(context.WithoutCancel(t.Context())) })
	db, err := set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// made is the folder newDB copies.
var made struct {
	once sync.Once
	dir  string
}

func TestMain(m *testing.M) {
	code := m.Run()
	_ = os.RemoveAll(made.dir)
	os.Exit(code)
}

// config names toast's tables as the one part of a file in dir.
func config(dir string) sqlitestore.Config {
	return sqlitestore.Config{Dir: dir, Version: "1", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{toast.Part()}}}}
}

// harness builds a Harness over the rig's clock and store, as a process
// that starts on them; the rig's own Harness is the first.
func (r *rig) harness(table *toast.Table, opts ...HarnessOption) *Harness {
	r.t.Helper()
	members := WithConfig(func(cfg *toast.Config) {
		cfg.Members = func(_ context.Context, _ *sqlitestore.Tx, role string) ([]string, error) {
			if role == admins {
				return []string{alice, bob}, nil
			}
			return nil, nil
		}
	})
	bound := func(o *harnessOptions) { o.bound = r.bound }
	return NewHarness(r.t, table, r.clock, r.db, append([]HarnessOption{withLogger(r.log), members, bound}, opts...)...)
}

// commit runs fn in one app transaction.
func (r *rig) commit(fn func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error) {
	r.t.Helper()
	r.h.Commit(func(ctx context.Context, tx *sqlitestore.Tx) error { return fn(ctx, r.svc, tx) })
}

// raise commits each toast in one transaction.
func (r *rig) raise(ts ...toast.Toast) {
	r.t.Helper()
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		for _, t := range ts {
			if err := s.Raise(ctx, tx, t); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *rig) sync(kind string, present ...toast.Present) {
	r.t.Helper()
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.Sync(ctx, tx, kind, present)
	})
}

func (r *rig) closeSubject(subject string, cause toast.Cause) {
	r.t.Helper()
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.Close(ctx, tx, subject, cause)
	})
}

func (r *rig) closePrefix(prefix string, cause toast.Cause) {
	r.t.Helper()
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.ClosePrefix(ctx, tx, prefix, cause)
	})
}

// try runs fn in a save on toast's tables, and look in a read.
func (r *rig) try(fn func(tx *store.Tx) error) error {
	return save(r.t.Context(), r.db, r.clock, r.bound, fn)
}

func (r *rig) look(fn func(tx *store.Tx) error) error { return read(r.t.Context(), r.db, r.clock, fn) }

func save(ctx context.Context, db *sqlitestore.DB, clk *Clock, bound int, fn func(tx *store.Tx) error) error {
	return db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		t := store.In(ctx, tx, clk.Now, bound)
		if err := fn(t); err != nil {
			return err
		}
		return t.Told()
	})
}

func read(ctx context.Context, db *sqlitestore.DB, clk *Clock, fn func(tx *store.Tx) error) error {
	return db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return fn(store.In(ctx, tx, clk.Now, 0)) })
}

// update writes rows directly, as a test's setup.
func (r *rig) update(fn func(tx *store.Tx) error) {
	r.t.Helper()
	if err := r.try(fn); err != nil {
		r.t.Fatalf("Update: %v", err)
	}
}

func (r *rig) prefs(row store.Preferences) {
	r.t.Helper()
	r.update(func(tx *store.Tx) error { return tx.PutPreferences(&row) })
}

// rows answers every row of receiver, newest first.
func (r *rig) rows(receiver string) []store.Toast {
	r.t.Helper()
	var out []store.Toast
	err := r.look(func(tx *store.Tx) error {
		for from := ""; ; {
			page, next, err := tx.ToastsOf(receiver, store.Range{From: from, Limit: 100})
			if err != nil {
				return err
			}
			out = append(out, page...)
			if from = next; from == "" {
				return nil
			}
		}
	})
	if err != nil {
		r.t.Fatalf("ToastsOf: %v", err)
	}
	return out
}

// ofKind answers receiver's rows of kind, oldest first.
func (r *rig) ofKind(receiver, kind string) []store.Toast {
	r.t.Helper()
	var out []store.Toast
	for _, row := range r.rows(receiver) {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	slices.Reverse(out)
	return out
}

func (r *rig) toast(id string) store.Toast {
	r.t.Helper()
	var row store.Toast
	err := r.look(func(tx *store.Tx) error {
		var err error
		row, _, err = tx.Toast(id)
		return err
	})
	if err != nil {
		r.t.Fatalf("Toast: %v", err)
	}
	return row
}

func (r *rig) open(receiver, subject string) (store.Toast, bool) {
	r.t.Helper()
	var (
		row   store.Toast
		found bool
	)
	err := r.look(func(tx *store.Tx) error {
		var err error
		row, found, err = tx.OpenToast(receiver, subject)
		return err
	})
	if err != nil {
		r.t.Fatalf("OpenToast: %v", err)
	}
	return row, found
}

func (r *rig) window(id string) (store.Window, bool) {
	r.t.Helper()
	var (
		w     store.Window
		found bool
	)
	err := r.look(func(tx *store.Tx) error {
		var err error
		w, found, err = tx.Window(id)
		return err
	})
	if err != nil {
		r.t.Fatalf("Window: %v", err)
	}
	return w, found
}

func (r *rig) deliveries(toastID string) []store.Delivery {
	r.t.Helper()
	var ds []store.Delivery
	err := r.look(func(tx *store.Tx) error {
		var err error
		ds, err = tx.DeliveriesOf(toastID)
		return err
	})
	if err != nil {
		r.t.Fatalf("DeliveriesOf: %v", err)
	}
	return ds
}

// counter answers one series of a labelled counter family.
func (r *rig) counter(family, label string) float64 {
	r.t.Helper()
	fams, err := r.reg.Gather(r.t.Context())
	if err != nil {
		r.t.Fatalf("Gather: %v", err)
	}
	f, ok := measure.Find(fams, "fixture_"+family)
	if !ok {
		r.t.Fatalf("%s not gathered", family)
	}
	s, _ := f.Sample(label)
	return s.Value
}

// pushed marks rows as the delivery loop's decision would, so a test of
// the raise entries can stand for a push already sent.
func (r *rig) pushed(ids ...string) {
	r.t.Helper()
	r.update(func(tx *store.Tx) error {
		for _, id := range ids {
			if err := tx.PutPush(id, store.Push{State: toast.PushSent}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *rig) advance(d time.Duration) { r.clock.Advance(d) }

// offered reports the delivery loop's decision for a fresh row raised at the
// process start, when every page counts as open: offered for 10 seconds.
func offered(p store.Push) bool {
	return p.State == toast.PushOffered && p.HoldUntil.Equal(serviceStart.Add(10*time.Second))
}

// releaseFacts are a release member's facts in arr.
func releaseFacts(arr, series string) map[string]any {
	return map[string]any{"arr": arr, "arr_name": arr + " label", "series": series}
}

func release(kind, subject, arr, series string) toast.Toast {
	return toast.Toast{Kind: kind, Subject: subject, To: toast.Role(admins), Facts: releaseFacts(arr, series)}
}

func itemFailed(subject string) toast.Toast {
	return toast.Toast{Kind: testdata.KindItemFailed, Subject: subject, To: toast.Starter(alice), Facts: map[string]any{"item": subject}}
}

func itemStalled(subject, stage string) toast.Present {
	return toast.Present{Subject: subject, To: toast.Starter(alice), Facts: map[string]any{"item": subject, "stage": stage}}
}

func password(subject string) toast.Toast {
	return toast.Toast{Kind: testdata.KindPassword, Subject: subject, To: toast.Holder(alice), Facts: map[string]any{}}
}

// everything makes account's preferences the loudest preset.
func (r *rig) everything(account string) {
	r.prefs(store.Preferences{Account: account, Preset: testdata.PresetEverything})
}
