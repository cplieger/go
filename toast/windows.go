package toast

import (
	"crypto/sha256"
	"errors"
	"strconv"
	"time"

	"github.com/cplieger/go/toast/internal/policy"
	"github.com/cplieger/go/toast/internal/store"
)

// burstAt is the member count a burst fold's window must pass to form.
const burstAt = 3

// The facts a fold's or digest's toast stores its window's tallies under.
// A dot never appears in a declared fact's name, so these never meet one.
const (
	factN        = "n"
	factStart    = "start"
	factListMore = "list.more"
	factList     = "list."
	factCount    = "count."
)

// join adds a new member row to the window open now for its receiver, fold
// or digest and group, or opens one, and forms a burst fold past burstAt
// members when the receiver's preferences include the fold.
func (s *Service) join(tx *store.Tx, row *store.Toast, k, gk *Kind, p *person) error {
	now := s.clock.Now()
	g := groupOf(gk)
	w, err := s.window(tx, row, gk, p.loc, now)
	if err != nil {
		return err
	}
	// The row names it.
	if err := tx.PutWindow(&w); err != nil {
		return err
	}
	row.Window = w.ID
	if err := s.putRaised(tx, row, k); err != nil {
		return err
	}
	if err := s.count(tx, &w, g, row); err != nil {
		return err
	}
	if gk.Fold != nil && gk.Fold.Mode == FoldBurst && w.Members > burstAt && s.includes(p, gk) {
		// A burst fold that cannot be written leaves its members on their own.
		if _, err := s.writeGatherer(tx, &w, gk, p, now); err != nil {
			return err
		}
	}
	return tx.PutWindow(&w)
}

// window answers the window row joins: the group's latest while it takes
// members, else a new one. A fold window starts now, or with Align at the
// latest aligned start in the receiver's zone; a digest window starts at
// its first member and carries the group's previous delivery as Last.
func (*Service) window(tx *store.Tx, row *store.Toast, gk *Kind, loc *time.Location, now time.Time) (store.Window, error) {
	g := groupOf(gk)
	group := ""
	if g.By != "" {
		group = factText(row.Facts[g.By])
	}
	last, found, err := tx.LatestWindow(row.Receiver, gk.Name, group)
	if err != nil {
		return store.Window{}, err
	}
	if found && !last.Settled && (gk.Digest != nil || last.End.After(now)) {
		return last, nil
	}
	id, err := newID()
	if err != nil {
		return store.Window{}, err
	}
	w := store.Window{ID: id, Receiver: row.Receiver, Kind: gk.Name, Group: group}
	if g.Label != "" {
		w.Label = factText(row.Facts[g.Label])
	}
	if gk.Fold != nil {
		w.Start, w.End = policy.FoldWindow(now, loc, foldWindow(gk.Fold), gk.Fold.Align)
	} else {
		w.Start = now
		if found {
			w.Last = last.Delivered
		}
	}
	return w, nil
}

// count adds member to w's tallies: one more member and open member, and
// its tally.
func (s *Service) count(tx *store.Tx, w *store.Window, g *Group, member *store.Toast) error {
	w.Members++
	w.Open++
	return s.tally(tx, w, g, member)
}

// tally counts member once more under its count key, and its List value
// when the window has not seen it.
func (s *Service) tally(tx *store.Tx, w *store.Window, g *Group, member *store.Toast) error {
	if w.Counts == nil {
		w.Counts = map[string]int{}
	}
	w.Counts[s.countKeyOf(member.Kind)]++
	if g.List == "" {
		return nil
	}
	v := factText(member.Facts[g.List])
	sum := sha256.Sum256([]byte(v))
	added, err := tx.AddSeen(w.ID, [8]byte(sum[:8]))
	if err != nil || !added {
		return err
	}
	w.Distinct++
	if len(w.Named) < groupShow(g) {
		w.Named = append(w.Named, v)
	}
	return nil
}

// writeGatherer writes w's fold or digest toast with the window's tallies,
// in place of the subject's open toast as Raise replaces one, so the bound
// refuses only a new row, and folds w's open members under it. It answers
// false, writing nothing, for an empty subject, a receiver at the bound, or
// a subject takeSubject refuses.
func (s *Service) writeGatherer(tx *store.Tx, w *store.Window, gk *Kind, p *person, now time.Time) (bool, error) {
	g := groupOf(gk)
	subject := gathererSubject(gk, g, w, p.loc, now)
	if subject == "" || len(subject) > maxSubject {
		s.drop(gk.Name, dropSubject)
		return false, nil
	}
	open, ok, err := s.takeSubject(tx, w, gk, subject)
	if err != nil || !ok {
		return false, err
	}
	route := gk.Route
	if g.By != "" {
		route = renderRoute(gk.Route, map[string]any{g.By: w.Group})
	}
	row := store.Toast{
		Receiver: w.Receiver, Kind: gk.Name, Subject: subject, Route: route, Facts: tallies(w, g),
		RaisedAt: now, UpdatedAt: now, ExpiresAt: now.Add(kindTTL(gk)), State: Open, Window: w.ID,
		Push: store.Push{State: PushNew},
	}
	if open != nil {
		row.ID, row.Push = open.ID, replacePush(open.Push, row.Push)
	} else if row.ID, err = newID(); err != nil {
		return false, err
	}
	if err := tx.PutToast(&row); errors.Is(err, store.ErrBound) {
		s.drop(gk.Name, dropBound)
		return false, nil
	} else if err != nil {
		return false, err
	}
	s.metrics.raised.Inc(levelLabels[gk.Level-1])
	w.Toast = row.ID
	return true, s.foldMembers(tx, w.ID, row.ID)
}

// takeSubject answers the open toast on subject whose id w's toast takes,
// nil when there is none, and false when a locked toast or another fold's
// or digest's holds the subject.
func (s *Service) takeSubject(tx *store.Tx, w *store.Window, gk *Kind, subject string) (*store.Toast, bool, error) {
	open, found, err := tx.OpenToast(w.Receiver, subject)
	switch {
	case err != nil:
		return nil, false, err
	case !found:
		return nil, true, nil
	case open.Locked:
		return nil, false, nil
	case open.Kind == gk.Name:
		return &open, true, nil
	case isGatherer(s.kinds.byName[open.Kind]):
		s.drop(gk.Name, dropSubject)
		return nil, false, nil
	}
	return &open, true, s.vacate(tx, &open, w)
}

// vacate readies open, another kind's toast on w's subject, for w's toast
// to take its id: its pending deliveries expire and it leaves its window.
// It leaves w in memory, since the caller writes w after.
func (s *Service) vacate(tx *store.Tx, open *store.Toast, w *store.Window) error {
	if err := tx.ExpirePending(open.ID); err != nil {
		return err
	}
	key := s.countKeyOf(open.Kind)
	switch open.Window {
	case "":
		return nil
	case w.ID:
		w.Open--
		if w.Counts[key] > 0 {
			w.Counts[key]--
		}
		return nil
	}
	return s.leaveWindow(tx, open.Window, key, Closed, store.CauseSuperseded)
}

// dropWindow closes w's open members folded and deletes w, when its fold or
// digest toast could not be written: they deliver through nothing else, so
// kept they would never list or expire and would hold bound slots.
func (s *Service) dropWindow(tx *store.Tx, w *store.Window) error {
	members, err := tx.Members(w.ID)
	if err != nil {
		return err
	}
	for i := range members {
		if m := &members[i]; m.State == Open {
			if err := s.endRow(tx, m, Closed, store.CauseFolded); err != nil {
				return err
			}
		}
	}
	return tx.DeleteWindow(w.ID)
}

// foldMembers lists window's open members under fold; one not yet pushed
// never is.
func (*Service) foldMembers(tx *store.Tx, window, fold string) error {
	members, err := tx.Members(window)
	if err != nil {
		return err
	}
	for i := range members {
		m := &members[i]
		if m.State != Open || m.Fold == fold || m.ID == fold {
			continue
		}
		m.Fold = fold
		if m.Push.State != PushSent {
			m.Push = store.Push{State: PushNone}
		}
		if err := tx.PutToast(m); err != nil {
			return err
		}
	}
	return nil
}

// gathererSubject renders a fold's or digest's subject: {<By>} as the
// grouping value, {window} as the window's start in Unix seconds, and
// {date} as the receiver's local date at now.
func gathererSubject(gk *Kind, g *Group, w *store.Window, loc *time.Location, now time.Time) string {
	slots := map[string]any{
		slotWindow: strconv.FormatInt(w.Start.Unix(), 10),
		slotDate:   now.In(loc).Format(time.DateOnly),
	}
	if g.By != "" {
		slots[g.By] = w.Group
	}
	return renderText(gk.Subject, slots)
}

// tallies are a fold's or digest's facts: its window's counts, named
// values and start, and the group's label or value under the By fact.
func tallies(w *store.Window, g *Group) map[string]any {
	facts := map[string]any{
		factN:        int64(w.Members),
		factStart:    w.Start,
		factListMore: int64(w.Distinct - len(w.Named)),
	}
	for i, v := range w.Named {
		facts[factList+strconv.Itoa(i)] = v
	}
	for key, n := range w.Counts {
		if n > 0 {
			facts[factCount+key] = int64(n)
		}
	}
	if g.By != "" {
		facts[g.By] = w.Group
		if g.Label != "" {
			facts[g.By] = w.Label
		}
	}
	return facts
}
