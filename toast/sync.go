package toast

import (
	"context"
	"maps"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast/internal/store"
)

// Present is one subject a condition-backed kind found present, with its facts.
type Present struct {
	Facts   map[string]any
	Subject string
	To      Receivers
	Devices Devices
}

// Sync reports a condition-backed kind's whole current set after a full
// pass of its source: a new subject raises and joins its window as a Raise's
// would; a changed material fact updates the kind's toast in place; an absent
// one clears and closes Resolved. A subject another kind's raise took over is
// left to that kind, its presence still tracked. The kind's first Sync after
// a first start or a restore baselines, unless the kind sets RaiseAfterClear.
// Only Sync reads Material, Hold and RaiseAfterClear; it answers errors as
// Raise does.
func (s *Service) Sync(ctx context.Context, tx *sqlitestore.Tx, kind string, present []Present) error {
	return s.in(ctx, tx, func(tx *store.Tx) error { return s.sync(tx, kind, present) })
}

func (s *Service) sync(tx *store.Tx, kind string, present []Present) error {
	k, ok := s.kinds.appKind(kind)
	if !ok {
		s.drop(kind, dropUnknownKind)
		return nil
	}
	marker, found, err := tx.Condition(k.Name, "")
	if err != nil {
		return err
	}
	baseline := !found || !marker.Present
	seen := map[string]bool{}
	for i := range present {
		pr := &present[i]
		if seen[pr.Subject] {
			continue
		}
		seen[pr.Subject] = true
		if err := s.syncOne(tx, k, pr, baseline && !k.RaiseAfterClear); err != nil {
			return err
		}
	}
	if err := s.syncAbsent(tx, k, seen); err != nil {
		return err
	}
	if baseline {
		return tx.PutCondition(&store.Condition{Kind: k.Name, Present: true, Since: s.clock.Now()})
	}
	return nil
}

// syncOne checks one present subject, dropping it as Raise drops a toast,
// and applies its transition.
func (s *Service) syncOne(tx *store.Tx, k *Kind, pr *Present, quiet bool) error {
	r, err := s.prepare(tx, k, pr.Subject, "", pr.Facts, pr.To)
	if err != nil {
		return s.dropped(k.Name, err)
	}
	r.devices, r.sync = pr.Devices, true
	return s.syncPresent(tx, r, quiet)
}

// syncPresent applies one present subject's transition: a new or cleared
// condition is marked present and raises, unless quiet (a baseline); a
// changed material fact updates the kind's toasts in place.
func (s *Service) syncPresent(tx *store.Tx, r *raising, quiet bool) error {
	k := r.kind
	cond, found, err := tx.Condition(k.Name, r.subject)
	if err != nil {
		return err
	}
	material := materialOf(k, r.facts)
	if found && cond.Present {
		if maps.EqualFunc(cond.Material, material, factEqual) {
			return nil
		}
		cond.Material = material
		if err := tx.PutCondition(&cond); err != nil {
			return err
		}
		return s.syncUpdate(tx, r)
	}
	now := s.clock.Now()
	cond = store.Condition{Kind: k.Name, Subject: r.subject, Present: true, Since: now, Material: material}
	if err := tx.PutCondition(&cond); err != nil || quiet {
		return err
	}
	return s.raise(tx, r)
}

// factEqual compares two fact values; a time compares by instant, whatever
// its Location.
func factEqual(a, b any) bool {
	if at, ok := a.(time.Time); ok {
		bt, ok := b.(time.Time)
		return ok && at.Equal(bt)
	}
	return a == b
}

func materialOf(k *Kind, facts map[string]any) map[string]any {
	m := make(map[string]any, len(k.Material))
	for _, name := range k.Material {
		m[name] = facts[name]
	}
	return m
}

// syncUpdate writes a material change into each receiver's toast of the
// kind on the subject: an open one is replaced in place as a same-kind raise
// replaces it, and a dismissed or seen one takes the facts and keeps its
// state.
func (s *Service) syncUpdate(tx *store.Tx, r *raising) error {
	now := s.clock.Now()
	for _, receiver := range r.receivers {
		row, found, err := tx.LastToast(receiver, r.subject)
		if err != nil {
			return err
		}
		if !found || row.Kind != r.kind.Name || row.State != Open && row.State != Dismissed && row.State != Seen {
			continue
		}
		if row.State == Open {
			replaceInPlace(&row, r.kind, now)
		}
		row.Facts, row.Route, row.UpdatedAt = r.facts, r.route, now
		if err := tx.PutToast(&row); err != nil {
			return err
		}
	}
	return nil
}

// replaceInPlace moves an open row's raise to now, as a same-kind raise's replace does:
// its TTL restarts and a row on its own is decided again.
func replaceInPlace(row *store.Toast, k *Kind, now time.Time) {
	row.RaisedAt = now
	if !row.ExpiresAt.IsZero() {
		row.ExpiresAt = now.Add(kindTTL(k))
	}
	if row.Fold == "" {
		row.Push = replacePush(row.Push, store.Push{State: PushNew})
	}
}

// syncAbsent clears each present condition of k the pass did not report
// and closes its open toasts of k Resolved.
func (s *Service) syncAbsent(tx *store.Tx, k *Kind, present map[string]bool) error {
	conds, err := tx.PresentConditions(k.Name)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	for i := range conds {
		c := &conds[i]
		if present[c.Subject] {
			continue
		}
		c.Present, c.ClearedAt = false, now
		if err := tx.PutCondition(c); err != nil {
			return err
		}
		if err := s.closeKindOn(tx, k, c.Subject); err != nil {
			return err
		}
	}
	return nil
}

// closeKindOn closes the subject's open toasts of k Resolved.
func (s *Service) closeKindOn(tx *store.Tx, k *Kind, subject string) error {
	rows, err := tx.ToastsToClose(subject)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Kind != k.Name {
			continue
		}
		if err := s.closeRow(tx, &rows[i], Resolved); err != nil {
			return err
		}
	}
	return nil
}
