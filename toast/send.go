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
	"github.com/cplieger/go/toast/internal/push"
)

// sendTimeout bounds one send, and a shutdown's wait for one in flight.
const sendTimeout = 10 * time.Second

// deliveryKey names one delivery.
type deliveryKey struct{ toast, subscription string }

func keyOf(d *DeliveryRow) deliveryKey { return deliveryKey{d.ToastID, d.SubscriptionID} }

// sendQueue is the deliveries the loop handed off, which the senders take
// one at a time; a delivery stays busy until its attempt is recorded.
type sendQueue struct {
	busyKeys map[deliveryKey]bool
	ready    chan struct{}
	rows     []DeliveryRow
	mu       sync.Mutex
}

func newSendQueue() *sendQueue {
	return &sendQueue{busyKeys: map[deliveryKey]bool{}, ready: make(chan struct{}, 1)}
}

func (q *sendQueue) add(rows []DeliveryRow) {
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
func (q *sendQueue) take() (DeliveryRow, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.rows) == 0 {
		return DeliveryRow{}, false
	}
	d := q.rows[0]
	q.rows = q.rows[1:]
	if len(q.rows) > 0 {
		q.signal()
	}
	return d, true
}

func (q *sendQueue) done(d *DeliveryRow) {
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

// attempt is one send the checks admitted.
type attempt struct {
	sender   push.Sender
	kind     *Kind
	host     string
	delivery DeliveryRow
	msg      push.Message
	sub      SubscriptionRow
	row      ToastRow
}

// sendDelivery makes one attempt of d: the send-time checks, the payload,
// the send through the push host's gate, and the answer recorded. A
// shutdown lets an attempt it started finish within sendTimeout.
func (s *Service) sendDelivery(ctx context.Context, d *DeliveryRow) error {
	if ctx.Err() != nil {
		return nil //nolint:nilerr // a shutdown leaves the delivery pending, resumed at the next start
	}
	ctx = context.WithoutCancel(ctx)
	caught, err := s.caughtUp(ctx)
	if err != nil || !caught {
		return err
	}
	var a *attempt
	err = s.cfg.Store.Update(ctx, func(tx Tx) (txErr error) {
		a, txErr = s.admitSend(ctx, tx, d)
		return txErr
	})
	if err != nil || a == nil {
		return err
	}
	res, sendErr := s.push(ctx, a)
	return s.cfg.Store.Update(ctx, func(tx Tx) error { return s.record(ctx, tx, a, &res, sendErr) })
}

// push sends a through its host's gate. A throttle answer with a
// Retry-After is the gate's hold; every other answer comes back as is.
func (s *Service) push(ctx context.Context, a *attempt) (push.Result, error) {
	b, err := s.gate(ctx, a.host)
	if err != nil {
		return push.Result{}, err
	}
	var res push.Result
	err = b.Call(ctx, callgate.Background, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, sendTimeout)
		defer cancel()
		sub := push.Subscription{Endpoint: a.sub.Endpoint, P256dh: a.sub.P256dh, Auth: a.sub.Auth}
		var sendErr error
		res, sendErr = a.sender.Send(ctx, sub, a.msg)
		switch {
		case sendErr != nil:
			return sendErr
		case res.RetryAfter > 0 && (res.Outcome == push.Limited || res.Outcome == push.Unavailable):
			return &throttled{retryAfter: res.RetryAfter, status: res.Status}
		case res.Outcome != push.Accepted:
			return errAnswered
		}
		return nil
	})
	if errors.Is(err, errAnswered) {
		err = nil
	} else if _, ok := errors.AsType[*throttled](err); ok {
		err = nil
	}
	return res, err
}

// admitSend runs the send-time checks on d in tx and answers its attempt,
// or nil when a check settled or held it: the delivery still pending and
// due, then its stored rows (stored), the TTL left, the grant live or owed,
// the receiver's read, and for an unlocked kind Active and Muted.
func (s *Service) admitSend(ctx context.Context, tx Tx, d *DeliveryRow) (*attempt, error) {
	now := s.clock.Now()
	ds, err := tx.DeliveriesOf(d.ToastID)
	if err != nil {
		return nil, err
	}
	cur, ok := deliveryTo(ds, d.SubscriptionID)
	key := s.key.Load()
	if !ok || cur.State != DeliveryPending || cur.NextAt.After(now) || key == nil {
		return nil, nil
	}
	a := &attempt{delivery: cur, sender: key.sender}
	ep, live, err := s.stored(ctx, tx, a, key, now)
	if err != nil || !live {
		return nil, err
	}
	ttl, left := policy.RemainingTTL(a.row.ExpiresAt, now)
	switch {
	case !left, !eligible(&a.sub, &a.row):
		return nil, s.settleDelivery(tx, a, DeliveryExpired, outcomeExpired)
	case !s.cfg.Authorize(ctx, Principal{Account: a.row.Receiver}, a.row.Kind, a.row.Subject):
		return nil, s.settleDelivery(tx, a, DeliveryExpired, outcomeUnauthorized)
	}
	if !a.row.Locked {
		if done, err := s.appChecks(ctx, tx, a); done || err != nil {
			return nil, err
		}
	}
	return s.build(ctx, tx, a, ep, ttl)
}

// stored reads a's toast and subscription into a and reports whether they
// may send: the toast open, the subscription stored, unexpired, made under
// the current key and on a listed push host. It settles or prunes what may
// not.
func (s *Service) stored(ctx context.Context, tx Tx, a *attempt, key *keyState, now time.Time) (push.Endpoint, bool, error) {
	row, found, err := tx.Toast(a.delivery.ToastID)
	if err != nil {
		return push.Endpoint{}, false, err
	}
	sub, subFound, err := tx.Subscription(a.delivery.SubscriptionID)
	if err != nil {
		return push.Endpoint{}, false, err
	}
	a.row, a.kind, a.sub = row, s.kinds.byName[row.Kind], sub
	switch {
	case !found || row.State != Open || a.kind == nil || !subFound:
		return push.Endpoint{}, false, s.settleDelivery(tx, a, DeliveryExpired, outcomeExpired)
	case !sub.ExpiresAt.IsZero() && !now.Before(sub.ExpiresAt):
		return push.Endpoint{}, false, s.prune(ctx, tx, a, pruneExpired)
	case sub.KeyID != key.keyID:
		return push.Endpoint{}, false, s.prune(ctx, tx, a, pruneKeyMismatch)
	}
	ep, err := s.backend.CheckSubscription(push.Subscription{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth})
	if err != nil {
		code := pruneRefused
		if perr, ok := errors.AsType[*push.Error](err); ok && perr.Reason == push.ReasonHost {
			code = pruneHostRemoved
		}
		return push.Endpoint{}, false, s.prune(ctx, tx, a, code)
	}
	a.host = ep.Host
	return ep, true, nil
}

// appChecks asks Active and Muted for an unlocked delivery: false or true
// settles it unsent, an error holds this attempt within its budget.
func (s *Service) appChecks(ctx context.Context, tx Tx, a *attempt) (done bool, err error) {
	active, aerr := s.cfg.Active(ctx, a.row.Receiver)
	muted, merr := false, error(nil)
	if s.cfg.Muted != nil && aerr == nil && active {
		muted, merr = s.cfg.Muted(ctx, a.row.Receiver, a.row.Kind, a.row.Subject)
	}
	switch {
	case aerr != nil || merr != nil:
		s.log().Log(ctx, slog.LevelDebug, "toast.delivery.attempt", "toast_id", a.row.ID, "subscription_id", a.sub.ID, "code", "held")
		return true, s.retry(ctx, tx, a, 0)
	case !active, muted:
		return true, s.settleDelivery(tx, a, DeliveryExpired, outcomeExpired)
	}
	return false, nil
}

// build answers a's message: the payload cut to push.MaxPayload, the TTL
// left, the level's Urgency (low for every fold and digest) and the Topic.
// A payload still over after every cut fails the delivery unsent.
func (s *Service) build(ctx context.Context, tx Tx, a *attempt, ep push.Endpoint, ttl time.Duration) (*attempt, error) {
	in, err := s.pushInput(ctx, tx, &a.row, a.kind, &a.sub, &a.delivery, ep)
	if err != nil {
		return nil, err
	}
	p, err := payload.Build(in)
	if errors.Is(err, payload.ErrOversize) {
		s.oversize(ctx, a.row.Kind)
		return nil, s.settleDelivery(tx, a, DeliveryFailed, outcomeFailed)
	} else if err != nil {
		return nil, err
	}
	topic, err := s.topic(a.row.Subject, a.sub.ID)
	if err != nil {
		return nil, err
	}
	urgency := a.kind.Level.urgency()
	if isGatherer(a.kind) {
		urgency = push.UrgencyLow
	}
	a.msg = push.Message{Payload: p.JSON, TTL: ttl, Urgency: urgency, Topic: topic}
	return a, nil
}

func (s *Service) oversize(ctx context.Context, kind string) {
	s.logOnceCtx(ctx, "oversize\x00"+kind, slog.LevelError, "toast.payload.oversize", "kind", kind)
}
