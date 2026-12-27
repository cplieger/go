package toast

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"
)

// ReadCursor answers the stored cursor; found is false after a first start,
// a clear of the grants' group or a restore.
func (s *Service) ReadCursor(txn Txn) (c Cursor, found bool, err error) {
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return Cursor{}, false, err
	}
	return tx.Cursor()
}

// Advance writes the cursor and the revocation checkpoint to c.Seq, in the
// transaction that raised c's entries and applied their ends.
func (s *Service) Advance(txn Txn, c Cursor) error {
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	return tx.PutCursorAndCheckpoint(c)
}

// End is one security-log entry's end of sessions.
type End struct {
	Account     string
	KeptSession string   // the session an AccountWide entry kept, "" for none
	Tag         string   // the change's Tag: the installation that made it, "" for none
	Sessions    []string // the sessions the entry lists as ended
	Seq         uint64   // the entry's Seq, written as each ended grant's end_seq
	AccountWide bool     // the entry is marked AccountWide
}

var errEndSeq = errors.New("toast: EndGrants with Seq 0, which no log entry has")

// EndGrants applies e: a listed session ends the grants it renewed; an
// AccountWide end ends every grant of the account except the one whose
// installation is Tag and whose renewed_by is KeptSession. A disable or a
// delete leads its change, and its end is an AccountWide entry with no kept
// session, so it ends every grant of the account. An ended grant keeps its
// row, owed its locked deliveries up to its end_seq, and its installation
// is ended once it holds no live grant.
func (s *Service) EndGrants(txn Txn, e End) error {
	if e.Seq == 0 {
		return errEndSeq
	}
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	rows, err := tx.SubscriptionsOf(e.Account)
	if err != nil {
		return err
	}
	var touched []string
	for i := range rows {
		r := &rows[i]
		if r.EndSeq != 0 || !e.ends(r) {
			continue
		}
		r.EndSeq = e.Seq
		if err := tx.PutSubscription(*r); err != nil {
			return err
		}
		if !slices.Contains(touched, r.Installation) {
			touched = append(touched, r.Installation)
		}
	}
	now := s.clock.Now()
	for _, id := range touched {
		if err := endIfEmpty(tx, e.Account, id, now); err != nil {
			return err
		}
	}
	return nil
}

// ends reports whether e ends grant r.
func (e *End) ends(r *SubscriptionRow) bool {
	if !e.AccountWide {
		return slices.Contains(e.Sessions, r.RenewedBy)
	}
	kept := e.KeptSession != "" && r.Installation == e.Tag && r.RenewedBy == e.KeptSession
	return !kept
}

// Forget marks a deleted account's data for removal; toast deletes its
// toasts, windows, deliveries, installations, subscriptions and preferences
// in one transaction once every locked delivery owed to it has settled.
// Call it after EndGrants, in the cursor's transaction.
func (s *Service) Forget(txn Txn, account string) error {
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	return tx.MarkForgotten(account)
}

// forgetPass deletes, in one Update, the data of each forgotten account
// that is owed no pending locked delivery. A View decides which accounts
// are ready, so a pass with none ready writes nothing; the Update checks
// each again before it deletes.
func (s *Service) forgetPass(ctx context.Context) error {
	now := s.clock.Now()
	var ready []string
	if err := s.cfg.Store.View(ctx, func(tx Tx) (txErr error) {
		ready, txErr = readyToForget(tx, now)
		return txErr
	}); err != nil || len(ready) == 0 {
		return err
	}
	return s.cfg.Store.Update(ctx, func(tx Tx) error {
		for _, a := range ready {
			owed, err := owesLocked(tx, a, now)
			if err == nil && !owed {
				err = tx.DeleteAccount(a)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// readyToForget answers the forgotten accounts owed no pending locked
// delivery in the first page that holds any, reading on past pages whose
// accounts all still owe one, so those never hide the accounts after them.
// It answers none when no page holds one.
func readyToForget(tx Tx, now time.Time) ([]string, error) {
	for from := ""; ; {
		accounts, next, err := tx.Forgotten(from, batch)
		if err != nil {
			return nil, err
		}
		var ready []string
		for _, a := range accounts {
			owed, err := owesLocked(tx, a, now)
			if err != nil {
				return nil, err
			}
			if !owed {
				ready = append(ready, a)
			}
		}
		if from = next; len(ready) > 0 || from == "" {
			return ready, nil
		}
	}
}

// owesLocked reports whether a locked toast of account still has a pending
// delivery.
func owesLocked(tx Tx, account string, now time.Time) (bool, error) {
	for from := ""; ; {
		rows, next, err := tx.ToastsOf(account, Range{From: from, Limit: batch})
		if err != nil {
			return false, err
		}
		if owed, err := pendingLocked(tx, rows, now); err != nil || owed {
			return owed, err
		}
		if from = next; from == "" {
			return false, nil
		}
	}
}

// pendingLocked reports whether a locked row of rows has a pending delivery
// within its TTL at now: one past it is sent no more.
func pendingLocked(tx Tx, rows []ToastRow, now time.Time) (bool, error) {
	for i := range rows {
		if end := rows[i].ExpiresAt; !rows[i].Locked || !end.IsZero() && !end.After(now) {
			continue
		}
		ds, err := tx.DeliveriesOf(rows[i].ID)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(ds, func(d DeliveryRow) bool { return d.State == DeliveryPending }) {
			return true, nil
		}
	}
	return false, nil
}

// Discontinue ends every grant, deleting its subscriptions and settling
// their pending deliveries as expired, and sets the cursor and the
// checkpoint to head; installations and stop markers stay. For a lost
// continuity.
func (s *Service) Discontinue(txn Txn, head uint64) error {
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	c, _, err := tx.Cursor()
	if err != nil {
		return err
	}
	n, err := endEveryGrant(tx, s.clock.Now())
	if err != nil {
		return err
	}
	if err := tx.PutCursorAndCheckpoint(Cursor{Seq: head, Epoch: c.Epoch}); err != nil {
		return err
	}
	s.log().Log(context.Background(), slog.LevelWarn, "toast.grants.discontinued", "head", head, "grants", n)
	return nil
}

// Reset deletes every installation, subscription, delivery, preference,
// condition, window and toast row, makes a new VAPID key pair under epoch,
// and sets the cursor and checkpoint to head. For a replaced accounts
// store. The senders and Key move to the new pair once the transaction
// commits.
func (s *Service) Reset(txn Txn, epoch string, head uint64) error {
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	if err := tx.DeletePeople(); err != nil {
		return err
	}
	if err := tx.PutCursorAndCheckpoint(Cursor{Seq: head, Epoch: epoch}); err != nil {
		return err
	}
	if _, err := s.newKey(tx); err != nil {
		return err
	}
	s.log().Log(context.Background(), slog.LevelWarn, "toast.people.reset", "head", head)
	return nil
}

// VerifyProof answers the installation id when header is a proof of an
// installation of account under the current epoch, for a route that tags
// the installation an account-wide end keeps. It answers "" and nil for a
// header that is no such proof: malformed, unknown, wrong or of another
// epoch; a stopped installation still proves. It answers "" and the
// store's error when the read fails. It only reads.
func (s *Service) VerifyProof(ctx context.Context, account, header string) (installation string, err error) {
	proof, perr := ParseProof(header)
	if perr != nil {
		return "", nil //nolint:nilerr // a malformed header proves no installation
	}
	var proven bool
	err = s.cfg.Store.View(ctx, func(tx Tx) error {
		_, refused, txErr := s.proveIn(tx, account, &proof, false)
		proven = refused != Unknown
		return txErr
	})
	if err != nil || !proven {
		return "", err
	}
	return proof.Installation, nil
}
