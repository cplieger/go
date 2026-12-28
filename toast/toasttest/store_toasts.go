package toasttest

import (
	"errors"
	"slices"
	"time"

	"github.com/cplieger/go/toast"
)

func toastCases() []storeCase {
	return slices.Concat([]storeCase{
		{name: "a toast row keeps every field", run: toastRoundTrip},
		{name: "a PutToast of a stored id replaces the row", run: toastReplace},
		{name: "a quiet row reads back quiet everywhere and a rewrite without the mark clears it", run: toastQuiet},
		{name: "the open index holds one open row per receiver and subject", run: openIndex},
		{name: "LastToast answers the newest raise open or closed", run: lastToast},
		{name: "ToastsBySubject answers every receiver's rows of the subject", run: toastsBySubject},
		{name: "ToastsOf pages newest first", run: toastsOf},
		{name: "Undecided answers open new rows oldest Rev first", run: undecided},
		{name: "OpenToastsByPrefix pages in subject then receiver order past rows left open", run: prefixLeftOpen},
		{name: "OpenToastsByPrefix pages past rows closed between pages", run: prefixClosed},
		{name: "the bound refuses only a new unlocked row past it", bound: 2, run: bound},
		{name: "the bound counts closed rows until their expiry", bound: 1, run: boundClosed},
	}, dueCases())
}

func dueCases() []storeCase {
	reads := dueReads()
	cases := make([]storeCase, 0, 2*len(reads))
	for _, d := range reads {
		cases = append(cases,
			storeCase{name: d.name + " answers due rows in time order", run: func(e *env) { dueOrder(e, d) }},
			storeCase{name: d.name + " drops a row its state no longer holds", run: func(e *env) { dueMoved(e, d) }},
		)
	}
	return cases
}

func toastRoundTrip(e *env) {
	at := e.clock.Now()
	want := toast.ToastRow{
		RaisedAt: at, UpdatedAt: at.Add(time.Minute), ClosedAt: at.Add(2 * time.Minute), ExpiresAt: at.Add(4 * time.Hour),
		Facts: map[string]any{"name": "nightly", "count": int64(3), "late": true, "at": at.Add(-time.Hour)},
		ID:    toast1, Receiver: receiver1, Kind: kindA, Subject: subjectA, Route: "/jobs/a", Fold: toast2, Window: window1,
		Push:   toast.Push{HoldUntil: at.Add(30 * time.Second), State: toast.PushHeld},
		Grants: []string{sub1, sub2}, Seq: 7, State: toast.Closed, Cause: toast.CauseSuperseded,
		Devices: toast.DevicesCurrent, Locked: true, Quiet: true,
	}
	e.putToasts(want)
	got, ok := e.readToast(toast1)
	if !ok {
		e.t.Fatal("Toast answers no row after PutToast")
	}
	if got.Rev == 0 {
		e.t.Error("Rev is 0 after PutToast")
	}
	want.Rev = got.Rev
	if !same(got, want) {
		e.t.Errorf("Toast = %+v, want %+v", got, want)
	}
	if _, ok := e.readToast(toast2); ok {
		e.t.Error("Toast answers a row for an id never written")
	}
}

func toastReplace(e *env) {
	e.putToasts(e.open(toast1, receiver1, subjectA))
	next := e.open(toast1, receiver1, subjectA)
	next.Kind, next.Facts = kindB, map[string]any{"n": int64(2)}
	e.putToasts(next)
	got, _ := e.readToast(toast1)
	if got.Kind != kindB || got.Facts["n"] != int64(2) {
		e.t.Errorf("Toast = kind %q facts %v, want the second write's", got.Kind, got.Facts)
	}
	rows := read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return collect(tx.ToastsBySubject(subjectA)) })
	if len(rows) != 1 {
		e.t.Errorf("ToastsBySubject answers %d rows, want the one replaced", len(rows))
	}
}

func openIndex(e *env) {
	first := e.open(toast1, receiver1, subjectA)
	e.putToasts(first, e.open(toast2, receiver2, subjectA))
	err := e.store.Update(e.t.Context(), func(tx toast.Tx) error {
		return tx.PutToast(e.open(toast3, receiver1, subjectA))
	})
	if err == nil {
		e.t.Error("a second open row on one receiver and subject was written")
	}
	openOf := func() string {
		return read(e, func(tx toast.Tx) (string, error) {
			r, _, err := tx.OpenToast(receiver1, subjectA)
			return r.ID, err
		})
	}
	if got := openOf(); got != toast1 {
		e.t.Errorf("OpenToast = %q, want %q", got, toast1)
	}
	e.putToasts(e.closed(first), e.open(toast3, receiver1, subjectA))
	if got := openOf(); got != toast3 {
		e.t.Errorf("OpenToast after the close = %q, want %q", got, toast3)
	}
	if got := read(e, func(tx toast.Tx) (bool, error) {
		_, ok, err := tx.OpenToast(receiver3, subjectA)
		return ok, err
	}); got {
		e.t.Error("OpenToast answers a row for a receiver with none")
	}
}

func lastToast(e *env) {
	first := e.open(toast1, receiver1, subjectA)
	e.putToasts(e.closed(first))
	e.clock.Advance(time.Minute)
	second := e.open(toast2, receiver1, subjectA)
	e.putToasts(second)
	e.clock.Advance(time.Minute)
	e.putToasts(e.open(toast3, receiver1, subjectB), e.open(toast4, receiver2, subjectA))
	last := func(receiver string) string {
		return read(e, func(tx toast.Tx) (string, error) {
			r, _, err := tx.LastToast(receiver, subjectA)
			return r.ID, err
		})
	}
	if got := last(receiver1); got != toast2 {
		e.t.Errorf("LastToast = %q, want the open %q", got, toast2)
	}
	e.putToasts(e.closed(second))
	if got := last(receiver1); got != toast2 {
		e.t.Errorf("LastToast after its close = %q, want %q", got, toast2)
	}
	if got := last(receiver3); got != "" {
		e.t.Errorf("LastToast for a receiver with none = %q, want no row", got)
	}
}

func toastsBySubject(e *env) {
	e.putToasts(e.closed(e.open(toast1, receiver1, subjectA)), e.open(toast2, receiver2, subjectA), e.open(toast3, receiver1, subjectB))
	rows := read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return collect(tx.ToastsBySubject(subjectA)) })
	got := ids(rows)
	slices.Sort(got)
	if want := []string{toast1, toast2}; !slices.Equal(got, want) {
		e.t.Errorf("ToastsBySubject = %v, want %v", got, want)
	}
}

func toastsOf(e *env) {
	for i, id := range []string{toast1, toast2, toast3, toast4, toast5} {
		row := e.open(id, receiver1, "job:"+id)
		if i == 1 {
			row = e.closed(row)
		}
		e.putToasts(row)
		e.clock.Advance(time.Minute)
	}
	e.putToasts(e.open("toast-6", receiver2, subjectA))
	got, last := pages(e, toast.Range{Limit: 2})
	want := [][]string{{toast5, toast4}, {toast3, toast2}, {toast1}}
	if !slices.EqualFunc(got, want, slices.Equal) || last != "" {
		e.t.Errorf("ToastsOf pages = %v ending at %q, want %v ending at \"\"", got, last, want)
	}
	got, _ = pages(e, toast.Range{Limit: 10, OpenOnly: true})
	if want := [][]string{{toast5, toast4, toast3, toast1}}; !slices.EqualFunc(got, want, slices.Equal) {
		e.t.Errorf("ToastsOf OpenOnly = %v, want %v", got, want)
	}
}

// pages reads receiver1's toasts page by page, each in its own View, and
// answers the pages' ids and the last page's next position.
func pages(e *env, r toast.Range) (out [][]string, next string) {
	for range 10 {
		var rows []toast.ToastRow
		e.view(func(tx toast.Tx) error {
			var err error
			rows, next, err = tx.ToastsOf(receiver1, r)
			return err
		})
		out = append(out, ids(rows))
		if next == "" {
			return out, next
		}
		r.From = next
	}
	e.t.Fatal("ToastsOf answered a next position past 10 pages")
	return nil, ""
}

func undecided(e *env) {
	e.putToasts(e.open(toast1, receiver1, subjectA))
	e.putToasts(e.open(toast2, receiver2, subjectA))
	sent := e.open(toast3, receiver1, subjectB)
	sent.Push.State = toast.PushSent
	e.putToasts(sent, e.closed(e.open(toast4, receiver2, subjectB)))
	e.putToasts(e.open(toast1, receiver1, subjectA))
	got := ids(read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return tx.Undecided(10) }))
	if want := []string{toast2, toast1}; !slices.Equal(got, want) {
		e.t.Errorf("Undecided = %v, want %v", got, want)
	}
	got = ids(read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return tx.Undecided(1) }))
	if want := []string{toast2}; !slices.Equal(got, want) {
		e.t.Errorf("Undecided(1) = %v, want %v", got, want)
	}
}

// prefixRows writes open rows under entry:12: for two receivers, and rows
// a prefix read must skip: a longer number, a closed row and another
// subject. It answers the open rows under the prefix in their order.
func prefixRows(e *env) []string {
	want := make([]toast.ToastRow, 0, 6)
	for _, s := range []string{"entry:12:a", "entry:12:b", "entry:12:c"} {
		for _, r := range []string{receiver1, receiver2} {
			want = append(want, e.open(s+"|"+r, r, s))
		}
	}
	rows := append(slices.Clone(want),
		e.open("entry:123:x", receiver1, "entry:123:x"),
		e.closed(e.open("entry:12:d", receiver1, "entry:12:d")),
		e.open(subjectA, receiver1, subjectA),
	)
	slices.Reverse(rows)
	e.putToasts(rows...)
	return ids(want)
}

func prefixPages(e *env, between func(page []toast.ToastRow)) []string {
	var (
		got  []string
		from string
	)
	for range 10 {
		var rows []toast.ToastRow
		e.view(func(tx toast.Tx) error {
			var err error
			rows, from, err = tx.OpenToastsByPrefix("entry:12:", from, 2)
			return err
		})
		got = append(got, ids(rows)...)
		if from == "" {
			return got
		}
		between(rows)
	}
	e.t.Fatal("OpenToastsByPrefix answered a next position past 10 pages")
	return nil
}

func prefixLeftOpen(e *env) {
	want := prefixRows(e)
	if got := prefixPages(e, func([]toast.ToastRow) {}); !slices.Equal(got, want) {
		e.t.Errorf("OpenToastsByPrefix = %v, want %v", got, want)
	}
}

func prefixClosed(e *env) {
	want := prefixRows(e)
	got := prefixPages(e, func(page []toast.ToastRow) {
		for i := range page {
			e.putToasts(e.closed(page[i]))
		}
	})
	if !slices.Equal(got, want) {
		e.t.Errorf("OpenToastsByPrefix with each page closed = %v, want %v", got, want)
	}
}

func bound(e *env) {
	first := e.open(toast1, receiver1, subjectA)
	e.putToasts(first, e.open(toast2, receiver1, subjectB))
	var past, rewrite, locked, other, after error
	e.update(func(tx toast.Tx) error {
		past = tx.PutToast(e.open(toast3, receiver1, "job:c"))
		rewrite = tx.PutToast(first)
		row := e.open(toast4, receiver1, "job:d")
		row.Locked = true
		locked = tx.PutToast(row)
		other = tx.PutToast(e.open(toast5, receiver2, subjectA))
		after = tx.PutToast(e.closed(first))
		return nil
	})
	if !errors.Is(past, toast.ErrBound) {
		e.t.Errorf("PutToast past the bound = %v, want ErrBound", past)
	}
	for name, err := range map[string]error{"a rewrite": rewrite, "a locked row": locked, "another receiver": other, "a write after the refusal": after} {
		if err != nil {
			e.t.Errorf("PutToast of %s = %v, want nil", name, err)
		}
	}
	if _, ok := e.readToast(toast3); ok {
		e.t.Error("the refused row is stored")
	}
	if _, ok := e.readToast(toast4); !ok {
		e.t.Error("the locked row is missing")
	}
}

func boundClosed(e *env) {
	e.putToasts(e.closed(e.open(toast1, receiver1, subjectA)))
	put := func() error {
		return e.store.Update(e.t.Context(), func(tx toast.Tx) error { return tx.PutToast(e.open(toast2, receiver1, subjectB)) })
	}
	if err := put(); !errors.Is(err, toast.ErrBound) {
		e.t.Errorf("PutToast beside a closed row at the bound = %v, want ErrBound", err)
	}
	e.advance(closedToastLife + time.Second)
	if err := put(); err != nil {
		e.t.Errorf("PutToast after the closed row expired = %v, want nil", err)
	}
}

// dueRead is one of the reads that answer open rows due before a time.
type dueRead struct {
	read      func(tx toast.Tx, before time.Time, limit int) ([]toast.ToastRow, error)
	due       func(r *toast.ToastRow, at time.Time) // makes r due at at
	name      string
	pushMoves bool // a PutPush to PushSent takes the row out
}

func dueReads() []dueRead {
	pushAt := func(s toast.PushState) func(*toast.ToastRow, time.Time) {
		return func(r *toast.ToastRow, at time.Time) { r.Push = toast.Push{HoldUntil: at, State: s} }
	}
	return []dueRead{
		{name: "HeldDue of a held row", read: toast.Tx.HeldDue, due: pushAt(toast.PushHeld), pushMoves: true},
		{name: "HeldDue of an offered row", read: toast.Tx.HeldDue, due: pushAt(toast.PushOffered), pushMoves: true},
		{name: "CappedDue", read: toast.Tx.CappedDue, due: pushAt(toast.PushCapped), pushMoves: true},
		{name: "ExpiringToasts", read: toast.Tx.ExpiringToasts, due: func(r *toast.ToastRow, at time.Time) { r.ExpiresAt = at }},
	}
}

func (e *env) dueRow(d dueRead, id, subject string, after time.Duration) toast.ToastRow {
	r := e.open(id, receiver1, subject)
	d.due(&r, e.clock.Now().Add(after))
	return r
}

func dueOrder(e *env, d dueRead) {
	e.putToasts(
		e.dueRow(d, toast1, "job:1", 3*time.Minute),
		e.dueRow(d, toast2, "job:2", time.Minute),
		e.dueRow(d, toast3, "job:3", 2*time.Minute),
		e.dueRow(d, toast4, "job:4", 5*time.Minute),
		e.closed(e.dueRow(d, toast5, "job:5", time.Minute)),
		e.open("toast-6", receiver1, "job:6"),
	)
	at := e.clock.Now()
	due := func(before time.Time, limit int) []string {
		return ids(read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return d.read(tx, before, limit) }))
	}
	if got, want := due(at.Add(4*time.Minute), 10), []string{toast2, toast3, toast1}; !slices.Equal(got, want) {
		e.t.Errorf("%s = %v, want %v", d.name, got, want)
	}
	if got, want := due(at.Add(4*time.Minute), 2), []string{toast2, toast3}; !slices.Equal(got, want) {
		e.t.Errorf("%s with limit 2 = %v, want %v", d.name, got, want)
	}
	if got := due(at.Add(time.Minute), 10); len(got) != 0 {
		e.t.Errorf("%s before the earliest time = %v, want none", d.name, got)
	}
}

func dueMoved(e *env, d dueRead) {
	e.putToasts(
		e.dueRow(d, toast1, "job:1", time.Minute),
		e.dueRow(d, toast2, "job:2", time.Minute),
		e.dueRow(d, toast3, "job:3", time.Minute),
	)
	e.update(func(tx toast.Tx) error {
		if d.pushMoves {
			if err := tx.PutPush(toast1, toast.Push{State: toast.PushSent}); err != nil {
				return err
			}
		}
		if err := tx.PutToast(e.open(toast2, receiver1, "job:2")); err != nil {
			return err
		}
		return tx.PutToast(e.closed(e.dueRow(d, toast3, "job:3", time.Minute)))
	})
	want := []string{}
	if !d.pushMoves {
		want = []string{toast1}
	}
	got := ids(read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return d.read(tx, e.clock.Now().Add(time.Hour), 10) }))
	if !slices.Equal(got, want) {
		e.t.Errorf("%s after a PutPush, a replace and a close = %v, want %v", d.name, got, want)
	}
}

func toastQuiet(e *env) {
	row := e.open(toast1, receiver1, subjectA)
	row.Quiet = true
	e.putToasts(row)
	e.view(func(tx toast.Tx) error {
		open, _, err := tx.OpenToast(receiver1, subjectA)
		if err != nil {
			return err
		}
		page, _, err := tx.ToastsOf(receiver1, toast.Range{Limit: 10})
		if err != nil {
			return err
		}
		if !open.Quiet || len(page) != 1 || !page[0].Quiet {
			e.t.Errorf("OpenToast quiet %v, ToastsOf %+v; want the mark on both", open.Quiet, page)
		}
		return nil
	})
	row.Quiet = false
	e.putToasts(row)
	if got, _ := e.readToast(toast1); got.Quiet {
		e.t.Error("a rewrite without the mark kept it")
	}
}
