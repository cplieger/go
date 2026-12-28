package toast

import (
	"context"
	"errors"

	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast/internal/store"
)

// The kinds of data toast's saves say they changed, for [sqlitestore.DB.OnSaved]
// and [sqlitestore.Tx.Numbers].
const (
	// KindMessages comes with the accounts whose toasts were written.
	KindMessages = store.KindMessages
	// KindSends says that the delivery loop may have work. No page needs it.
	KindSends = store.KindSends
)

// Part is toast's tables, for the app's file. A backup of the app keeps what
// people have set (toast_choices) and nothing else of toast: after a restore
// nobody is told of yesterday, and each device is turned on again by a press.
func Part() sqlitestore.Part { return store.Part() }

// save runs fn in a save of toast's own.
func (s *Service) save(ctx context.Context, fn func(*store.Tx) error) error {
	return s.cfg.DB.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return s.in(ctx, tx, fn) })
}

// read runs fn on one moment of the file.
func (s *Service) read(ctx context.Context, fn func(*store.Tx) error) error {
	return s.cfg.DB.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		return fn(store.In(ctx, tx, s.clock.Now, s.bound))
	})
}

// in runs fn in an open save, and says at its end what it wrote.
func (s *Service) in(ctx context.Context, tx *sqlitestore.Tx, fn func(*store.Tx) error) error {
	t := store.In(ctx, tx, s.clock.Now, s.bound)
	if err := fn(t); err != nil {
		return err
	}
	return t.Told()
}

// listen hears every save: one that gives the delivery loop work wakes it, and
// each account whose toasts were written goes to OnChange. stop answers once
// what was saved until then is told.
func (s *Service) listen() (stop func()) {
	s.mu.Lock()
	onChange := s.onChange
	s.mu.Unlock()
	return s.cfg.DB.OnSaved(func(changes []sqlitestore.Change) {
		told := map[string]bool{}
		for _, c := range changes {
			switch c.Kind {
			case KindSends:
				s.signal()
			case KindMessages:
				for _, account := range c.Keys {
					if onChange != nil && !told[account] {
						told[account] = true
						onChange(account)
					}
				}
			}
		}
	})
}

// ResealHook is toast's part of a key rotation of the app's key file: the VAPID
// key and every subscription's address and keys in db.
func ResealHook(db *sqlitestore.DB) sealed.ResealHook {
	return sealed.ResealHook{
		Pending: func(ctx context.Context, in sealed.ResealInput) (p sealed.ResealPending, err error) {
			err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
				p.Stale, p.Unopenable, err = reseal(store.In(ctx, tx, nil, 0), in.Sealer, false)
				return err
			})
			return p, err
		},
		Reseal: func(ctx context.Context, in sealed.ResealInput) (n int, err error) {
			err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
				n, _, err = reseal(store.In(ctx, tx, nil, 0), in.Sealer, true)
				return err
			})
			return n, err
		},
	}
}

// reseal counts the values the sealer's previous key sealed, and with write
// seals them again. It names those no key opens.
func reseal(tx *store.Tx, with *sealed.Sealer, write bool) (stale int, lost []string, err error) {
	stale, lost, err = tx.Reseal(with, write)
	if err != nil {
		return 0, nil, err
	}
	row, found, err := tx.ServerKey()
	if err != nil || !found {
		return stale, lost, err
	}
	plain, current, err := with.OpenAtRest(purposeServerKey, row.Private)
	switch {
	case errors.Is(err, sealed.ErrInvalid):
		return stale, append(lost, "toast/server-key"), nil
	case err != nil || current:
		return stale, lost, err
	case !write:
		return stale + 1, lost, nil
	}
	defer clear(plain)
	if row.Private, err = with.SealAtRest(purposeServerKey, plain); err != nil {
		return 0, nil, err
	}
	return stale + 1, lost, tx.PutServerKey(&row)
}
