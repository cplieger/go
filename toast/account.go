package toast

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast/internal/store"
)

// ReadCursor answers the stored cursor; found is false after a first start.
// After a restore or a way back Seq is 0 under the epoch of that state: the log
// is read again from its beginning, or [Service.Discontinue] skips what it no
// longer holds, or [Service.Reset] a store of other accounts.
func (s *Service) ReadCursor(ctx context.Context, tx *sqlitestore.Tx) (c Cursor, found bool, err error) {
	stored, found, err := store.In(ctx, tx, s.clock.Now, s.bound).Cursor()
	return Cursor(stored), found, err
}

// Advance writes the cursor, in the save that raised its entries' toasts and
// applied their ends. No push goes out while it lies behind Config.Head.
func (s *Service) Advance(ctx context.Context, tx *sqlitestore.Tx, c Cursor) error {
	return s.in(ctx, tx, func(tx *store.Tx) error { return tx.PutCursor(store.Cursor(c)) })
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
func (s *Service) EndGrants(ctx context.Context, tx *sqlitestore.Tx, e End) error {
	if e.Seq == 0 {
		return errEndSeq
	}
	return s.in(ctx, tx, func(tx *store.Tx) error {
		rows, err := tx.SubscriptionsOf(e.Account)
		if err != nil {
			return err
		}
		for i := range rows {
			r := &rows[i]
			if r.EndSeq != 0 || !e.ends(r) {
				continue
			}
			r.EndSeq = e.Seq
			if err := tx.PutSubscription(r); err != nil {
				return err
			}
			if err := tx.EndEmptyInstallation(r.Installation); err != nil {
				return err
			}
		}
		return nil
	})
}

// ends reports whether e ends grant r.
func (e *End) ends(r *store.Subscription) bool {
	if !e.AccountWide {
		return slices.Contains(e.Sessions, r.RenewedBy)
	}
	kept := e.KeptSession != "" && r.Installation == e.Tag && r.RenewedBy == e.KeptSession
	return !kept
}

// Forget marks a deleted account's data for removal; toast deletes its
// toasts, windows, deliveries, installations, subscriptions and preferences
// once every locked delivery owed to it has settled. Call it after EndGrants,
// in the cursor's save.
func (s *Service) Forget(ctx context.Context, tx *sqlitestore.Tx, account string) error {
	return s.in(ctx, tx, func(tx *store.Tx) error { return tx.Forget(account) })
}

// forgetPass deletes the data of each forgotten account that is owed no
// pending locked delivery, a piece in each save. A read finds them, so a pass
// with none writes nothing. The mark goes with the last piece, so a stop in
// between goes on at the next start.
func (s *Service) forgetPass(ctx context.Context) error {
	var ready []string
	if err := s.read(ctx, func(tx *store.Tx) (err error) {
		ready, err = tx.Forgettable(s.clock.Now())
		return err
	}); err != nil {
		return err
	}
	for _, account := range ready {
		for done := false; !done; {
			if err := s.save(ctx, func(tx *store.Tx) (err error) {
				done, err = tx.DeleteAccount(account)
				return err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Discontinue ends every grant, deleting its subscriptions with what was
// still to be sent to them, and sets the cursor to head; installations and
// stop markers stay. For a lost continuity.
func (s *Service) Discontinue(ctx context.Context, tx *sqlitestore.Tx, head uint64) error {
	return s.in(ctx, tx, func(tx *store.Tx) error {
		c, _, err := tx.Cursor()
		if err != nil {
			return err
		}
		n, err := tx.DeleteSubscriptions()
		if err != nil {
			return err
		}
		if err := tx.PutCursor(store.Cursor{Seq: head, Epoch: c.Epoch}); err != nil {
			return err
		}
		s.log().Log(ctx, slog.LevelWarn, "toast.grants.discontinued", "head", head, "grants", n)
		return nil
	})
}

// Reset deletes every installation, subscription, delivery, preference,
// condition, window and toast, makes a new VAPID key pair, and sets
// the cursor to head under epoch. For a replaced accounts store. The senders and
// Key move to the new pair once the save is stored.
func (s *Service) Reset(ctx context.Context, tx *sqlitestore.Tx, epoch string, head uint64) error {
	return s.in(ctx, tx, func(tx *store.Tx) error {
		if err := tx.DeletePeople(); err != nil {
			return err
		}
		if err := tx.PutCursor(store.Cursor{Seq: head, Epoch: epoch}); err != nil {
			return err
		}
		if _, err := s.newKey(tx); err != nil {
			return err
		}
		s.log().Log(ctx, slog.LevelWarn, "toast.people.reset", "head", head)
		return nil
	})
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
	err = s.read(ctx, func(tx *store.Tx) error {
		_, refused, txErr := s.proveIn(tx, account, &proof, false)
		proven = refused != Unknown
		return txErr
	})
	if err != nil || !proven {
		return "", err
	}
	return proof.Installation, nil
}
