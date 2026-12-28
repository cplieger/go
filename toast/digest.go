package toast

import (
	"context"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast/internal/policy"
	"github.com/cplieger/go/toast/internal/store"
)

// DigestDue reports the app event an Event digest kind declares, in the
// app's own save: each receiver with a member waiting, a member a
// Carry digest carries included, gets the digest now, unless one already
// went on that receiver's local date. A kind that is not an Event digest is
// dropped as a declaration bug.
func (s *Service) DigestDue(ctx context.Context, tx *sqlitestore.Tx, kind string) error {
	gk, ok := s.kinds.byName[kind]
	if !ok || gk.Digest == nil || !gk.Digest.Event {
		s.drop(kind, dropUnknownKind)
		return nil
	}
	return s.in(ctx, tx, func(tx *store.Tx) error {
		return s.digestPass(tx, gk, func(now time.Time, loc *time.Location, last time.Time) bool {
			return last.IsZero() || !policy.SameDate(last, now, loc)
		})
	})
}

// dueFunc reports whether a group whose previous delivery was last gets
// its digest at now in loc.
type dueFunc func(now time.Time, loc *time.Location, last time.Time) bool

// digestPass delivers gk's digests whose trigger due reports come: each
// undelivered window, then for a Carry kind each group whose latest digest
// still has an open member, in a new window that takes them.
func (s *Service) digestPass(tx *store.Tx, gk *Kind, due dueFunc) error {
	now := s.clock.Now()
	windows, readErr := tx.WaitingWindows(gk.Name)
	if readErr != nil {
		return readErr
	}
	for i := range windows {
		if err := s.digestIfDue(tx, &windows[i], gk, due, now); err != nil {
			return err
		}
	}
	if !gk.Digest.Carry {
		return nil
	}
	carried, err := tx.CarriedWindows(gk.Name)
	if err != nil {
		return err
	}
	for i := range carried {
		if err := s.carryIfDue(tx, &carried[i], gk, due, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) digestIfDue(tx *store.Tx, w *store.Window, gk *Kind, due dueFunc, now time.Time) error {
	p, err := s.person(tx, w.Receiver)
	if err != nil || !due(now, p.loc, w.Last) {
		return err
	}
	return s.deliverDigest(tx, w, gk, &p, now)
}

// carryIfDue delivers cw's open members again in a new window when cw is
// its group's latest and the group's digest is due.
func (s *Service) carryIfDue(tx *store.Tx, cw *store.Window, gk *Kind, due dueFunc, now time.Time) error {
	latest, _, err := tx.LatestWindow(cw.Receiver, gk.Name, cw.Group)
	if err != nil || latest.ID != cw.ID {
		return err
	}
	p, err := s.person(tx, cw.Receiver)
	if err != nil || !due(now, p.loc, cw.Delivered) {
		return err
	}
	id, err := newID()
	if err != nil {
		return err
	}
	w := store.Window{ID: id, Receiver: cw.Receiver, Kind: gk.Name, Group: cw.Group, Label: cw.Label, Start: now, Last: cw.Delivered}
	return s.deliverDigest(tx, &w, gk, &p, now)
}

// deliverDigest delivers w: a Carry digest first takes the open members of
// the group's earlier digests; a window with no open member delivers
// nothing; and the group's earlier digests close superseded. A digest
// already on the receiver's local date stops it, since its subject holds
// that date. A digest that cannot be written drops w (writeDigest).
func (s *Service) deliverDigest(tx *store.Tx, w *store.Window, gk *Kind, p *person, now time.Time) error {
	g := groupOf(gk)
	if last, found, err := tx.LastToast(w.Receiver, gathererSubject(gk, g, w, p.loc, now)); err != nil || found && last.Kind == gk.Name {
		return err
	}
	prev, err := s.earlierDigests(tx, w)
	if err != nil {
		return err
	}
	if err = s.carryAll(tx, gk, prev, w); err != nil || w.Open <= 0 {
		return err
	}
	closePrev, err := s.writeDigest(tx, w, gk, p, now)
	if err != nil || !closePrev {
		return err
	}
	for i := range prev {
		if err := s.closeIfOpen(tx, prev[i].Toast, store.CauseSuperseded); err != nil {
			return err
		}
	}
	return nil
}

// writeDigest writes w's digest and settles w delivered, or drops w when
// the digest cannot be written. It reports whether the group's earlier
// digests close: always after a write, and after a drop only for a Carry
// digest, whose earlier digests' members moved into w.
func (s *Service) writeDigest(tx *store.Tx, w *store.Window, gk *Kind, p *person, now time.Time) (bool, error) {
	wrote, err := s.writeGatherer(tx, w, gk, p, now)
	switch {
	case err != nil:
		return false, err
	case !wrote:
		return gk.Digest.Carry, s.dropWindow(tx, w)
	}
	w.Delivered, w.Settled = now, true
	return true, tx.PutWindow(w)
}

// earlierDigests answers the receiver's and group's delivered windows of
// w's kind that still hold an open member.
func (*Service) earlierDigests(tx *store.Tx, w *store.Window) ([]store.Window, error) {
	all, err := tx.CarriedWindows(w.Kind)
	if err != nil {
		return nil, err
	}
	var out []store.Window
	for i := range all {
		if all[i].ID != w.ID && all[i].Receiver == w.Receiver && all[i].Group == w.Group {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// carryAll moves the open members of a Carry digest's earlier windows into w.
func (s *Service) carryAll(tx *store.Tx, gk *Kind, prev []store.Window, w *store.Window) error {
	if !gk.Digest.Carry || len(prev) == 0 {
		return nil
	}
	// The members name it.
	if err := tx.PutWindow(w); err != nil {
		return err
	}
	for i := range prev {
		if err := s.carry(tx, &prev[i], w, groupOf(gk)); err != nil {
			return err
		}
	}
	return nil
}

// carry moves from's open members into to, counting them there as a join
// does; from loses them from Open only, so its digest's words keep their
// tallies, and is deleted once settled with none open. The digest row
// shows from too, and is no member.
func (s *Service) carry(tx *store.Tx, from, to *store.Window, g *Group) error {
	members, err := tx.Members(from.ID)
	if err != nil {
		return err
	}
	for i := range members {
		m := &members[i]
		if m.State != Open || m.Kind == from.Kind {
			continue
		}
		m.Window, m.Fold = to.ID, ""
		if err := tx.PutToast(m); err != nil {
			return err
		}
		if err := s.count(tx, to, g, m); err != nil {
			return err
		}
		from.Open--
	}
	if from.Open <= 0 {
		return tx.DeleteWindow(from.ID)
	}
	return tx.PutWindow(from)
}
