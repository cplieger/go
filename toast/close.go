package toast

// Cause is why the app closes a toast.
type Cause uint8

// The app's close causes.
const (
	Resolved Cause = iota + 1
	Muted
)

func (c Cause) closeCause() CloseCause {
	if c == Muted {
		return CauseMuted
	}
	return CauseResolved
}

// The calls and codes toast.call.refused names.
const (
	callClose       = "close"
	callClosePrefix = "close_prefix"
	codeLocked      = "locked"
	codePrefix      = "prefix"
)

// Close closes every open toast with subject, for every receiver, in txn,
// and cancels the subject's pending and held browser deliveries, whatever
// the cause. A Close with cause Muted leaves a LockedBoth toast open and
// logs it once, because no mute ends the always-on set.
func (s *Service) Close(txn Txn, subject string, cause Cause) error {
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	rows, err := drain(tx.ToastsBySubject(subject))
	if err != nil {
		return err
	}
	for i := range rows {
		if err := s.closeRow(tx, &rows[i], cause); err != nil {
			return err
		}
	}
	return nil
}

// closeRow closes one row of a subject the app ends. No mute ends a locked
// row, nor what one its receiver closed still sends.
func (s *Service) closeRow(tx Tx, row *ToastRow, cause Cause) error {
	switch {
	case row.Locked && cause == Muted:
		if row.State == Open {
			s.refused(callClose, codeLocked)
		}
		return nil
	case stillOwed(row):
		return s.expirePending(tx, row.ID)
	case row.State != Open:
		return nil
	}
	return s.closeIfOpen(tx, row.ID, cause.closeCause())
}

// stillOpen rereads a row a walk answered before its own writes, since a
// member's close can close its fold first.
func (*Service) stillOpen(tx Tx, id string) (ToastRow, bool, error) {
	row, found, err := tx.Toast(id)
	return row, found && row.State == Open, err
}

// closeIfOpen closes the row id with cause when it is still open.
func (s *Service) closeIfOpen(tx Tx, id string, cause CloseCause) error {
	row, open, err := s.stillOpen(tx, id)
	if err != nil || !open {
		return err
	}
	return s.endRow(tx, &row, Closed, cause)
}

// ClosePrefix closes every open toast whose subject starts with prefix, for
// every receiver, in txn, each as Close closes it. The app ends a prefix at
// its own separator, so "entry:12:" never reaches "entry:123:". It closes
// members before folds and digests, so a fold its members emptied closes
// with their cause, and skips every LockedBoth toast, whatever the cause,
// logging it once. An empty prefix, or one over 128 bytes, closes nothing
// and is logged once.
func (s *Service) ClosePrefix(txn Txn, prefix string, cause Cause) error {
	if prefix == "" || len(prefix) > maxSubject {
		s.refused(callClosePrefix, codePrefix)
		return nil
	}
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	var gatherers []string
	for from := ""; ; {
		rows, next, err := tx.OpenToastsByPrefix(prefix, from, batch)
		if err != nil {
			return err
		}
		if gatherers, err = s.closeBatch(tx, rows, cause, gatherers); err != nil {
			return err
		}
		if from = next; from == "" {
			break
		}
	}
	for _, id := range gatherers {
		if err := s.closeIfOpen(tx, id, cause.closeCause()); err != nil {
			return err
		}
	}
	return nil
}

// closeBatch closes one prefix batch's unlocked members and answers its
// folds and digests appended to gatherers, closed after the last batch.
func (s *Service) closeBatch(tx Tx, rows []ToastRow, cause Cause, gatherers []string) ([]string, error) {
	for i := range rows {
		switch row := &rows[i]; {
		case row.Locked:
			s.refused(callClosePrefix, codeLocked)
		case isGatherer(s.kinds.byName[row.Kind]):
			gatherers = append(gatherers, row.ID)
		default:
			if err := s.endRow(tx, row, Closed, cause.closeCause()); err != nil {
				return nil, err
			}
		}
	}
	return gatherers, nil
}

// endRow ends an open row with state and cause: it cancels what the row has
// not sent, and runs the fold rules. A locked row its receiver dismissed or
// saw keeps its sends, so whoever holds one of their sessions cannot stop a
// notice about it. A member leaves its window, which
// closes the window's fold or digest with the member's state and cause when
// it was the last open one; a fold or digest that ends otherwise closes
// each member that delivers only through it, as folded.
func (s *Service) endRow(tx Tx, row *ToastRow, state State, cause CloseCause) error {
	now := s.clock.Now()
	row.State, row.Cause, row.ClosedAt, row.UpdatedAt = state, cause, now, now
	if row.Push.State != PushSent {
		row.Push = Push{State: PushNone}
	}
	if err := tx.PutToast(*row); err != nil {
		return err
	}
	if !stillOwed(row) {
		if err := s.expirePending(tx, row.ID); err != nil {
			return err
		}
	}
	k := s.kinds.byName[row.Kind]
	if isGatherer(k) {
		return s.endGatherer(tx, row, k)
	}
	if row.Window == "" {
		return nil
	}
	return s.leaveWindow(tx, row.Window, "", state, cause)
}

// stillOwed reports whether a closed row's pending deliveries still go: a
// locked one's, when its receiver or a newer one on its subject closed it,
// and not the app or its TTL.
func stillOwed(row *ToastRow) bool {
	return row.Locked && (row.State == Dismissed || row.State == Seen || row.Cause == CauseSuperseded)
}

// sendsYet reports whether row's pending deliveries may still go.
func sendsYet(row *ToastRow) bool { return row.State == Open || stillOwed(row) }

// expirePending settles the toast's pending deliveries as expired, unsent.
func (s *Service) expirePending(tx Tx, toastID string) error {
	ds, err := tx.DeliveriesOf(toastID)
	if err != nil {
		return err
	}
	for i := range ds {
		if ds[i].State == DeliveryPending {
			ds[i].State, ds[i].SettledAt = DeliveryExpired, s.clock.Now()
			if err := tx.PutDelivery(ds[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// leaveWindow takes one open member from window, and from its count key
// when key is set, as a member's move to another kind does. The last open
// member's leave closes the fold or digest that still shows the window; a
// settled window left with no open member is deleted.
func (s *Service) leaveWindow(tx Tx, id, key string, state State, cause CloseCause) error {
	w, found, err := tx.Window(id)
	if err != nil || !found {
		return err
	}
	w.Open--
	if key != "" && w.Counts[key] > 0 {
		w.Counts[key]--
	}
	if w.Open <= 0 && w.Settled {
		err = tx.DeleteWindow(id)
	} else {
		err = tx.PutWindow(w)
	}
	if err != nil {
		return err
	}
	if w.Open > 0 || w.Toast == "" {
		return nil
	}
	g, open, err := s.stillOpen(tx, w.Toast)
	if err != nil || !open || g.Window != id {
		return err
	}
	return s.endRow(tx, &g, state, cause)
}

// endGatherer closes the members that deliver only through the ended fold
// or digest g, except those a Carry digest carries to its next window. A
// burst fold's members stay open under it until their own close.
func (s *Service) endGatherer(tx Tx, g *ToastRow, k *Kind) error {
	if !gatheredOnly(k) || k.Digest != nil && k.Digest.Carry && g.Cause != CauseSuperseded {
		return nil
	}
	members, err := drain(tx.Members(g.Window))
	if err != nil {
		return err
	}
	for i := range members {
		m := &members[i]
		if m.ID == g.ID || m.State != Open || m.Fold != g.ID {
			continue
		}
		if err := s.endRow(tx, m, Closed, CauseFolded); err != nil {
			return err
		}
	}
	return nil
}
