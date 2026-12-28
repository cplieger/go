package toast

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/cplieger/go/toast/internal/store"
)

const (
	maxSubscriptions = 20
	subscribesPerHr  = 10
	maxLang          = 35
	// maxOrigin is scheme://host:port at its longest: "https://", a
	// 253-byte host and ":65535".
	maxOrigin = 267
	// rebindWait bounds a rebind's wait for the cursor, and rebindPoll
	// is how often it reads it meanwhile.
	rebindWait = 10 * time.Second
	rebindPoll = 250 * time.Millisecond
)

// KeyInfo is what a page needs before it subscribes.
type KeyInfo struct {
	PublicKey     string // the browser's applicationServerKey: unpadded base64url of the uncompressed point
	KeyID         string
	AccountsEpoch string
}

// Key answers the VAPID public key, as the current sender's PublicKey()
// writes it, and the accounts epoch. It answers ErrStarting before Ready or
// while the key is not open, and ErrStarting wrapping the cause when the
// stored pair cannot be read or opened again.
func (s *Service) Key(ctx context.Context) (KeyInfo, error) {
	if !s.Ready() {
		return KeyInfo{}, ErrStarting
	}
	k, err := s.syncKey(ctx)
	switch {
	case err != nil:
		return KeyInfo{}, fmt.Errorf("%w: %w", ErrStarting, err)
	case k == nil:
		return KeyInfo{}, ErrStarting
	}
	var c store.Cursor
	err = s.read(ctx, func(tx *store.Tx) (txErr error) {
		c, _, txErr = tx.Cursor()
		return txErr
	})
	if err != nil {
		return KeyInfo{}, err
	}
	return KeyInfo{PublicKey: k.sender.PublicKey(), KeyID: k.keyID, AccountsEpoch: c.Epoch}, nil
}

// syncKey answers the open key, opened again first when the stored pair is
// another one, as after Reset: the stored row is the truth, the sender a
// cache of it.
func (s *Service) syncKey(ctx context.Context) (*keyState, error) {
	k := s.key.Load()
	if k == nil {
		return nil, nil
	}
	var stored string
	err := s.read(ctx, func(tx *store.Tx) error {
		row, _, err := tx.ServerKey()
		stored = row.KeyID
		return err
	})
	if err != nil || stored == k.keyID {
		return k, err
	}
	if err := s.openKey(ctx); err != nil {
		return nil, err
	}
	return s.key.Load(), nil
}

// Subscription is the browser's push subscription as a page sends it: the
// endpoint and the two keys of PushSubscription.toJSON(). Subscribe and
// Resubscribe check it with webpush's CheckSubscription, which runs every
// check a send runs on it with no network call, so toast checks no
// encoding itself.
type Subscription struct {
	Endpoint string // https, no port, no userinfo or fragment, at most 1,024 bytes, a listed push host
	P256dh   string // base64url of a 65-byte uncompressed P-256 point
	Auth     string // base64url of exactly 16 bytes
}

// SubscribeRequest is the body create and resubscribe share.
type SubscribeRequest struct {
	Expires  time.Time // the body's expirationTime; zero for null; past it the sender prunes the subscription with no send
	Private  *bool     // nil is true
	Replaces *Binding  // resubscribe only: the old subscription a refresh replaces; Subscribe never reads it
	Subscription
	Lang   string // BCP 47, at most 35 bytes, language.Parse accepts it
	TZ     string // optional IANA zone, at most 64 bytes; seeds a preference row with none
	Origin string // the matched authority-list entry, as scheme://host[:port], at most 267 bytes; the HTTP layer supplies it
}

// Binding names one subscription and its binding id.
type Binding struct{ ID, Binding string }

// Created is a press's answer: the one place a proof is returned.
type Created struct {
	ID, Binding, Installation string
	Proof                     string // the header form, shown once
}

// Outcome is a resubscribe's or a rebind's result.
type Outcome uint8

// The outcomes.
const (
	Written Outcome = iota + 1 // a new row: 201 on resubscribe
	Repeat                     // an exact repeat: 200 with the stored row
	Stopped                    // the installation carries a stop marker; nothing written
	Unknown                    // no such installation, a wrong proof or another epoch; nothing written
	Renewed                    // a rebind renewed the grant
)

// Resubscribed is a resubscribe's answer.
type Resubscribed struct {
	Binding Binding // set for Written and Repeat
	Outcome Outcome
}

// RebindRequest is a rebind's body.
type RebindRequest struct {
	Private *bool // nil keeps the stored value
	Lang    string
}

// Rebound is a rebind's answer.
type Rebound struct {
	Binding string  // set for Renewed
	Outcome Outcome // Renewed, Stopped or Unknown
}

// Grant is one live delivery grant on the /account list.
type Grant struct {
	CreatedAt time.Time
	RenewedAt time.Time
	ID        string
	Device    string
	Current   bool // the installation the presented proof names
}

// Rebind renews subscription id's grant under p's session and records its
// language and Hide names, after waiting up to 10 s for the cursor to
// reach the log's head; ErrStarting past that, wrapping the
// head read's error when the last read failed. A subscription
// that is not the proven installation's, or whose grant ended, answers
// ErrNotFound.
func (s *Service) Rebind(ctx context.Context, p Principal, proof *Proof, id string, req RebindRequest) (Rebound, error) {
	if !s.Ready() {
		return Rebound{}, ErrStarting
	}
	if fields := checkLang(req.Lang); len(fields) > 0 {
		return Rebound{}, fields
	}
	if proof == nil {
		return Rebound{Outcome: Unknown}, nil
	}
	var out Rebound
	if err := s.saveRead(ctx, func(tx *store.Tx, _ uint64) (err error) {
		out, err = s.rebind(tx, p, proof, id, req)
		return err
	}); err != nil {
		return Rebound{}, err
	}
	return out, nil
}

func (s *Service) rebind(tx *store.Tx, p Principal, proof *Proof, id string, req RebindRequest) (Rebound, error) {
	if err := s.signedIn(tx, p); err != nil {
		return Rebound{}, err
	}
	inst, refused, err := s.proveIn(tx, p.Account, proof, true)
	if err != nil || refused != 0 {
		return Rebound{Outcome: refused}, err
	}
	row, found, err := tx.Subscription(id)
	if err != nil {
		return Rebound{}, err
	}
	if !found || row.Installation != inst.ID || row.Account != p.Account || row.EndSeq != 0 {
		return Rebound{}, ErrNotFound
	}
	row.RenewedAt, row.RenewedBy, row.Device, row.Lang = s.clock.Now(), p.Session, p.Device, req.Lang
	if req.Private != nil {
		row.Private = *req.Private
	}
	return Rebound{Outcome: Renewed, Binding: row.Binding}, tx.PutSubscription(&row)
}

// signedIn answers ErrSignedOut for a session that has ended. It is asked after
// the log's head is read (saveRead): the app's accounts can be in another file,
// and an end between the two then comes after that head and ends the grant.
func (s *Service) signedIn(tx *store.Tx, p Principal) error {
	ok, err := s.cfg.SignedIn(tx.Context(), tx.DB(), p)
	if err == nil && !ok {
		return ErrSignedOut
	}
	return err
}

// saveRead runs fn in a save that finds the app's log read to its head, which fn
// gets: an end before it is applied, so none of them comes for the grant fn
// writes. It waits for that at most rebindWait; ErrStarting past that, wrapping
// the last head read's error. A head that cannot be read counts as behind, and a
// missing cursor as 0.
func (s *Service) saveRead(ctx context.Context, fn func(tx *store.Tx, head uint64) error) error {
	deadline := s.clock.Now().Add(rebindWait)
	for {
		var (
			caught  bool
			headErr error
		)
		if err := s.save(ctx, func(tx *store.Tx) (err error) {
			var head uint64
			if head, caught, headErr, err = s.caughtUpIn(tx); err == nil && caught {
				err = fn(tx, head)
			}
			return err
		}); caught || err != nil && headErr == nil {
			return err
		}
		left := deadline.Sub(s.clock.Now())
		switch {
		case left <= 0 && headErr != nil:
			return fmt.Errorf("%w: %w", ErrStarting, headErr)
		case left <= 0:
			return ErrStarting
		}
		t := s.clock.NewTimer(min(left, rebindPoll))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C():
		}
	}
}

// caughtUpIn answers the head of the app's log and whether the cursor has
// reached it; headErr is a failed head read, which reads as behind.
func (s *Service) caughtUpIn(tx *store.Tx) (head uint64, caught bool, headErr, err error) {
	if head, headErr = s.cfg.Head(tx.Context(), tx.DB()); headErr != nil {
		return 0, false, headErr, nil
	}
	c, _, err := tx.Cursor()
	return head, err == nil && c.Seq >= head, nil, err
}

// Grants answers p's account's live grants, newest renewal first.
func (s *Service) Grants(ctx context.Context, p Principal, proof *Proof) ([]Grant, error) {
	var out []Grant
	err := s.read(ctx, func(tx *store.Tx) error {
		current := ""
		if proof != nil {
			if _, refused, err := s.proveIn(tx, p.Account, proof, false); err != nil {
				return err
			} else if refused == 0 {
				current = proof.Installation
			}
		}
		rows, err := tx.SubscriptionsOf(p.Account)
		for i := range rows {
			if r := &rows[i]; r.EndSeq == 0 {
				out = append(out, Grant{ID: r.ID, Device: r.Device, CreatedAt: r.CreatedAt, RenewedAt: r.RenewedAt, Current: r.Installation == current})
			}
		}
		return err
	})
	slices.SortStableFunc(out, func(a, b Grant) int { return cmp.Or(b.RenewedAt.Compare(a.RenewedAt), cmp.Compare(a.ID, b.ID)) })
	return out, err
}

// Stop ends grant id of p's account. When proof names the grant's own
// installation it is that device's Off and writes no stop marker; for any
// other installation it first calls confirmOther, which answers the
// step-up refusal when the session is not recent, then ends the grant and
// writes the stop marker in one save. Idempotent; an id another
// account holds answers ErrNotFound.
func (s *Service) Stop(ctx context.Context, p Principal, proof *Proof, id string, confirmOther func(context.Context) error) error {
	var own, found bool
	err := s.read(ctx, func(tx *store.Tx) error {
		var err error
		own, found, err = s.ownGrant(tx, p.Account, proof, id)
		return err
	})
	if err != nil || !found {
		return err
	}
	if !own {
		if confirmOther == nil {
			return fmt.Errorf("%w: Stop with a nil confirmOther", ErrConfig)
		}
		if err := confirmOther(ctx); err != nil {
			return err
		}
	}
	return s.save(ctx, func(tx *store.Tx) error {
		ownNow, found, err := s.ownGrant(tx, p.Account, proof, id)
		switch {
		case err != nil || !found:
			return err
		case own && !ownNow:
			return ErrNotFound
		}
		row, _, err := tx.Subscription(id)
		if err != nil {
			return err
		}
		if err := tx.DeleteSubscription(id); err != nil {
			return err
		}
		return s.leftInstallation(tx, row.Installation, !own)
	})
}

// ownGrant reads subscription id: found is false for no row, ErrNotFound
// answers another account's, and own reports the proof names its
// installation.
func (s *Service) ownGrant(tx *store.Tx, account string, proof *Proof, id string) (own, found bool, err error) {
	row, found, err := tx.Subscription(id)
	switch {
	case err != nil || !found:
		return false, false, err
	case row.Account != account:
		return false, false, ErrNotFound
	case proof == nil || proof.Installation != row.Installation:
		return false, true, nil
	}
	_, refused, err := s.proveIn(tx, account, proof, false)
	return refused != Unknown, true, err
}

// leftInstallation ends installation id once it holds no live grant, and
// writes its stop marker first when stop is set.
func (s *Service) leftInstallation(tx *store.Tx, id string, stop bool) error {
	if stop {
		inst, found, err := tx.Installation(id)
		if err != nil || !found {
			return err
		}
		if inst.StoppedAt.IsZero() {
			inst.StoppedAt = s.clock.Now()
			if err := tx.PutInstallation(&inst); err != nil {
				return err
			}
		}
	}
	return tx.EndEmptyInstallation(id)
}

// proveIn checks proof for account under the current epoch and answers
// the installation it proves, refused 0, or Stopped or Unknown. With write
// set it deletes a proven installation of another epoch, which never
// outlives the accounts it was made for.
func (*Service) proveIn(tx *store.Tx, account string, proof *Proof, write bool) (inst store.Installation, refused Outcome, err error) {
	inst, found, err := tx.Installation(proof.Installation)
	if err != nil || !found || inst.Account != account || !proof.proves(&inst) {
		return store.Installation{}, Unknown, err
	}
	c, _, err := tx.Cursor()
	switch {
	case err != nil:
		return store.Installation{}, Unknown, err
	case inst.Epoch != c.Epoch && write:
		return store.Installation{}, Unknown, tx.DeleteInstallation(inst.ID)
	case inst.Epoch != c.Epoch:
		return store.Installation{}, Unknown, nil
	case !inst.StoppedAt.IsZero():
		return inst, Stopped, nil
	}
	return inst, 0, nil
}
