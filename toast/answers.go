package toast

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/toast/internal/policy"
	"github.com/cplieger/go/webpush"
)

// The codes toast.subscription.pruned names.
const (
	pruneGone        = "gone"
	pruneHostRemoved = "host_removed"
	pruneRefused     = "refused"
	pruneKeyMismatch = "key_mismatch"
	pruneExpired     = "expired"
)

// record writes what a's send answered. The subscription's own effects,
// a prune and its last push times, apply even when the delivery settled
// meanwhile; the delivery's apply only while it is still pending.
func (s *Service) record(ctx context.Context, tx Tx, a *attempt, res *webpush.Result, err error) error {
	now := s.clock.Now()
	perr, _ := errors.AsType[*webpush.Error](err)
	held, _ := errors.AsType[*callgate.RefusedError](err)
	s.log().Log(ctx, slog.LevelDebug, "toast.delivery.attempt", attemptAttrs(a, res, perr)...)
	switch {
	case held != nil:
		return s.waitHold(ctx, tx, a, held.Until)
	case perr == nil && err != nil:
		return s.retry(ctx, tx, a, 0)
	}
	if perr != nil {
		return s.refusedSend(ctx, tx, a, perr)
	}
	if err := touch(tx, a.sub.ID, now, res.Outcome == webpush.Accepted); err != nil {
		return err
	}
	return s.answered(ctx, tx, a, res)
}

// touch records a send's time on its subscription, unless the subscription
// went while the send ran.
func touch(tx Tx, id string, now time.Time, ok bool) error {
	sub, found, err := tx.Subscription(id)
	if err != nil || !found {
		return err
	}
	sub.LastPushAt = now
	if ok {
		sub.LastOKAt = now
	}
	return tx.PutSubscription(sub)
}

func attemptAttrs(a *attempt, res *webpush.Result, perr *webpush.Error) []any {
	attrs := []any{"push_host", a.host, "toast_id", a.row.ID, "subscription_id", a.sub.ID}
	if perr != nil {
		return append(attrs, "code", string(perr.Reason), "cause", perr.Cause())
	}
	return append(attrs, "status", res.Status)
}

// answered acts on a push host's answer; docs/events.md lists what each
// answer logs.
func (s *Service) answered(ctx context.Context, tx Tx, a *attempt, res *webpush.Result) error {
	switch res.Outcome {
	case webpush.Accepted:
		s.accepting(ctx, a.host)
		return s.accept(tx, a)
	case webpush.Gone:
		return s.prune(ctx, tx, a, pruneGone)
	case webpush.TooLarge:
		s.oversize(ctx, a.row.Kind)
		return s.settleDelivery(tx, a, DeliveryFailed, outcomeFailed)
	case webpush.Unauthorized, webpush.Rejected:
		return s.refusal(ctx, tx, a, refusalCode(res, nil))
	default:
		return s.retry(ctx, tx, a, res.RetryAfter)
	}
}

// refusedSend acts on webpush's typed error: a transport failure retries as
// an unavailable answer; a proxy failure is the host's refusal state; a
// payload refusal fails the delivery; anything else is a bug in toast's own
// message and fails the delivery, logged once at error.
func (s *Service) refusedSend(ctx context.Context, tx Tx, a *attempt, perr *webpush.Error) error {
	switch perr.Reason {
	case webpush.ReasonTransport:
		return s.retry(ctx, tx, a, 0)
	case webpush.ReasonProxy:
		return s.refusal(ctx, tx, a, refusalCode(nil, perr))
	case webpush.ReasonPayload:
		s.oversize(ctx, a.row.Kind)
	default:
		s.logOnceCtx(ctx, "send\x00"+string(perr.Reason), slog.LevelError, "toast.send.refused", "code", string(perr.Reason))
	}
	return s.settleDelivery(tx, a, DeliveryFailed, outcomeFailed)
}

// refusal starts the host's refusal state; the subscription is kept, an
// unlocked delivery fails and a locked one keeps its schedule.
func (s *Service) refusal(ctx context.Context, tx Tx, a *attempt, code string) error {
	s.refusing(ctx, a.host, code)
	if !a.row.Locked {
		return s.settleDelivery(tx, a, DeliveryFailed, outcomeFailed)
	}
	return s.retry(ctx, tx, a, 0)
}

// retry counts the attempt and schedules the next one within its budget;
// past it an unlocked delivery fails and a locked one, out of TTL, expires.
func (s *Service) retry(ctx context.Context, tx Tx, a *attempt, retryAfter time.Duration) error {
	now := s.clock.Now()
	d := &a.delivery
	if d.FirstAt.IsZero() {
		d.FirstAt = now
	}
	d.Attempts++
	next, ok := policy.NextAttempt(&policy.Retry{
		First: d.FirstAt, Now: now, Expires: a.row.ExpiresAt, RetryAfter: retryAfter, Attempts: d.Attempts, Locked: d.Locked,
	})
	if !ok {
		return s.spent(ctx, tx, a)
	}
	d.NextAt = next
	return s.putPending(tx, a, outcomeRetried)
}

// waitHold moves a delivery the host's gate refused, which sent nothing, to
// the hold's end, a wall-clock time, without counting an attempt.
func (s *Service) waitHold(ctx context.Context, tx Tx, a *attempt, until time.Time) error {
	if until.IsZero() {
		return s.retry(ctx, tx, a, 0)
	}
	now := s.clock.Now()
	d := &a.delivery
	if d.FirstAt.IsZero() {
		d.FirstAt = now
	}
	// At least a second: a hold read just as it ends would hand the
	// delivery straight back.
	next := now.Add(max(time.Until(until), time.Second))
	if !policy.InBudget(d.FirstAt, next, a.row.ExpiresAt, d.Locked) {
		return s.spent(ctx, tx, a)
	}
	d.NextAt = next
	return s.putPending(tx, a, "")
}

// spent ends a delivery out of its budget.
func (s *Service) spent(ctx context.Context, tx Tx, a *attempt) error {
	if a.delivery.Locked {
		return s.settleDelivery(tx, a, DeliveryExpired, outcomeExpired)
	}
	s.log().Log(ctx, slog.LevelWarn, "toast.delivery.budget_spent", "kind", a.row.Kind, "push_host", a.host)
	return s.settleDelivery(tx, a, DeliveryFailed, outcomeFailed)
}

// putPending writes a's delivery back pending, while it still is a's.
func (*Service) putPending(tx Tx, a *attempt, outcome string) error {
	if _, own, err := standing(tx, a); err != nil || !own {
		return err
	}
	if outcome != "" {
		a.outcomes = append(a.outcomes, outcome)
	}
	return tx.PutDelivery(a.delivery)
}

// settleDelivery ends a's delivery in state, while it is still a's.
func (s *Service) settleDelivery(tx Tx, a *attempt, state DeliveryState, outcome string) error {
	if _, own, err := standing(tx, a); err != nil || !own {
		return err
	}
	a.delivery.State, a.delivery.SettledAt = state, s.clock.Now()
	a.outcomes = append(a.outcomes, outcome)
	return tx.PutDelivery(a.delivery)
}

// accept records that a's subscription has the toast, whatever became of
// the delivery while its send ran: newer words then replace it, and a close
// takes it away.
func (s *Service) accept(tx Tx, a *attempt) error {
	d, own, err := standing(tx, a)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	a.outcomes = append(a.outcomes, outcomeAccepted)
	switch {
	case d.ToastID == "":
		return nil
	case own:
		d.State, d.SettledAt = DeliveryAccepted, now
	case d.State == DeliveryPending:
		d.NextAt = policy.CoalesceAt(now, now)
	}
	d.HasAt = now
	return tx.PutDelivery(d)
}

// standing answers a's delivery as it stands now, the zero row once it is
// gone, and whether it is still a's: pending, and for the words a sends.
func standing(tx Tx, a *attempt) (d DeliveryRow, own bool, err error) {
	ds, err := tx.DeliveriesOf(a.delivery.ToastID)
	if err != nil {
		return d, false, err
	}
	d, _ = deliveryTo(ds, a.delivery.SubscriptionID)
	return d, d.State == DeliveryPending && d.Turn == a.delivery.Turn, nil
}

// prune deletes a's subscription and this delivery on a definitive answer,
// and ends its installation when that was its last live grant. The
// subscription's other deliveries settle expired as they come due.
func (s *Service) prune(ctx context.Context, tx Tx, a *attempt, code string) error {
	if err := tx.DeleteSubscription(a.sub.ID); err != nil {
		return err
	}
	if err := tx.DeleteDelivery(a.delivery.ToastID, a.delivery.SubscriptionID); err != nil {
		return err
	}
	a.outcomes = append(a.outcomes, outcomePruned)
	host := a.host
	if host == "" {
		host = a.sub.PushHost
	}
	s.log().Log(ctx, slog.LevelInfo, "toast.subscription.pruned", "subscription_id", a.sub.ID, "push_host", host, "code", code)
	return endIfEmpty(tx, a.sub.Account, a.sub.Installation, s.clock.Now())
}

// logOnceCtx writes one line the first time key is seen in this process.
func (s *Service) logOnceCtx(ctx context.Context, key string, level slog.Level, msg string, args ...any) {
	if _, seen := s.once.LoadOrStore(key, true); !seen {
		s.log().Log(ctx, level, msg, args...)
	}
}

func (s *Service) logOnce(key string, level slog.Level, msg string, args ...any) {
	s.logOnceCtx(context.Background(), key, level, msg, args...)
}
