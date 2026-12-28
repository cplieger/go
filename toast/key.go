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
	"github.com/cplieger/go/toast/internal/store"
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

// farFuture is past every stored time, for a read of every pending delivery.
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

// openKey opens or makes the key pair in one save and builds its sender.
func (s *Service) openKey(ctx context.Context) error {
	var o opened
	err := s.save(ctx, func(tx *store.Tx) error {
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

// opened is what a key open did in its save.
type opened struct {
	key        loadedKey
	dropped    int // subscriptions a replaced pair deleted
	unopenable int // subscriptions deleted because they no longer opened
}

// openIn opens or makes the key pair in tx and deletes the subscriptions that
// no longer open, or all of them under a new pair. The devices they leave
// without one end.
func (s *Service) openIn(tx *store.Tx) (o opened, err error) {
	if o.key, err = s.loadKey(tx); err != nil {
		return o, err
	}
	if o.key.replaced {
		o.dropped, err = tx.DeleteSubscriptions()
		return o, err
	}
	o.unopenable, err = tx.DeleteUnopenable(s.cfg.Sealer)
	return o, err
}

// loadedKey is the key pair loadKey opened or made.
type loadedKey struct {
	priv     *ecdsa.PrivateKey
	row      store.ServerKey
	replaced bool // a stored key no longer opened, so a new pair replaced it
}

// loadKey answers the stored pair, sealed again in place when its sealing
// key is not the current one, or a new pair when none is stored or the
// stored one no longer opens.
func (s *Service) loadKey(tx *store.Tx) (loadedKey, error) {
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
func (s *Service) openStored(tx *store.Tx, row store.ServerKey) (loadedKey, bool, error) {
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
		if err := tx.PutServerKey(&row); err != nil {
			return loadedKey{}, false, err
		}
	}
	return loadedKey{priv: priv, row: row}, true, nil
}

func (s *Service) seal(plain []byte) (string, error) {
	v, err := s.cfg.Sealer.SealAtRest(purposeServerKey, plain)
	if err != nil {
		return "", &keyError{code: codeSeal, err: err}
	}
	return v, nil
}

// newKey makes and stores a P-256 pair under the cursor's accounts epoch.
func (s *Service) newKey(tx *store.Tx) (loadedKey, error) {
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
	row := store.ServerKey{CreatedAt: s.clock.Now(), KeyID: keyID(pub), Epoch: cur.Epoch, Public: pub}
	if row.Private, err = s.seal(raw); err != nil {
		return loadedKey{}, err
	}
	return loadedKey{priv: priv, row: row}, tx.PutServerKey(&row)
}

// keyID names a key pair by its public point and reveals nothing else.
func keyID(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:16])
}
