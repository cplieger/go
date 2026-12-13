package toasttest

import (
	"context"
	"iter"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
)

// storeMaker answers a new empty store with the given bound, reading its
// deadlines at now, and its expiry step.
type storeMaker = func(t *testing.T, bound int, now func() time.Time) (toast.Store, func(ctx context.Context) error)

// Store runs the store conformance suite against stores made by newStore,
// one new store per named case, with the given bound and the suite's clock
// as now. The suite runs the expiry step after each advance of its clock,
// reads Wake as soon as Update returns, and runs the cases on a clear
// report or a subscription that no longer opens only on a MemStore, since
// toast.Store has no call that causes either; docs/store.md lists what
// the cases check.
func Store(t *testing.T, newStore func(t *testing.T, bound int, now func() time.Time) (toast.Store, func(ctx context.Context) error)) {
	t.Helper()
	for _, c := range storeCases() {
		t.Run(c.name, func(t *testing.T) {
			clk := NewClock(suiteStart)
			s, expire := newStore(t, c.bound, clk.Now)
			c.run(&env{t: t, store: s, expire: expire, clock: clk})
		})
	}
}

type storeCase struct {
	run   func(e *env)
	name  string
	bound int
}

func storeCases() []storeCase {
	return slices.Concat(toastCases(), pushCases(), rowCases(), peopleCases(), clearCases())
}

// The fixture values the cases share.
const (
	receiver1 = "acc-1"
	receiver2 = "acc-2"
	receiver3 = "acc-3"
	subjectA  = "job:a"
	subjectB  = "job:b"
	kindA     = "kind.a"
	kindB     = "kind.b"
	kindFold  = "kind.fold"
	kindDig   = "kind.digest"
	toast1    = "toast-1"
	toast2    = "toast-2"
	toast3    = "toast-3"
	toast4    = "toast-4"
	sub1      = "sub-1"
	sub2      = "sub-2"
	sub3      = "sub-3"
	inst1     = "inst-1"
	inst2     = "inst-2"
	inst3     = "inst-3"
	window1   = "window-1"
	window2   = "window-2"
	window3   = "window-3"
	toast5    = "toast-5"
	keyID     = "key-1"
	custom    = "custom"
	standard  = "standard"
)

var suiteStart = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)

// env is one case's store and clock. Its helpers fail the case on a store
// error, so they run on the case's own goroutine.
type env struct {
	t      *testing.T
	store  toast.Store
	expire func(ctx context.Context) error
	clock  *Clock
}

func (e *env) update(fn func(toast.Tx) error) {
	e.t.Helper()
	if err := e.store.Update(e.t.Context(), fn); err != nil {
		e.t.Fatalf("Update: %v", err)
	}
}

func (e *env) view(fn func(toast.Tx) error) {
	e.t.Helper()
	if err := e.store.View(e.t.Context(), fn); err != nil {
		e.t.Fatalf("View: %v", err)
	}
}

// advance moves the suite's clock and runs the store's expiry step.
func (e *env) advance(d time.Duration) {
	e.t.Helper()
	e.clock.Advance(d)
	if err := e.expire(e.t.Context()); err != nil {
		e.t.Fatalf("expiry step: %v", err)
	}
}

// open answers an undecided open row raised now.
func (e *env) open(id, receiver, subject string) toast.ToastRow {
	now := e.clock.Now()
	return toast.ToastRow{
		RaisedAt: now, UpdatedAt: now, ID: id, Receiver: receiver, Kind: kindA, Subject: subject,
		Push: toast.Push{State: toast.PushNew}, State: toast.Open,
	}
}

// closed answers row closed now.
func (e *env) closed(row toast.ToastRow) toast.ToastRow { //nolint:gocritic // hugeParam: rows travel by value, as toast.Tx takes them
	row.State, row.Cause, row.ClosedAt = toast.Closed, toast.CauseResolved, e.clock.Now()
	return row
}

func (e *env) putToasts(rows ...toast.ToastRow) {
	e.t.Helper()
	e.update(func(tx toast.Tx) error {
		for i := range rows {
			if err := tx.PutToast(rows[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *env) readToast(id string) (toast.ToastRow, bool) {
	e.t.Helper()
	var (
		r  toast.ToastRow
		ok bool
	)
	e.view(func(tx toast.Tx) error {
		var err error
		r, ok, err = tx.Toast(id)
		return err
	})
	return r, ok
}

// quiet empties Wake and Changed.
func (e *env) quiet() {
	e.woke()
	e.store.Changed()
}

func (e *env) woke() bool {
	select {
	case <-e.store.Wake():
		return true
	default:
		return false
	}
}

// read answers fn's answer in a View.
func read[T any](e *env, fn func(toast.Tx) (T, error)) T {
	e.t.Helper()
	var out T
	e.view(func(tx toast.Tx) error {
		var err error
		out, err = fn(tx)
		return err
	})
	return out
}

func collect[R any](seq iter.Seq2[R, error]) ([]R, error) {
	var out []R
	for r, err := range seq {
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

func ids(rows []toast.ToastRow) []string {
	out := make([]string, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return out
}

// same reports whether a and b hold the same values, reading every time as
// an instant and an empty map or slice as nil, since a store answers its
// own encoding of both.
func same(a, b any) bool {
	return reflect.DeepEqual(canon(reflect.ValueOf(a)).Interface(), canon(reflect.ValueOf(b)).Interface())
}

var timeType = reflect.TypeFor[time.Time]()

func canon(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == timeType {
			at, _ := reflect.TypeAssert[time.Time](v)
			return reflect.ValueOf(at.UTC())
		}
		out := reflect.New(v.Type()).Elem()
		for i := range v.NumField() {
			out.Field(i).Set(canon(v.Field(i)))
		}
		return out
	case reflect.Map, reflect.Slice:
		if v.Len() == 0 {
			return reflect.Zero(v.Type())
		}
		return canonElems(v)
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(canon(v.Elem()))
		return out
	default:
		return v
	}
}

func canonElems(v reflect.Value) reflect.Value {
	if v.Kind() == reflect.Slice {
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(canon(v.Index(i)))
		}
		return out
	}
	out := reflect.MakeMapWithSize(v.Type(), v.Len())
	for it := v.MapRange(); it.Next(); {
		out.SetMapIndex(it.Key(), canon(it.Value()))
	}
	return out
}
