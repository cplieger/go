package toasttest

import (
	"errors"
	"iter"
	"slices"
	"sync"

	"github.com/cplieger/go/toast"
)

func pushCases() []storeCase {
	return []storeCase{
		{name: "Rev is one stamp per transaction and rises at each", run: revStamp},
		{name: "PutPush keeps Rev and adds nothing to Changed or Wake", run: putPushQuiet},
		{name: "PutPush on an id with no row answers ErrNoToast and leaves the transaction usable", run: putPushMissing},
		{name: "Changed names each written receiver once and forgets", run: changedOnce},
		{name: "Wake is one slot sent after a PutToast commit", run: wakeOneSlot},
		{name: "a commit of only PutCursorAndCheckpoint sends one wake and leaves Changed empty", run: wakeCheckpoint},
		{name: "a failed Update writes nothing and sends nothing", run: failedUpdate},
		{name: "a replace started between the decision's read and its write is decided again", run: replaceBetween},
		{name: "In of the store's own Update writes in that transaction", run: inOwnUpdate},
		{name: "an iterator used after its fn returns fails", run: iteratorAfterFn},
	}
}

func (e *env) rev(id string) uint64 {
	e.t.Helper()
	r, ok := e.readToast(id)
	if !ok {
		e.t.Fatalf("no row %q", id)
	}
	return r.Rev
}

func revStamp(e *env) {
	e.putToasts(e.open(toast1, receiver1, subjectA), e.open(toast2, receiver2, subjectA))
	first := e.rev(toast1)
	if first == 0 || e.rev(toast2) != first {
		e.t.Errorf("Rev of two rows in one transaction = %d and %d, want one non-zero stamp", first, e.rev(toast2))
	}
	e.update(func(toast.Tx) error { return nil })
	e.putToasts(e.open(toast1, receiver1, subjectA))
	second := e.rev(toast1)
	if second <= first {
		e.t.Errorf("Rev after a later transaction = %d, want above %d", second, first)
	}
	e.putToasts(e.open(toast3, receiver1, subjectB))
	if got := e.rev(toast3); got <= second {
		e.t.Errorf("Rev of a third transaction = %d, want above %d", got, second)
	}
}

func putPushQuiet(e *env) {
	e.putToasts(e.open(toast1, receiver1, subjectA))
	before := e.rev(toast1)
	e.quiet()
	want := toast.Push{HoldUntil: e.clock.Now().Add(30e9), State: toast.PushHeld}
	e.update(func(tx toast.Tx) error { return tx.PutPush(toast1, want) })
	got, _ := e.readToast(toast1)
	if got.Rev != before {
		e.t.Errorf("Rev after PutPush = %d, want %d", got.Rev, before)
	}
	if !same(got.Push, want) {
		e.t.Errorf("Push after PutPush = %+v, want %+v", got.Push, want)
	}
	if e.woke() {
		e.t.Error("Wake sent after a commit of only PutPush")
	}
	if c := e.store.Changed(); len(c) != 0 {
		e.t.Errorf("Changed after a commit of only PutPush = %v, want none", c)
	}
}

func putPushMissing(e *env) {
	var missing error
	e.update(func(tx toast.Tx) error {
		missing = tx.PutPush(toast1, toast.Push{State: toast.PushSent})
		return tx.PutToast(e.open(toast2, receiver1, subjectA))
	})
	if !errors.Is(missing, toast.ErrNoToast) {
		e.t.Errorf("PutPush on an id with no row = %v, want ErrNoToast", missing)
	}
	if _, ok := e.readToast(toast1); ok {
		e.t.Error("PutPush on an id with no row wrote one")
	}
	if _, ok := e.readToast(toast2); !ok {
		e.t.Error("the PutToast after the refused PutPush did not commit")
	}
}

func changedOnce(e *env) {
	e.quiet()
	e.putToasts(e.open(toast1, receiver1, subjectA), e.open(toast2, receiver1, subjectB))
	e.putToasts(e.open(toast3, receiver2, subjectA), e.open(toast1, receiver1, subjectA))
	got := e.store.Changed()
	slices.Sort(got)
	if want := []string{receiver1, receiver2}; !slices.Equal(got, want) {
		e.t.Errorf("Changed = %v, want %v", got, want)
	}
	if again := e.store.Changed(); len(again) != 0 {
		e.t.Errorf("Changed a second time = %v, want none", again)
	}
	e.update(func(tx toast.Tx) error {
		return tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending})
	})
	if c := e.store.Changed(); len(c) != 0 {
		e.t.Errorf("Changed after a commit that wrote no toast row = %v, want none", c)
	}
}

func wakeOneSlot(e *env) {
	e.quiet()
	e.putToasts(e.open(toast1, receiver1, subjectA))
	e.putToasts(e.open(toast2, receiver1, subjectB))
	if !e.woke() {
		e.t.Error("no wake after a PutToast commit")
	}
	if e.woke() {
		e.t.Error("a second wake waits after two commits, want one slot")
	}
}

func wakeCheckpoint(e *env) {
	e.quiet()
	e.update(func(tx toast.Tx) error { return tx.PutCursorAndCheckpoint(toast.Cursor{Epoch: "e1", Seq: 4}) })
	if !e.woke() {
		e.t.Error("no wake after a commit of only PutCursorAndCheckpoint")
	}
	if e.woke() {
		e.t.Error("a second wake after one commit")
	}
	if c := e.store.Changed(); len(c) != 0 {
		e.t.Errorf("Changed after PutCursorAndCheckpoint = %v, want none", c)
	}
}

func failedUpdate(e *env) {
	e.quiet()
	boom := errors.New("boom")
	err := e.store.Update(e.t.Context(), func(tx toast.Tx) error {
		if err := tx.PutToast(e.open(toast1, receiver1, subjectA)); err != nil {
			return err
		}
		if err := tx.PutCursorAndCheckpoint(toast.Cursor{Seq: 1}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		e.t.Errorf("Update = %v, want fn's error", err)
	}
	if _, ok := e.readToast(toast1); ok {
		e.t.Error("a failed Update's row is stored")
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Checkpoint(); return ok, err }); found {
		e.t.Error("a failed Update's checkpoint is stored")
	}
	if e.woke() {
		e.t.Error("Wake sent after a failed Update")
	}
	if c := e.store.Changed(); len(c) != 0 {
		e.t.Errorf("Changed after a failed Update = %v, want none", c)
	}
}

// replaceBetween runs the delivery loop's decision against a replace that
// another goroutine starts once the decision has read its row. The store's
// writes run one at a time, so the replace commits after the decision and
// leaves the row undecided again under a higher Rev.
func replaceBetween(e *env) {
	e.putToasts(e.open(toast1, receiver1, subjectA))
	readDone := make(chan struct{})
	var once sync.Once
	signal := func() { once.Do(func() { close(readDone) }) }
	defer signal()
	replaced := make(chan error, 1)
	replacement := e.open(toast1, receiver1, subjectA)
	replacement.Facts = map[string]any{"n": int64(2)}
	go func() {
		<-readDone
		replaced <- e.store.Update(e.t.Context(), func(tx toast.Tx) error { return tx.PutToast(replacement) })
	}()
	var decided uint64
	e.update(func(tx toast.Tx) error {
		rows, err := tx.Undecided(10)
		if err != nil || len(rows) != 1 {
			return errors.Join(err, errors.New("Undecided answers no single row"))
		}
		decided = rows[0].Rev
		signal()
		return tx.PutPush(rows[0].ID, toast.Push{State: toast.PushSent})
	})
	if err := <-replaced; err != nil {
		e.t.Fatalf("replace Update: %v", err)
	}
	rows := read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return tx.Undecided(10) })
	if len(rows) != 1 {
		e.t.Fatalf("Undecided after the replace = %v, want the replaced row", ids(rows))
	}
	if r := rows[0]; r.ID != toast1 || r.Rev <= decided || r.Facts["n"] != int64(2) {
		e.t.Errorf("Undecided = %s rev %d facts %v, want %s above rev %d with the replace's facts", r.ID, r.Rev, r.Facts, toast1, decided)
	}
}

func inOwnUpdate(e *env) {
	boom := errors.New("boom")
	err := e.store.Update(e.t.Context(), func(tx toast.Tx) error {
		in, inErr := e.store.In(toast.WrapTxn(tx))
		if inErr != nil {
			return inErr
		}
		return errors.Join(in.PutToast(e.open(toast1, receiver1, subjectA)), boom)
	})
	if !errors.Is(err, boom) {
		e.t.Fatalf("Update = %v, want fn's error", err)
	}
	if _, ok := e.readToast(toast1); ok {
		e.t.Error("a write through In outlived its Update's rollback")
	}
	var seen bool
	e.update(func(tx toast.Tx) error {
		in, err := e.store.In(toast.WrapTxn(tx))
		if err != nil {
			return err
		}
		if putErr := in.PutToast(e.open(toast1, receiver1, subjectA)); putErr != nil {
			return putErr
		}
		if _, seen, err = tx.Toast(toast1); err != nil {
			return err
		}
		return tx.PutToast(e.open(toast2, receiver1, subjectB))
	})
	if !seen {
		e.t.Error("the Update's Tx does not see a write made through In")
	}
	if a, b := e.rev(toast1), e.rev(toast2); a != b {
		e.t.Errorf("Rev through In = %d, through the Update's Tx = %d, want one stamp", a, b)
	}
}

func iteratorAfterFn(e *env) {
	member := e.open(toast1, receiver1, subjectA)
	member.Window = window1
	carried := e.window(window2, kindDig, receiver1, "")
	carried.Delivered, carried.Settled, carried.Open = e.clock.Now(), true, 1
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutToast(member),
			tx.PutCondition(toast.ConditionRow{Kind: kindA, Subject: subjectA, Present: true}),
			tx.PutWindow(e.window(window1, kindDig, receiver1, "")),
			tx.PutWindow(carried),
		)
	})
	var seqs map[string]func() (int, bool)
	e.view(func(tx toast.Tx) error {
		seqs = map[string]func() (int, bool){
			"ToastsBySubject": drain(tx.ToastsBySubject(subjectA)),
			"ConditionsOf":    drain(tx.ConditionsOf(kindA)),
			"OpenWindows":     drain(tx.OpenWindows(kindDig)),
			"CarriedWindows":  drain(tx.CarriedWindows(kindDig)),
			"Members":         drain(tx.Members(window1)),
		}
		return nil
	})
	for name, run := range seqs {
		if rows, failed := run(); rows != 0 || !failed {
			e.t.Errorf("%s after its fn answered %d rows and error %v, want an error and no row", name, rows, failed)
		}
	}
}

func drain[R any](seq iter.Seq2[R, error]) func() (rows int, failed bool) {
	return func() (rows int, failed bool) {
		for _, err := range seq {
			if err != nil {
				return rows, true
			}
			rows++
		}
		return rows, false
	}
}
