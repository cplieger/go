package toast

import (
	"slices"

	"github.com/cplieger/go/toast/internal/store"
)

// eligible reports whether row's Devices filter makes sub eligible now.
// Only a grant that is live now gets anything, but for a locked row under
// AtSeq: a notice about a change of the account also reaches a grant that this
// entry or a later one ended. Under AtSeq a grant must predate the entry.
func eligible(sub *store.Subscription, row *store.Toast) bool {
	switch row.Devices {
	case store.DevicesAtSeq:
		live := sub.EndSeq == 0 || row.Locked && sub.EndSeq >= row.Seq
		return sub.CreatedSeq < row.Seq && live
	case store.DevicesCurrent:
		return sub.EndSeq == 0 && slices.Contains(row.Grants, sub.ID)
	default:
		return sub.EndSeq == 0
	}
}

// liveGrants answers the ids of account's live subscriptions.
func liveGrants(tx *store.Tx, account string) ([]string, error) {
	subs, err := tx.SubscriptionsOf(account)
	if err != nil {
		return nil, err
	}
	var ids []string
	for i := range subs {
		if subs[i].EndSeq == 0 {
			ids = append(ids, subs[i].ID)
		}
	}
	return ids, nil
}

// lockedDeliveries writes a locked row's deliveries in the raise's own
// save, one pending now per eligible subscription, with no hold, and
// sets the row's push state from them.
func (s *Service) lockedDeliveries(tx *store.Tx, row *store.Toast) error {
	subs, err := tx.SubscriptionsOf(row.Receiver)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	row.Push = store.Push{State: PushNone}
	for i := range subs {
		if !eligible(&subs[i], row) {
			continue
		}
		d := store.Delivery{ToastID: row.ID, SubscriptionID: subs[i].ID, NextAt: now, State: store.DeliveryPending, Locked: true}
		if err := tx.PutDelivery(&d); err != nil {
			return err
		}
		row.Push = store.Push{State: PushSent}
	}
	return nil
}
