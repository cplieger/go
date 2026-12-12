package toast

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/webpush"
)

// purposeServerKey seals the VAPID private key at rest.
const purposeServerKey sealed.Purpose = "toast/server-key"

// The key's retry backoff: it doubles from keyRetryFirst up to keyRetryMax.
const (
	keyRetryFirst = time.Second
	keyRetryMax   = 30 * time.Second
	// batch is how many rows one read of a sweep takes.
	batch = 256
)

// farFuture is past every stored time, for a read of every due row.
var farFuture = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

// keyState is the open key pair and the sender built over it.
type keyState struct {
	sender pushSender
	keyID  string
}

// pushSender is the part of *webpush.Sender toast calls, declared in
// testhook so toasttest's sender satisfies it.
type pushSender = testhook.Sender

// keyRetry is the key's backoff after a failed open.
type keyRetry struct {
	next    time.Time
	wait    time.Duration
	failing bool
}

// The key failures' log codes.
const (
	codeStore  = "store"
	codeSeal   = "seal"
	codeSender = "sender"
)

// keyError is a failed key open with its log code.
type keyError struct {
	err  error
	code string
}

func (f *keyError) Error() string { return "toast: key " + f.code + ": " + f.err.Error() }
func (f *keyError) Unwrap() error { return f.err }

// keyLoop opens the key, retrying with backoff, until it is open or ctx ends.
func (s *Service) keyLoop(ctx context.Context) {
	for {
		s.keyStep(ctx)
		if s.key.Load() != nil {
			return
		}
		t := s.clock.NewTimer(s.keyRetry.next.Sub(s.clock.Now()))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
	}
}

// keyDue reports whether the key is not open and its retry time has come.
func (s *Service) keyDue() bool {
	return s.key.Load() == nil && !s.clock.Now().Before(s.keyRetry.next)
}

// keyStep makes one attempt to open the key and logs the outage's start
// and end once each.
func (s *Service) keyStep(ctx context.Context) {
	err := s.openKey(ctx)
	r := &s.keyRetry
	if err != nil {
		code := codeStore
		if f, ok := errors.AsType[*keyError](err); ok {
			code = f.code
		}
		if !r.failing {
			s.log().Log(ctx, slog.LevelError, "toast.key.unavailable", "code", code)
		}
		r.failing = true
		r.wait = min(max(2*r.wait, keyRetryFirst), keyRetryMax)
		r.next = s.clock.Now().Add(r.wait)
		return
	}
	if r.failing {
		s.log().Log(ctx, slog.LevelInfo, "toast.key.ready", "key_id", s.key.Load().keyID)
	}
	*r = keyRetry{}
	s.signal()
}

// openKey opens or makes the key pair in one Update and builds its sender.
func (s *Service) openKey(ctx context.Context) error {
	var o opened
	err := s.cfg.Store.Update(ctx, func(tx Tx) error {
		var err error
		o, err = s.openIn(tx)
		return err
	})
	if err != nil {
		return err
	}
	k := o.key
	if o.unopenable > 0 {
		s.log().Log(ctx, slog.LevelWarn, "toast.subscription.unopenable", "count", o.unopenable)
	}
	sender, err := s.newSender(webpush.Config{Key: k.priv, Contact: s.cfg.Push.Contact, Proxy: s.cfg.Push.Proxy})
	if err != nil {
		return &keyError{code: codeSender, err: err}
	}
	s.key.Store(&keyState{sender: sender, keyID: k.row.KeyID})
	if k.replaced {
		s.log().Log(ctx, slog.LevelWarn, "toast.key.replaced", "key_id", k.row.KeyID, "subscriptions", o.dropped)
	}
	return nil
}

// opened is what a key open did in its transaction.
type opened struct {
	key        loadedKey
	dropped    int // subscriptions a replaced pair deleted
	unopenable int // subscriptions deleted because they no longer opened
}

// openIn opens or makes the key pair in tx, deletes the subscriptions that
// no longer open, and ends the grants a new pair or those deletions leave
// without a subscription.
func (s *Service) openIn(tx Tx) (opened, error) {
	var (
		o   opened
		err error
	)
	if o.key, err = s.loadKey(tx); err != nil {
		return o, err
	}
	if o.unopenable, err = tx.DeleteUnopenable(); err != nil {
		return o, err
	}
	now := s.clock.Now()
	if o.key.replaced {
		if o.dropped, err = endEveryGrant(tx, now); err != nil {
			return o, err
		}
	}
	if o.unopenable == 0 {
		return o, nil
	}
	if err := expireOrphans(tx, now); err != nil {
		return o, err
	}
	return o, endEmptyInstallations(tx, now)
}

// loadedKey is the key pair loadKey opened or made.
type loadedKey struct {
	priv     *ecdsa.PrivateKey
	row      ServerKeyRow
	replaced bool // a stored key no longer opened, so a new pair replaced it
}

// loadKey answers the stored pair, sealed again in place when its sealing
// key is not the current one, or a new pair when none is stored or the
// stored one no longer opens.
func (s *Service) loadKey(tx Tx) (loadedKey, error) {
	row, found, err := tx.ServerKey()
	if err != nil {
		return loadedKey{}, err
	}
	if found {
		k, opened, oerr := s.openStored(tx, row)
		if opened || oerr != nil {
			return k, oerr
		}
	}
	k, err := s.newKey(tx)
	k.replaced = found
	return k, err
}

// openStored opens row's private key, reports false when it no longer
// opens, and seals it again in place when it opened under a previous key.
func (s *Service) openStored(tx Tx, row ServerKeyRow) (loadedKey, bool, error) { //nolint:gocritic // hugeParam: rows travel by value, as Tx takes them
	plain, current, err := s.cfg.Sealer.OpenAtRest(purposeServerKey, row.Private)
	switch {
	case errors.Is(err, sealed.ErrInvalid):
		return loadedKey{}, false, nil
	case err != nil:
		return loadedKey{}, false, &keyError{code: codeSeal, err: err}
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), plain)
	if err != nil {
		return loadedKey{}, false, nil
	}
	if !current {
		if row.Private, err = s.seal(plain); err != nil {
			return loadedKey{}, false, err
		}
		if err := tx.PutServerKey(row); err != nil {
			return loadedKey{}, false, err
		}
	}
	return loadedKey{priv: priv, row: row}, true, nil
}

// ResealServerKey is a store's reseal of a server_key row's sealed
// Private, for the sealed.ResealHook of its server_key table, with s the
// hook's ResealInput.Sealer. It opens v under toast's own purpose and, when
// only s's previous key opens it, answers it sealed again under s's current
// key with stale true; a value s's current key sealed answers unchanged
// with stale false. The hook's Pending counts each stale answer and its
// Reseal writes the resealed value. The open's or the seal's error is
// returned unchanged: sealed.ErrInvalid for a value no key of s opens, and
// sealed.ErrNoKey for an s holding no key.
func ResealServerKey(s *sealed.Sealer, v string) (resealed string, stale bool, err error) {
	plain, current, err := s.OpenAtRest(purposeServerKey, v)
	if err != nil {
		return "", false, err
	}
	defer clear(plain)
	if current {
		return v, false, nil
	}
	if resealed, err = s.SealAtRest(purposeServerKey, plain); err != nil {
		return "", false, err
	}
	return resealed, true, nil
}

func (s *Service) seal(plain []byte) (string, error) {
	v, err := s.cfg.Sealer.SealAtRest(purposeServerKey, plain)
	if err != nil {
		return "", &keyError{code: codeSeal, err: err}
	}
	return v, nil
}

// newKey makes and stores a P-256 pair under the cursor's accounts epoch.
func (s *Service) newKey(tx Tx) (loadedKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return loadedKey{}, fmt.Errorf("toast: make the key pair: %w", err)
	}
	raw, err := priv.Bytes()
	if err != nil {
		return loadedKey{}, fmt.Errorf("toast: encode the key pair: %w", err)
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil {
		return loadedKey{}, fmt.Errorf("toast: encode the public key: %w", err)
	}
	cur, _, err := tx.Cursor()
	if err != nil {
		return loadedKey{}, err
	}
	row := ServerKeyRow{CreatedAt: s.clock.Now(), KeyID: keyID(pub), Epoch: cur.Epoch, Public: pub}
	if row.Private, err = s.seal(raw); err != nil {
		return loadedKey{}, err
	}
	return loadedKey{priv: priv, row: row}, tx.PutServerKey(row)
}

// keyID names a key pair by its public point and reveals nothing else.
func keyID(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:16])
}

// endEveryGrant deletes every subscription, settles every pending delivery
// as expired with nothing sent, and ends each installation left with no
// subscription, as a new key pair needs. It answers how many subscriptions
// it deleted.
func endEveryGrant(tx Tx, now time.Time) (int, error) {
	installations, err := deleteSubscriptions(tx)
	if err != nil {
		return 0, err
	}
	if err := expireDeliveries(tx, now); err != nil {
		return 0, err
	}
	n := 0
	for id, count := range installations {
		n += count
		inst, found, err := tx.Installation(id)
		if err != nil {
			return 0, err
		}
		if found && inst.EndedAt.IsZero() {
			inst.EndedAt = now
			if err := tx.PutInstallation(inst); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

// deleteSubscriptions deletes every subscription and answers how many each
// installation lost.
func deleteSubscriptions(tx Tx) (map[string]int, error) {
	installations := map[string]int{}
	for {
		rows, _, err := tx.Subscriptions("", batch)
		if err != nil || len(rows) == 0 {
			return installations, err
		}
		for i := range rows {
			if err := tx.DeleteSubscription(rows[i].ID); err != nil {
				return nil, err
			}
			installations[rows[i].Installation]++
		}
	}
}

// expireDeliveries settles every pending delivery as expired at now.
func expireDeliveries(tx Tx, now time.Time) error {
	for {
		rows, err := tx.DueDeliveries(farFuture, batch)
		if err != nil || len(rows) == 0 {
			return err
		}
		for i := range rows {
			rows[i].State, rows[i].SettledAt = DeliveryExpired, now
			if err := tx.PutDelivery(rows[i]); err != nil {
				return err
			}
		}
	}
}
