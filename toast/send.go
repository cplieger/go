package toast

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/toast/internal/payload"
	"github.com/cplieger/go/toast/internal/policy"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/webpush"
)

// sendTimeout bounds one send, and recordTimeout the write of its answer:
// together a shutdown's wait for one in flight.
const (
	sendTimeout   = 10 * time.Second
	recordTimeout = 5 * time.Second
)

// deliveryKey names one delivery.
type deliveryKey struct{ toast, subscription string }

func keyOf(d *store.Delivery) deliveryKey { return deliveryKey{d.ToastID, d.SubscriptionID} }

// sendQueue is the deliveries the loop handed off, which the senders take
// one at a time; a delivery stays busy until its attempt is recorded.
type sendQueue struct {
	busyKeys map[deliveryKey]bool
	ready    chan struct{}
	rows     []store.Delivery
	mu       sync.Mutex
}

func newSendQueue() *sendQueue {
	return &sendQueue{busyKeys: map[deliveryKey]bool{}, ready: make(chan struct{}, 1)}
}

func (q *sendQueue) add(rows []store.Delivery) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range rows {
		if k := keyOf(&rows[i]); !q.busyKeys[k] {
			q.busyKeys[k] = true
			q.rows = append(q.rows, rows[i])
		}
	}
	q.signal()
}

// take answers the next delivery; it signals again while more wait, so
// another sender picks the next one up.
func (q *sendQueue) take() (store.Delivery, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.rows) == 0 {
		return store.Delivery{}, false
	}
	d := q.rows[0]
	q.rows = q.rows[1:]
	if len(q.rows) > 0 {
		q.signal()
	}
	return d, true
}

func (q *sendQueue) done(d *store.Delivery) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.busyKeys, keyOf(d))
}

// busy answers a copy of the deliveries handed off and not yet recorded.
func (q *sendQueue) busy() map[deliveryKey]bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make(map[deliveryKey]bool, len(q.busyKeys))
	for k := range q.busyKeys {
		out[k] = true
	}
	return out
}

// signal runs with q.mu held.
func (q *sendQueue) signal() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// attempt is one send the checks admitted. outcomes are the push outcomes
// its save decided, counted once that is stored.
type attempt struct {
	sender   pushSender
	kind     *Kind
	host     string
	outcomes []string
	delivery store.Delivery
	msg      webpush.Message
	sub      store.Subscription
	keys     store.Keys // sub's, opened
	row      store.Toast
}

// sendDelivery makes one attempt of d: a read builds its message; then, in
// its push host's gate, a save runs the send-time checks (clear) right
// before the send; and a last save records the answer. A shutdown ends it
// at any wait before the send, with d still pending, and lets a send it
// started finish and be recorded.
func (s *Service) sendDelivery(ctx context.Context, d *store.Delivery) error {
	err := s.trySend(ctx, d)
	if ctx.Err() != nil {
		return nil //nolint:nilerr // the delivery stays pending, resumed at the next start
	}
	return err
}

func (s *Service) trySend(ctx context.Context, d *store.Delivery) error {
	var b *built
	if err := s.read(ctx, func(tx *store.Tx) (txErr error) {
		b, txErr = s.buildSend(tx, d)
		return txErr
	}); err != nil {
		return s.putOff(ctx, d, err)
	}
	if b == nil { // the checks say why, and settle it
		_, err := s.clear(ctx, d, nil, nil)
		return err
	}
	var (
		a        *attempt
		admitErr error
		res      webpush.Result
		sendErr  error
	)
	gateErr := s.inGate(ctx, b.host, func(ctx context.Context) error {
		if a, admitErr = s.clear(ctx, d, b, nil); a == nil {
			return errAnswered
		}
		res, sendErr = send(ctx, a)
		return gateAnswer(&res, sendErr)
	})
	switch {
	case a != nil:
		return s.recorded(ctx, a, &res, sendErr)
	case admitErr != nil || errors.Is(gateErr, errAnswered):
		return admitErr
	}
	_, err := s.clear(ctx, d, b, func(tx *store.Tx, a *attempt) error { return s.record(ctx, tx, a, &res, gateErr) })
	return err
}

// clear runs the send-time checks on d in one save, once toast has read the
// app's log to its end, and answers the attempt they let send, nil for
// none. A then that is set runs in the same save on an admitted attempt.
func (s *Service) clear(ctx context.Context, d *store.Delivery, b *built, then func(*store.Tx, *attempt) error) (*attempt, error) {
	var (
		a  *attempt
		ok bool
	)
	if err := s.save(ctx, func(tx *store.Tx) (err error) {
		a, ok = &attempt{}, false
		caught, _, err := s.caughtUpIn(tx)
		if err != nil || !caught {
			return err
		}
		if ok, err = s.admitSend(ctx, tx, d, a, b); ok && err == nil && then != nil {
			err = then(tx, a)
		}
		return err
	}); err != nil {
		return nil, s.putOff(ctx, d, err)
	}
	s.countOutcomes(a)
	if !ok {
		return nil, nil
	}
	return a, nil
}

// putOff counts a failed attempt of d after cause, a failed query of toast or
// of the app that ended the read or the save it was in, in a save of its own.
// Without it one such delivery would be handed off again and again, and enough
// of them keep every later one waiting. It answers cause when that fails too.
func (s *Service) putOff(ctx context.Context, d *store.Delivery, cause error) error {
	a := &attempt{delivery: *d}
	if err := s.save(ctx, func(tx *store.Tx) (err error) {
		a.outcomes = nil
		if a.row, _, err = tx.Toast(d.ToastID); err != nil {
			return err
		}
		sub, _, err := tx.Subscription(d.SubscriptionID)
		if err != nil {
			return err
		}
		a.host = sub.PushHost
		return s.retry(ctx, tx, a, 0)
	}); err != nil {
		return cause
	}
	s.log().Log(ctx, slog.LevelDebug, "toast.delivery.attempt", "toast_id", d.ToastID, "subscription_id", d.SubscriptionID, "code", "held", "error", cause)
	s.countOutcomes(a)
	return nil
}

// recorded writes what a's send answered, which a shutdown no longer cuts.
func (s *Service) recorded(ctx context.Context, a *attempt, res *webpush.Result, sendErr error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := s.save(ctx, func(tx *store.Tx) error {
		a.outcomes = nil
		return s.record(ctx, tx, a, res, sendErr)
	}); err != nil {
		return err
	}
	s.countOutcomes(a)
	return nil
}

// countOutcomes counts the outcomes a's save decided.
func (s *Service) countOutcomes(a *attempt) {
	for _, o := range a.outcomes {
		s.metrics.pushed.Inc(o)
	}
	a.outcomes = nil
}

// inGate runs fn in host's gate.
func (s *Service) inGate(ctx context.Context, host string, fn func(context.Context) error) error {
	b, err := s.gate(ctx, host)
	if err != nil {
		return err
	}
	return b.Call(ctx, callgate.Background, fn)
}

// send makes a's one request, which a shutdown no longer cuts.
func send(ctx context.Context, a *attempt) (webpush.Result, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
	defer cancel()
	return a.sender.Send(ctx, webpush.Subscription(a.keys), a.msg)
}

// gateAnswer is what a send teaches its host's gate: a throttle answer with
// a Retry-After holds it.
func gateAnswer(res *webpush.Result, err error) error {
	switch {
	case err != nil:
		return err
	case res.RetryAfter > 0 && (res.Outcome == webpush.Limited || res.Outcome == webpush.Unavailable):
		return &throttled{retryAfter: res.RetryAfter, status: res.Status}
	case res.Outcome != webpush.Accepted:
		return errAnswered
	}
	return nil
}

// admitSend runs the send-time checks on d in tx and reports whether a may
// send, false when a check settled or held it: the delivery still pending
// and due, then its stored rows (stored), the TTL left, the grant live or
// owed, the receiver's read, and for an unlocked kind the decision to push
// its newest words, Active and Muted, then takeBuilt.
func (s *Service) admitSend(ctx context.Context, tx *store.Tx, d *store.Delivery, a *attempt, b *built) (bool, error) {
	now := s.clock.Now()
	cur, ok, err := tx.Delivery(d.ToastID, d.SubscriptionID)
	if err != nil {
		return false, err
	}
	key := s.key.Load()
	if !ok || cur.State != store.DeliveryPending || cur.NextAt.After(now) || key == nil {
		return false, nil
	}
	a.delivery, a.sender = cur, key.sender
	if live, err := s.stored(ctx, tx, a, key, now); err != nil || !live {
		return false, err
	}
	ttl, left := policy.RemainingTTL(a.row.ExpiresAt, now)
	switch {
	case !left, !eligible(&a.sub, &a.row):
		return false, s.settleDelivery(tx, a, store.DeliveryExpired, outcomeExpired)
	case !s.mayTell(tx, a):
		return false, s.settleDelivery(tx, a, store.DeliveryExpired, outcomeUnauthorized)
	}
	if !a.row.Locked {
		if a.row.Push.State != PushSent {
			return false, s.notNow(tx, a)
		}
		if done, err := s.appChecks(tx, a); done || err != nil {
			return false, err
		}
	}
	return s.takeBuilt(ctx, tx, a, b, ttl)
}

// mayTell is a's read check for its receiver now. A LockedBoth kind for the
// account's holder needs none: it is about that account, which the app may no
// longer know, as after its deletion.
func (s *Service) mayTell(tx *store.Tx, a *attempt) bool {
	return a.row.Locked && a.kind.Receivers == RuleHolder ||
		s.authorized(tx, Principal{Account: a.row.Receiver}, &a.row)
}

// notNow keeps back a retry of older words while the newest are undecided: an
// undecided row's until the next pass, which decides before it hands any
// off, a held or offered one's until its time. It ends the retry of a row
// that pushes nothing now.
func (s *Service) notNow(tx *store.Tx, a *attempt) error {
	switch a.row.Push.State {
	case PushNew:
		return nil
	case PushHeld, PushOffered:
		a.delivery.NextAt = s.actsAt(a.row.Push)
		return s.putPending(tx, a, "")
	case PushNone, PushSent, PushCapped:
	}
	return s.settleDelivery(tx, a, store.DeliveryExpired, outcomeExpired)
}

// takeBuilt gives a b's message with the TTL left, when b was built from
// the rows a's checks read. A b built from older rows sends nothing now,
// and the next pass hands the delivery off again; a payload over the limit
// fails the delivery unsent.
func (s *Service) takeBuilt(ctx context.Context, tx *store.Tx, a *attempt, b *built, ttl time.Duration) (bool, error) {
	switch {
	case b == nil || !b.builtFrom(a):
		return false, nil
	case b.oversize:
		s.oversize(ctx, a.row.Kind)
		return false, s.settleDelivery(tx, a, store.DeliveryFailed, outcomeFailed)
	}
	a.msg = webpush.Message{Payload: b.payload, TTL: ttl, Urgency: b.urgency, Topic: b.topic}
	return true, nil
}

// stored reads a's toast and subscription into a and reports whether they
// may send: sendsYet, the subscription stored,
// unexpired, made under the current key and on a listed push host. It
// settles or prunes what may not.
func (s *Service) stored(ctx context.Context, tx *store.Tx, a *attempt, key *keyState, now time.Time) (bool, error) {
	row, found, err := tx.Toast(a.delivery.ToastID)
	if err != nil {
		return false, err
	}
	sub, subFound, err := tx.Subscription(a.delivery.SubscriptionID)
	if err != nil {
		return false, err
	}
	a.row, a.kind, a.sub = row, s.kinds.byName[row.Kind], sub
	switch {
	case !found || !sendsYet(&row) || a.kind == nil || !subFound:
		return false, s.settleDelivery(tx, a, store.DeliveryExpired, outcomeExpired)
	case !sub.ExpiresAt.IsZero() && !now.Before(sub.ExpiresAt):
		return false, s.prune(ctx, tx, a, pruneExpired)
	case sub.KeyID != key.keyID:
		return false, s.prune(ctx, tx, a, pruneKeyMismatch)
	}
	if a.keys, err = sub.Open(s.cfg.Sealer); err != nil {
		return false, err
	}
	ep, err := webpush.CheckSubscription(webpush.Subscription(a.keys))
	if err != nil {
		code := pruneRefused
		if perr, ok := errors.AsType[*webpush.Error](err); ok && perr.Reason == webpush.ReasonHost {
			code = pruneHostRemoved
		}
		return false, s.prune(ctx, tx, a, code)
	}
	a.host = ep.Host
	return true, nil
}

// appChecks asks Active and Muted for an unlocked delivery: false or true
// settles it unsent, an error puts it off (putOff).
func (s *Service) appChecks(tx *store.Tx, a *attempt) (done bool, err error) {
	active, aerr := s.cfg.Active(tx.Context(), tx.DB(), a.row.Receiver)
	muted, merr := false, error(nil)
	if s.cfg.Muted != nil && aerr == nil && active {
		muted, merr = s.cfg.Muted(tx.Context(), tx.DB(), a.row.Receiver, a.row.Kind, a.row.Subject)
	}
	switch {
	case aerr != nil || merr != nil:
		return true, errors.Join(aerr, merr)
	case !active, muted:
		return true, s.settleDelivery(tx, a, store.DeliveryExpired, outcomeExpired)
	}
	return false, nil
}

// built is a delivery's message as buildSend built it in a read, with the
// rows it was built from.
type built struct {
	host              string // the push host, whose gate the send waits at
	binding, lang     string // binding is new with each new address or keys
	origin, topic     string
	urgency           webpush.Urgency
	payload           []byte
	hasAt             time.Time
	rev               uint64
	private, oversize bool
}

// builtFrom reports whether b was built from the rows a's checks read. Both
// read one delivery's toast and subscription by id, so it compares every
// field of them a payload reads that a write between the two can change.
func (b *built) builtFrom(a *attempt) bool {
	return b.rev == a.row.Rev && b.binding == a.sub.Binding &&
		b.lang == a.sub.Lang && b.origin == a.sub.Origin && b.private == a.sub.Private &&
		b.hasAt.Equal(a.delivery.HasAt)
}

// sendRows reads d's pending delivery, its toast of a known kind that
// sendsYet, and its subscription; ok is false when one is missing.
func (s *Service) sendRows(tx *store.Tx, d *store.Delivery) (cur store.Delivery, row store.Toast, sub store.Subscription, ok bool, err error) {
	cur, ok, err = tx.Delivery(d.ToastID, d.SubscriptionID)
	if err != nil || !ok || cur.State != store.DeliveryPending {
		return cur, row, sub, false, err
	}
	if row, ok, err = tx.Toast(cur.ToastID); err != nil || !ok || !sendsYet(&row) || s.kinds.byName[row.Kind] == nil {
		return cur, row, sub, false, err
	}
	sub, ok, err = tx.Subscription(cur.SubscriptionID)
	return cur, row, sub, ok, err
}

// buildSend builds d's message in a read, from the rows as they stand: the
// payload cut to webpush.MaxPayload, the level's Urgency (low for every fold
// and digest) and the Topic. The words, closes and badge read the
// receiver's rows, so the save that admits the send does none of it. It answers nil when d is not one to send
// now; the save decides why.
func (s *Service) buildSend(tx *store.Tx, d *store.Delivery) (*built, error) {
	cur, row, sub, ok, err := s.sendRows(tx, d)
	if err != nil || !ok {
		return nil, err
	}
	keys, err := sub.Open(s.cfg.Sealer)
	if err != nil {
		return nil, err
	}
	ep, err := webpush.CheckSubscription(webpush.Subscription(keys))
	if err != nil {
		return nil, nil //nolint:nilerr // the save's check prunes a subscription webpush refuses
	}
	k := s.kinds.byName[row.Kind]
	in, err := s.pushInput(tx, &row, k, &sub, &cur, ep)
	if err != nil {
		return nil, err
	}
	b := &built{
		host: ep.Host, rev: row.Rev, binding: sub.Binding, lang: sub.Lang,
		origin: sub.Origin, private: sub.Private, hasAt: cur.HasAt, urgency: k.Level.urgency(),
	}
	if isGatherer(k) {
		b.urgency = webpush.UrgencyLow
	}
	body, err := payload.Build(in)
	if errors.Is(err, payload.ErrOversize) {
		b.oversize = true
		return b, nil
	} else if err != nil {
		return nil, err
	}
	b.payload = body
	if b.topic, err = s.topic(pushTag(&row), sub.ID); err != nil {
		return nil, err
	}
	return b, nil
}

func (s *Service) oversize(ctx context.Context, kind string) {
	s.logOnceCtx(ctx, "oversize\x00"+kind, slog.LevelError, "toast.payload.oversize", "kind", kind)
}
