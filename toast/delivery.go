package toast

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cplieger/go/toast/internal/policy"
)

// dueBy is the bound a Tx read takes for the rows due at now, since every
// due read answers times strictly before its bound.
func dueBy(now time.Time) time.Time { return now.Add(time.Nanosecond) }

// pass is one delivery pass's result: the deliveries it hands to the
// senders once its Update commits, and the earliest stored time the loop
// can act on next, zero for none.
type pass struct {
	next  time.Time
	sends []DeliveryRow
}

// deliveryPass reads and decides in one Update, the first transaction it
// opens: the store's clears to reconcile, the held rows of the people whose
// report made them looking, the undecided rows, the held rows whose hold
// ended, the open rows past their TTL and the deliveries due now. It then calls OnChange for each receiver
// the pass's commits wrote, and reopens the key when the stored pair is
// another one, as after Reset.
func (s *Service) deliveryPass(ctx context.Context) (pass, error) {
	head, headErr := s.readHead(ctx)
	returned := s.presence.takeReturned()
	var (
		p     pass
		stale bool
		d     *decider
	)
	s.sendWords.reset()
	err := s.cfg.Store.Update(ctx, func(tx Tx) error {
		now := s.clock.Now()
		if err := s.reconcile(tx, now); err != nil {
			return err
		}
		sendable, keyStale, err := s.sendable(tx, head, headErr == nil)
		if err != nil {
			return err
		}
		stale = keyStale
		hold := s.sendHold.until()
		d = &decider{s: s, tx: tx, now: now, people: map[string]*person{}, taken: map[capSlot]int{}}
		p, err = d.run(returned, sendable && !hold.After(now))
		p.next = earliestAfter(now, p.next, s.loop.head.at, hold)
		return err
	})
	if err != nil {
		s.presence.giveBack(returned)
		return pass{}, err
	}
	d.committed()
	s.changed()
	if stale {
		if _, err := s.syncKey(ctx); err != nil {
			return pass{}, err
		}
		s.signal()
	}
	return p, nil
}

// readHead reads Config.Head, moving the loop's Head backoff out on an
// error and clearing it on a read.
func (s *Service) readHead(ctx context.Context) (uint64, error) {
	head, err := s.cfg.Head(ctx)
	if err != nil {
		s.loop.head.fail(s.clock.Now())
	} else {
		s.loop.head = backoff{}
	}
	return head, err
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
// ready, the open key is the stored one and the checkpoint has reached the
// head, a head that could not be read counting as behind. stale reports a
// stored key the Service has not opened.
func (s *Service) sendable(tx Tx, head uint64, headRead bool) (ok, stale bool, err error) {
	k := s.key.Load()
	if k == nil {
		return false, false, nil
	}
	row, _, err := tx.ServerKey()
	if err != nil || row.KeyID != k.keyID {
		return false, err == nil, err
	}
	cp, _, err := tx.Checkpoint()
	return err == nil && s.Ready() && headRead && cp >= head, false, err
}

// changed calls OnChange once for each receiver Store.Changed names.
func (s *Service) changed() {
	s.mu.Lock()
	fn := s.onChange
	s.mu.Unlock()
	for _, receiver := range s.cfg.Store.Changed() {
		if fn != nil {
			fn(receiver)
		}
	}
}

// decider is one pass's Update. The cap slots it takes and the rows it caps
// count only once the Update commits, so a pass that rolls back spends and
// counts nothing.
type decider struct {
	now    time.Time
	s      *Service
	tx     Tx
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

func (d *decider) run(returned []string, sendable bool) (pass, error) {
	for _, account := range returned {
		if err := d.returnedHolds(account); err != nil {
			return pass{}, err
		}
	}
	expire := func(row *ToastRow) error { return d.s.endRow(d.tx, row, Expired, 0) }
	for _, step := range []struct {
		read func() ([]ToastRow, error)
		act  func(*ToastRow) error
	}{
		{func() ([]ToastRow, error) { return d.tx.Undecided(batch) }, d.decide},
		{func() ([]ToastRow, error) { return d.tx.HeldDue(dueBy(d.now), batch) }, d.decide},
		{func() ([]ToastRow, error) { return d.tx.ExpiringToasts(dueBy(d.now), batch) }, expire},
	} {
		if err := d.each(step.read, step.act); err != nil {
			return pass{}, err
		}
	}
	var (
		p   pass
		err error
	)
	if sendable {
		if p.sends, err = d.s.dueSends(d.tx, d.now); err != nil {
			return pass{}, err
		}
	}
	p.next, err = d.s.nextDue(d.tx, sendable, p.sends)
	return p, err
}

// each acts on the rows read answers until a read answers none it has not
// seen, so a row an act leaves in place never loops the pass.
func (*decider) each(read func() ([]ToastRow, error), act func(*ToastRow) error) error {
	seen := map[string]bool{}
	for {
		rows, err := read()
		if err != nil {
			return err
		}
		fresh := false
		for i := range rows {
			if seen[rows[i].ID] {
				continue
			}
			seen[rows[i].ID], fresh = true, true
			if err := act(&rows[i]); err != nil {
				return err
			}
		}
		if !fresh || len(rows) < batch {
			return nil
		}
	}
}

// returnedHolds ends every away hold of account, whose report made them
// looking: the toast was delivered in the app instead.
func (d *decider) returnedHolds(account string) error {
	for from := ""; ; {
		rows, next, err := d.tx.ToastsOf(account, Range{From: from, Limit: batch, OpenOnly: true})
		if err != nil {
			return err
		}
		for i := range rows {
			if rows[i].Push.State == PushHeld {
				if err := d.putPush(rows[i].ID, Push{State: PushNone}); err != nil {
					return err
				}
			}
		}
		if from = next; from == "" {
			return nil
		}
	}
}

// decide writes an undecided or held row's push decision: a locked row
// sends now; a row whose browser switch is off, or whose receiver is
// looking, pushes nothing; an away receiver's row holds until 30 s after
// their last looking report and the process start, then sends.
func (d *decider) decide(row *ToastRow) error {
	k, ok := d.s.kinds.byName[row.Kind]
	if !ok {
		d.s.logOnce("undecodable\x00"+row.Kind, slog.LevelError, "toast.row.undecodable", "kind", row.Kind)
		return d.s.endRow(d.tx, row, Expired, 0)
	}
	p, err := d.person(row.Receiver)
	if err != nil {
		return err
	}
	push := Push{State: PushNone}
	switch looking, last := d.s.looking(row.Receiver, d.now); {
	case row.Locked:
		push, err = d.deliver(row, k, p)
	case !d.s.switches(p, k).Browser, looking:
	case policy.HoldEnd(last, d.s.started).After(d.now):
		push = Push{State: PushHeld, HoldUntil: policy.HoldEnd(last, d.s.started)}
	default:
		push, err = d.deliver(row, k, p)
	}
	if err != nil {
		return err
	}
	return d.putPush(row.ID, push)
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
func (d *decider) deliver(row *ToastRow, k *Kind, p *person) (Push, error) {
	targets, err := d.targets(row)
	if err != nil || len(targets) == 0 {
		return Push{State: PushNone}, err
	}
	if !row.Locked && k.Level != Critical {
		slot := capSlot{receiver: row.Receiver, end: policy.HourEnd(d.now, p.loc)}
		if d.s.capped.Left(slot.receiver, slot.end) <= d.taken[slot] {
			d.capped++
			return Push{State: PushCapped, HoldUntil: slot.end}, nil
		}
		d.taken[slot]++
	}
	prev, err := d.tx.DeliveriesOf(row.ID)
	if err != nil {
		return Push{}, err
	}
	for i := range targets {
		if err := d.putDelivery(row, &targets[i], prev); err != nil {
			return Push{}, err
		}
	}
	return Push{State: PushSent}, nil
}

// targets answers the receiver's subscriptions row's Devices filter makes
// eligible now.
func (d *decider) targets(row *ToastRow) ([]SubscriptionRow, error) {
	subs, err := d.tx.SubscriptionsOf(row.Receiver)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(subs, func(sub SubscriptionRow) bool { return !eligible(&sub, row) }), nil
}

// putDelivery writes row's pending delivery to sub. One still pending is
// kept, since it sends the row's newest words; one already accepted is
// replaced by a silent push, no sooner than policy's coalescing window
// after it.
func (d *decider) putDelivery(row *ToastRow, sub *SubscriptionRow, prev []DeliveryRow) error {
	dr := DeliveryRow{ToastID: row.ID, SubscriptionID: sub.ID, NextAt: d.now, State: DeliveryPending, Locked: row.Locked}
	if o, ok := deliveryTo(prev, sub.ID); ok {
		switch o.State {
		case DeliveryPending:
			return nil
		case DeliveryAccepted:
			dr.NextAt, dr.Replace = policy.CoalesceAt(o.SettledAt, d.now), true
		case DeliveryFailed, DeliveryExpired:
			// A settled failure gives way to a fresh pending delivery now.
		}
	}
	return d.tx.PutDelivery(dr)
}

func deliveryTo(ds []DeliveryRow, subscription string) (DeliveryRow, bool) {
	for i := range ds {
		if ds[i].SubscriptionID == subscription {
			return ds[i], true
		}
	}
	return DeliveryRow{}, false
}

// putPush writes a decision; ErrNoToast for a row the same Update read is a
// store bug, logged once, and that decision alone is dropped.
func (d *decider) putPush(id string, p Push) error {
	err := d.tx.PutPush(id, p)
	if errors.Is(err, ErrNoToast) {
		d.s.logOnce("missing", slog.LevelError, "toast.store.missing", "toast_id", id)
		return nil
	}
	return err
}

// dueSends answers the pending deliveries due now that no sender holds.
func (s *Service) dueSends(tx Tx, now time.Time) ([]DeliveryRow, error) {
	busy := s.queue.busy()
	rows, err := tx.DueDeliveries(dueBy(now), batch+len(busy))
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for i := range rows {
		if !busy[keyOf(&rows[i])] && len(out) < batch {
			out = append(out, rows[i])
		}
	}
	return out, nil
}

// nextDue answers the earliest stored time the loop can act on: a held
// row's hold end, no sooner than the process start's hold; an open row's
// TTL end; and, while deliveries may be handed off, the next delivery no
// sender holds and this pass did not hand off.
func (s *Service) nextDue(tx Tx, sendable bool, handed []DeliveryRow) (time.Time, error) {
	var next time.Time
	earliest := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	if rows, err := tx.HeldDue(farFuture, 1); err != nil {
		return time.Time{}, err
	} else if len(rows) > 0 {
		earliest(policy.HeldUntil(rows[0].Push.HoldUntil, s.started))
	}
	if rows, err := tx.ExpiringToasts(farFuture, 1); err != nil {
		return time.Time{}, err
	} else if len(rows) > 0 {
		earliest(rows[0].ExpiresAt)
	}
	if !sendable {
		return next, nil
	}
	busy := s.queue.busy()
	for i := range handed {
		busy[keyOf(&handed[i])] = true
	}
	rows, err := tx.DueDeliveries(farFuture, len(busy)+1)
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
