package toast

import "slices"

// eligible reports whether row's Devices filter makes sub eligible now.
// Under AtSeq a grant must predate the entry; a locked row also reaches a
// grant this entry or a later one ended, an unlocked one only a grant still
// live after it.
func eligible(sub *SubscriptionRow, row *ToastRow) bool {
	switch row.Devices {
	case DevicesAtSeq:
		live := sub.EndSeq == 0 || sub.EndSeq > row.Seq || row.Locked && sub.EndSeq == row.Seq
		return sub.CreatedSeq < row.Seq && live
	case DevicesCurrent:
		return sub.EndSeq == 0 && slices.Contains(row.Grants, sub.ID)
	default:
		return sub.EndSeq == 0
	}
}

// liveGrants answers the ids of account's live subscriptions.
func liveGrants(tx Tx, account string) ([]string, error) {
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
// transaction, one pending now per eligible subscription, with no hold, and
// sets the row's push state from them.
func (s *Service) lockedDeliveries(tx Tx, row *ToastRow) error {
	subs, err := tx.SubscriptionsOf(row.Receiver)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	row.Push = Push{State: PushNone}
	for i := range subs {
		if !eligible(&subs[i], row) {
			continue
		}
		d := DeliveryRow{ToastID: row.ID, SubscriptionID: subs[i].ID, NextAt: now, State: DeliveryPending, Locked: true}
		if err := tx.PutDelivery(d); err != nil {
			return err
		}
		row.Push = Push{State: PushSent}
	}
	return nil
}
