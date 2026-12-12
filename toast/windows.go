package toast

import (
	"crypto/sha256"
	"errors"
	"strconv"
	"time"

	"github.com/cplieger/go/toast/internal/policy"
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
func (s *Service) join(tx Tx, row *ToastRow, k, gk *Kind, p *person) error {
	now := s.clock.Now()
	g := groupOf(gk)
	w, err := s.window(tx, row, gk, p.loc, now)
	if err != nil {
		return err
	}
	row.Window = w.ID
	if err := s.putRaised(tx, row, k); err != nil {
		return err
	}
	if err := s.count(tx, &w, g, row); err != nil {
		return err
	}
	if gk.Fold != nil && gk.Fold.Mode == FoldBurst && w.Members > burstAt && s.includes(p, gk, "") {
		// A burst fold that cannot be written leaves its members on their own.
		if _, err := s.writeGatherer(tx, &w, gk, p, now); err != nil {
			return err
		}
	}
	return tx.PutWindow(w)
}

// window answers the window row joins: the group's latest while it takes
// members, else a new one. A fold window starts now, or with Align at the
// latest aligned start in the receiver's zone; a digest window starts at
// its first member and carries the group's previous delivery as Last.
func (s *Service) window(tx Tx, row *ToastRow, gk *Kind, loc *time.Location, now time.Time) (WindowRow, error) {
	g := groupOf(gk)
	group := ""
	if g.By != "" {
		group = factText(row.Facts[g.By])
	}
	last, found, err := tx.LatestWindow(row.Receiver, gk.Name, group)
	if err != nil {
		return WindowRow{}, err
	}
	if found && !last.Settled && (gk.Digest != nil || last.End.After(now)) {
		return last, nil
	}
	id, err := newID()
	if err != nil {
		return WindowRow{}, err
	}
	w := WindowRow{ID: id, Receiver: row.Receiver, Kind: gk.Name, Group: group}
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
func (s *Service) count(tx Tx, w *WindowRow, g *Group, member *ToastRow) error {
	w.Members++
	w.Open++
	return s.tally(tx, w, g, member)
}

// tally counts member once more under its count key, and its List value
// when the window has not seen it.
func (s *Service) tally(tx Tx, w *WindowRow, g *Group, member *ToastRow) error {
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
// replacing in place an open one of its kind on the rendered subject, and
// folds w's open members under it. It answers false, writing nothing, for an
// empty subject, a receiver at the bound, or a locked toast on the subject.
func (s *Service) writeGatherer(tx Tx, w *WindowRow, gk *Kind, p *person, now time.Time) (bool, error) {
	g := groupOf(gk)
	subject := gathererSubject(gk, g, w, p.loc, now)
	if subject == "" || len(subject) > maxSubject {
		s.drop(gk.Name, dropSubject)
		return false, nil
	}
	route := gk.Route
	if g.By != "" {
		route = renderRoute(gk.Route, map[string]any{g.By: w.Group})
	}
	row := ToastRow{
		Receiver: w.Receiver, Kind: gk.Name, Subject: subject, Route: route, Facts: tallies(w, g),
		RaisedAt: now, UpdatedAt: now, ExpiresAt: now.Add(kindTTL(gk)), State: Open, Window: w.ID,
		Push: Push{State: PushNew},
	}
	open, found, err := tx.OpenToast(w.Receiver, subject)
	if err != nil {
		return false, err
	}
	switch {
	case found && open.Kind == gk.Name:
		row.ID, row.Push = open.ID, replacePush(open.Push, row.Push)
	case found && open.Locked:
		return false, nil
	case found:
		err = s.endRow(tx, &open, Closed, CauseSuperseded)
	}
	if err != nil {
		return false, err
	}
	if row.ID == "" {
		if row.ID, err = newID(); err != nil {
			return false, err
		}
	}
	if err := tx.PutToast(row); errors.Is(err, ErrBound) {
		s.drop(gk.Name, dropBound)
		return false, nil
	} else if err != nil {
		return false, err
	}
	s.metrics.raised.Inc(levelLabels[gk.Level-1])
	w.Toast = row.ID
	return true, s.foldMembers(tx, w.ID, row.ID)
}

// dropWindow deletes w and closes its open members folded, when its fold or
// digest toast could not be written: they deliver through nothing else, so
// kept they would never list or expire and would hold bound slots.
func (s *Service) dropWindow(tx Tx, w *WindowRow) error {
	members, err := drain(tx.Members(w.ID))
	if err != nil {
		return err
	}
	if err := tx.DeleteWindow(w.ID); err != nil {
		return err
	}
	for i := range members {
		if m := &members[i]; m.State == Open {
			if err := s.endRow(tx, m, Closed, CauseFolded); err != nil {
				return err
			}
		}
	}
	return nil
}

// foldMembers lists window's open members under fold; one not yet pushed
// never is.
func (s *Service) foldMembers(tx Tx, window, fold string) error {
	members, err := drain(tx.Members(window))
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
			m.Push = Push{State: PushNone}
		}
		if err := tx.PutToast(*m); err != nil {
			return err
		}
	}
	return nil
}

// gathererSubject renders a fold's or digest's subject: {<By>} as the
// grouping value, {window} as the window's start in Unix seconds, and
// {date} as the receiver's local date at now.
func gathererSubject(gk *Kind, g *Group, w *WindowRow, loc *time.Location, now time.Time) string {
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
func tallies(w *WindowRow, g *Group) map[string]any {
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
