package toast

import (
	"slices"
	"time"
)

// The tables whose clear the reconcile acts on. Every clear of the grants'
// group reports subscriptions, a clear of installations reaching it through
// the cascade too; a clear of conditions empties them, so only a toasts
// clear leaves conditions to mark absent.
const (
	tableSubscriptions = "subscriptions"
	tableToasts        = "toasts"
)

// reconcile acts on the clears the store reported and acknowledges each by
// its token in tx. After a clear of the grants' group, every pending
// delivery whose subscription is gone settles expired and every
// installation left with no subscription takes EndedAt; the delivery pass
// finds no stored key and makes a new pair, as at a first start. After a
// clear of toasts, every condition is marked absent, so each kind's next
// Sync is its baseline, as it is after a clear of conditions.
func (s *Service) reconcile(tx Tx, now time.Time) error {
	clears, err := tx.Clears()
	if err != nil || len(clears) == 0 {
		return err
	}
	if cleared(clears, tableSubscriptions) {
		if err := expireOrphans(tx, now); err != nil {
			return err
		}
		if err := endEmptyInstallations(tx, now); err != nil {
			return err
		}
	}
	if cleared(clears, tableToasts) {
		if err := s.resetConditions(tx, now); err != nil {
			return err
		}
	}
	for i := range clears {
		if err := tx.AckClear(clears[i].Token); err != nil {
			return err
		}
	}
	return nil
}

func cleared(clears []Clear, table string) bool {
	return slices.ContainsFunc(clears, func(c Clear) bool { return c.Table == table })
}

// expireOrphans settles every pending delivery whose subscription is gone as
// expired, with nothing sent. A settled row leaves the due read, so each
// read takes the rows it keeps plus one batch more.
func expireOrphans(tx Tx, now time.Time) error {
	kept := map[[2]string]bool{}
	for {
		limit := len(kept) + batch
		rows, err := tx.DueDeliveries(farFuture, limit)
		if err != nil {
			return err
		}
		fresh := false
		for i := range rows {
			key := [2]string{rows[i].ToastID, rows[i].SubscriptionID}
			if kept[key] {
				continue
			}
			fresh = true
			live, err := expireOrphan(tx, &rows[i], now)
			if err != nil {
				return err
			}
			kept[key] = live
		}
		if !fresh || len(rows) < limit {
			return nil
		}
	}
}

// expireOrphan settles d expired when its subscription is gone, and
// reports whether it lives.
func expireOrphan(tx Tx, d *DeliveryRow, now time.Time) (bool, error) {
	_, live, err := tx.Subscription(d.SubscriptionID)
	if err != nil || live {
		return live, err
	}
	d.State, d.SettledAt = DeliveryExpired, now
	return false, tx.PutDelivery(*d)
}

// endEmptyInstallations sets EndedAt on each installation with no
// subscription left.
func endEmptyInstallations(tx Tx, now time.Time) error {
	h := heldBy{tx: tx, accounts: map[string]map[string]bool{}}
	for from := ""; ; {
		insts, next, err := tx.Installations(from, batch)
		if err != nil {
			return err
		}
		for i := range insts {
			if err := h.endIfUnheld(&insts[i], now); err != nil {
				return err
			}
		}
		if from = next; from == "" {
			return nil
		}
	}
}

// heldBy answers whether an installation has a subscription, reading each
// account's subscriptions once.
type heldBy struct {
	tx       Tx
	accounts map[string]map[string]bool // account to the installations its subscriptions name
}

// endIfUnheld sets in's EndedAt when it has none and no subscription
// names it.
func (h *heldBy) endIfUnheld(in *InstallationRow, now time.Time) error {
	if !in.EndedAt.IsZero() {
		return nil
	}
	held, err := h.holds(in)
	if err != nil || held {
		return err
	}
	in.EndedAt = now
	return h.tx.PutInstallation(*in)
}

func (h *heldBy) holds(in *InstallationRow) (bool, error) {
	held, ok := h.accounts[in.Account]
	if !ok {
		subs, err := h.tx.SubscriptionsOf(in.Account)
		if err != nil {
			return false, err
		}
		held = make(map[string]bool, len(subs))
		for i := range subs {
			held[subs[i].Installation] = true
		}
		h.accounts[in.Account] = held
	}
	return held[in.ID], nil
}

// resetConditions marks every condition of the table's kinds absent, the
// kind's own baseline row among them, so the next Sync baselines, or raises
// what it finds for a RaiseAfterClear kind.
func (s *Service) resetConditions(tx Tx, now time.Time) error {
	for i := range s.cfg.Table.Kinds {
		conds, err := drain(tx.ConditionsOf(s.cfg.Table.Kinds[i].Name))
		if err != nil {
			return err
		}
		for j := range conds {
			c := &conds[j]
			if !c.Present {
				continue
			}
			c.Present, c.ClearedAt, c.Toast = false, now, ""
			if err := tx.PutCondition(*c); err != nil {
				return err
			}
		}
	}
	return nil
}
