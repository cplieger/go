package toast

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/cplieger/go/toast/internal/policy"
	"github.com/cplieger/go/toast/internal/store"
)

// pass is one delivery pass's result: the deliveries it hands to the
// senders once its save is stored, the earliest stored time the loop can act
// on next, zero for none, and whether more is due than one save takes.
type pass struct {
	next  time.Time
	sends []store.Delivery
	more  bool
}

// deliveryPass reads and decides in one save, at most batch rows of each: the
// undecided toasts, the held and offered ones whose time has come, the open
// ones past their TTL and the deliveries due now. It wakes the loop again where
// more is due, and reopens the key when the stored pair is another one, as
// after Reset.
func (s *Service) deliveryPass(ctx context.Context) (pass, error) {
	var (
		p     pass
		stale bool
		d     *decider
	)
	s.sendWords.reset()
	err := s.save(ctx, func(tx *store.Tx) error {
		now := s.clock.Now()
		sendable, keyStale, err := s.sendable(tx)
		if err != nil {
			return err
		}
		stale = keyStale
		hold := s.sendHold.until()
		d = &decider{s: s, tx: tx, now: now, people: map[string]*person{}, taken: map[capSlot]int{}}
		p, err = d.run(sendable && !hold.After(now))
		p.next = earliestAfter(now, p.next, s.loop.head.at, hold)
		return err
	})
	if err != nil {
		return pass{}, err
	}
	d.committed()
	if p.more {
		s.signal()
	}
	if stale {
		if _, err := s.syncKey(ctx); err != nil {
			return pass{}, err
		}
		s.signal()
	}
	return p, nil
}

// earliestAfter answers the earliest of next and each retry time after now;
// a zero next is none.
func earliestAfter(now, next time.Time, retries ...time.Time) time.Time {
	for _, at := range retries {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next
}

// sendable reports whether deliveries may be handed off: the Service is
// ready, the open key is the stored one and the cursor has reached the head.
// A head that could not be read counts as behind, and moves the loop's Head
// backoff out. stale reports a stored key the Service has not opened.
func (s *Service) sendable(tx *store.Tx) (ok, stale bool, err error) {
	_, caught, headErr, err := s.caughtUpIn(tx)
	if err != nil {
		return false, false, err
	}
	if headErr != nil {
		s.loop.head.fail(s.clock.Now())
	} else {
		s.loop.head = backoff{}
	}
	k := s.key.Load()
	if k == nil {
		return false, false, nil
	}
	row, _, err := tx.ServerKey()
	if err != nil || row.KeyID != k.keyID {
		return false, err == nil, err
	}
	return s.Ready() && caught, false, nil
}

// decider is one pass's save. The cap slots it takes and the rows it caps
// count only once the save is stored, so a pass that rolls back spends and
// counts nothing.
type decider struct {
	now    time.Time
	s      *Service
	tx     *store.Tx
	people map[string]*person // preferences read once per pass
	taken  map[capSlot]int
	capped int
}

// capSlot is one receiver's clock hour of the cap.
type capSlot struct {
	end      time.Time
	receiver string
}

// committed takes the pass's cap slots and counts its capped rows.
func (d *decider) committed() {
	for slot, n := range d.taken {
		d.s.capped.Add(slot.receiver, slot.end, n)
	}
	for range d.capped {
		d.s.metrics.pushed.Inc(outcomeCapped)
	}
}

func (d *decider) run(sendable bool) (p pass, err error) {
	expire := func(row *store.Toast) error { return d.s.endRow(d.tx, row, Expired, 0) }
	// An offer of an earlier process stands until its page may be back.
	offers := !d.s.starting(d.now)
	for _, step := range []struct {
		read func() ([]store.Toast, error)
		act  func(*store.Toast) error
	}{
		{func() ([]store.Toast, error) { return d.tx.Undecided(batch) }, d.decide},
		{func() ([]store.Toast, error) { return d.tx.Waiting(d.now, offers, batch) }, d.decide},
		{func() ([]store.Toast, error) { return d.tx.Ending(d.now, batch) }, expire},
	} {
		var n int
		if n, err = each(step.read, step.act); err != nil {
			return pass{}, err
		}
		p.more = p.more || n == batch
	}
	if sendable {
		if p.sends, err = d.s.dueSends(d.tx, d.now); err != nil {
			return pass{}, err
		}
	}
	p.next, err = d.s.nextDue(d.tx, sendable, p.sends)
	return p, err
}

// each acts on every row read answers, and says how many there were.
func each(read func() ([]store.Toast, error), act func(*store.Toast) error) (int, error) {
	rows, err := read()
	if err != nil {
		return 0, err
	}
	for i := range rows {
		if err := act(&rows[i]); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// decide writes the push decision of a row that is undecided or whose time
// has come: a locked row sends now; a row whose browser switch is off pushes
// nothing; a row whose receiver has a page open is offered to it first; any
// other sends. PutToast at a hold's end tells the pages, which PutPush does
// not.
func (d *decider) decide(row *store.Toast) error {
	k, ok := d.s.kinds.byName[row.Kind]
	if !ok {
		d.s.logOnce("undecodable\x00"+row.Kind, slog.LevelError, "toast.row.undecodable", "kind", row.Kind)
		return d.s.endRow(d.tx, row, Expired, 0)
	}
	p, err := d.person(row.Receiver)
	if err != nil {
		return err
	}
	push := store.Push{State: PushNone}
	switch offered := row.Push.State == PushOffered; {
	case row.Locked:
		push, err = d.deliver(row, k, p)
	case !d.s.switches(p, k).Browser:
	case !offered && d.s.pageOpen(row.Receiver, d.now):
		push = store.Push{State: PushOffered, HoldUntil: d.now.Add(offerFor)}
	default:
		push, err = d.deliver(row, k, p)
	}
	switch {
	case err != nil:
		return err
	case row.Push.State == PushHeld:
		row.Push = push
		return d.tx.PutToast(row)
	}
	return d.tx.PutPush(row.ID, push)
}

func (d *decider) person(account string) (*person, error) {
	if p, ok := d.people[account]; ok {
		return p, nil
	}
	p, err := d.s.person(d.tx, account)
	if err != nil {
		return nil, err
	}
	d.people[account] = &p
	return &p, nil
}

// deliver writes one pending delivery per eligible subscription and answers
// the row's push state: none with no eligible subscription, capped past the
// receiver's hourly cap unless Critical or locked.
func (d *decider) deliver(row *store.Toast, k *Kind, p *person) (store.Push, error) {
	targets, err := d.targets(row)
	if err != nil || len(targets) == 0 {
		return store.Push{State: PushNone}, err
	}
	if !row.Locked && k.Level != Critical {
		slot := capSlot{receiver: row.Receiver, end: policy.HourEnd(d.now, p.loc)}
		if d.s.capped.Left(slot.receiver, slot.end) <= d.taken[slot] {
			d.capped++
			return store.Push{State: PushCapped, HoldUntil: slot.end}, nil
		}
		d.taken[slot]++
	}
	prev, err := d.tx.DeliveriesOf(row.ID)
	if err != nil {
		return store.Push{}, err
	}
	for i := range targets {
		if err := d.putDelivery(row, &targets[i], prev); err != nil {
			return store.Push{}, err
		}
	}
	return store.Push{State: PushSent}, nil
}

// targets answers the receiver's subscriptions row's Devices filter makes
// eligible now.
func (d *decider) targets(row *store.Toast) ([]store.Subscription, error) {
	subs, err := d.tx.SubscriptionsOf(row.Receiver)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(subs, func(sub store.Subscription) bool { return !eligible(&sub, row) }), nil
}

// putDelivery writes row's pending delivery to sub, with a fresh retry
// budget for its newest words. One already pending keeps its time, which a
// host may have asked for; one the subscription has accepted before is a
// silent replacement, no sooner than policy's coalescing window after it.
func (d *decider) putDelivery(row *store.Toast, sub *store.Subscription, prev []store.Delivery) error {
	old := deliveryTo(prev, sub.ID)
	dr := store.Delivery{
		ToastID: row.ID, SubscriptionID: sub.ID, State: store.DeliveryPending, Locked: row.Locked,
		NextAt: d.now, HasAt: old.HasAt, Turn: old.Turn + 1,
	}
	if !old.HasAt.IsZero() {
		dr.NextAt = policy.CoalesceAt(old.HasAt, d.now)
	}
	if old.State == store.DeliveryPending && old.NextAt.After(dr.NextAt) {
		dr.NextAt = old.NextAt
	}
	return d.tx.PutDelivery(&dr)
}

// deliveryTo is the one of ds to subscription, zero for none.
func deliveryTo(ds []store.Delivery, subscription string) store.Delivery {
	for i := range ds {
		if ds[i].SubscriptionID == subscription {
			return ds[i]
		}
	}
	return store.Delivery{}
}

// dueSends answers the pending deliveries due now that no sender holds, as
// many as keep the senders' queue within batch.
func (s *Service) dueSends(tx *store.Tx, now time.Time) ([]store.Delivery, error) {
	busy := s.queue.busy()
	if len(busy) >= batch {
		return nil, nil
	}
	rows, err := tx.Due(now, batch)
	return idle(rows, busy), err
}

// idle answers the rows no sender holds, as many as keep the queue within batch.
func idle(rows []store.Delivery, busy map[deliveryKey]bool) []store.Delivery {
	var out []store.Delivery
	for i := range rows {
		if !busy[keyOf(&rows[i])] && len(busy)+len(out) < batch {
			out = append(out, rows[i])
		}
	}
	return out
}

// nextDue answers the earliest time the loop can act on: the end of the
// process's first seconds, when offers of an earlier one are decided; the time
// of a held or offered row; an open row's TTL end; and, while deliveries may be
// handed off, the next delivery no sender holds and this pass did not hand off. With the senders' queue full
// it answers no delivery, since each send recorded wakes the loop.
func (s *Service) nextDue(tx *store.Tx, sendable bool, handed []store.Delivery) (time.Time, error) {
	var next time.Time
	earliest := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	starting := s.starting(s.clock.Now())
	if starting {
		earliest(s.startUntil())
	}
	for _, read := range []func() (time.Time, bool, error){
		func() (time.Time, bool, error) { return tx.NextWait(!starting) },
		tx.NextEnd,
	} {
		if at, found, err := read(); err != nil {
			return time.Time{}, err
		} else if found {
			earliest(at)
		}
	}
	if !sendable {
		return next, nil
	}
	busy := s.queue.busy()
	for i := range handed {
		busy[keyOf(&handed[i])] = true
	}
	if len(busy) >= batch {
		return next, nil
	}
	rows, err := tx.Due(farFuture, len(busy)+1)
	if err != nil {
		return time.Time{}, err
	}
	for i := range rows {
		if !busy[keyOf(&rows[i])] {
			earliest(rows[i].NextAt)
			break
		}
	}
	return next, nil
}
