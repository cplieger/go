package toast

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/toast/internal/policy"
)

// calendarEvery is the calendar loop's cadence.
const calendarEvery = time.Minute

// capKind is toast's built-in kind for the cap's end-of-hour fold, which no
// table declares; CheckTable refuses a table kind of its name.
const capKind = "capped"

// capPrefix starts a cap fold's subject, which ends in its hour's end as
// Unix seconds, so each receiver has one per hour.
const capPrefix = "toast:capped:"

// calendarLoop runs the calendar pass once a minute, at once at start, and
// beats at the end of each pass. It never reads its lease's C: the
// scheduler's wait is the loop's, so the lease reads stale only when a pass
// stalls.
func (s *Service) calendarLoop(ctx context.Context) {
	scheduler.RunLoop(ctx, func(ctx context.Context) {
		s.calendarPass(ctx)
		s.beats.calendar.Beat()
	}, scheduler.LoopOptions{Cadence: scheduler.Scheduled(calendarEvery)})
}

// calendarPass runs one calendar update and logs a failing pass as a
// standing state: a failed pass writes nothing, and the next minute's runs
// it again.
func (s *Service) calendarPass(ctx context.Context) {
	err := s.calendarUpdate(ctx)
	now := s.clock.Now()
	switch {
	case err != nil && ctx.Err() == nil && s.calendarAt.IsZero():
		s.calendarAt = now
		s.log().Log(ctx, slog.LevelWarn, "toast.calendar.failing", "code", codeStore)
	case err == nil && !s.calendarAt.IsZero():
		s.log().Log(ctx, slog.LevelInfo, "toast.calendar.working", "duration_seconds", now.Sub(s.calendarAt).Seconds())
		s.calendarAt = time.Time{}
	}
}

// calendarUpdate does the calendar work at the clock's now in one Update:
// it settles the fold windows whose end has passed, delivering the window
// folds among them, runs the cap's end-of-hour fold and delivers each
// digest whose trigger has passed on its receiver's local date. Each
// receiver's zone is read at the pass, Config.Zone's answer included.
func (s *Service) calendarUpdate(ctx context.Context) error {
	err := s.cfg.Store.Update(ctx, func(tx Tx) error {
		now := s.clock.Now()
		if err := s.settleWindows(tx, now); err != nil {
			return err
		}
		if err := s.capFolds(tx, now); err != nil {
			return err
		}
		return s.digestTriggers(tx)
	})
	if err != nil {
		return err
	}
	s.changed()
	return nil
}

// settleWindows settles each fold window whose End has passed: a window
// fold with an open member writes its fold toast over them; a burst fold's
// window takes no member after it; a window with no open member is deleted.
func (s *Service) settleWindows(tx Tx, now time.Time) error {
	for {
		due, err := tx.DueWindows(dueBy(now), batch)
		if err != nil || len(due) == 0 {
			return err
		}
		for i := range due {
			if err := s.settleWindow(tx, &due[i], now); err != nil {
				return err
			}
		}
	}
}

func (s *Service) settleWindow(tx Tx, w *WindowRow, now time.Time) error {
	w.Settled = true
	if w.Open <= 0 {
		return tx.DeleteWindow(w.ID)
	}
	if gk, ok := s.kinds.byName[w.Kind]; ok && gk.Fold != nil && gk.Fold.Mode == FoldWindow {
		p, err := s.person(tx, w.Receiver)
		if err != nil {
			return err
		}
		wrote, err := s.writeGatherer(tx, w, gk, &p, now)
		if err != nil {
			return err
		}
		if !wrote {
			return s.dropWindow(tx, w)
		}
	}
	return tx.PutWindow(*w)
}

// capFolds runs the cap's end-of-hour fold: each open row
// still capped when its hour ended moves to PushNone, and each receiver gets
// one fold per hour that counts them. The rows keep their own surfaces;
// the fold is the browser's summary of what the cap held.
func (s *Service) capFolds(tx Tx, now time.Time) error {
	order, counts, err := endCaps(tx, now)
	if err != nil {
		return err
	}
	for _, h := range order {
		if err := s.writeCapFold(tx, h.receiver, h.end, counts[h], now); err != nil {
			return err
		}
	}
	return nil
}

// capHour is one receiver's cap hour, by its end.
type capHour struct {
	end      time.Time
	receiver string
}

// endCaps moves every open row whose cap hour ended to PushNone and answers
// the hours they held, in the order read, with each one's count.
func endCaps(tx Tx, now time.Time) ([]capHour, map[capHour]int, error) {
	counts := map[capHour]int{}
	var order []capHour
	for {
		rows, err := tx.CappedDue(dueBy(now), batch)
		if err != nil || len(rows) == 0 {
			return order, counts, err
		}
		for i := range rows {
			if err := tx.PutPush(rows[i].ID, Push{State: PushNone}); err != nil && !errors.Is(err, ErrNoToast) {
				return nil, nil, err
			}
			h := capHour{end: rows[i].Push.HoldUntil, receiver: rows[i].Receiver}
			if counts[h] == 0 {
				order = append(order, h)
			}
			counts[h]++
		}
	}
}

// writeCapFold writes receiver's fold of n rows the cap held in the hour
// ending at end. One pass reads every row of an hour that ended, so no fold
// for that hour is open yet; a toast the app opened on the subject keeps it.
func (s *Service) writeCapFold(tx Tx, receiver string, end time.Time, n int, now time.Time) error {
	k := s.kinds.byName[capKind]
	subject := capPrefix + strconv.FormatInt(end.Unix(), 10)
	if _, found, err := tx.OpenToast(receiver, subject); err != nil || found {
		return err
	}
	id, err := newID()
	if err != nil {
		return err
	}
	row := ToastRow{
		ID: id, Receiver: receiver, Kind: capKind, Subject: subject, Facts: map[string]any{factN: int64(n)},
		RaisedAt: now, UpdatedAt: now, ExpiresAt: now.Add(kindTTL(k)), State: Open, Push: Push{State: PushNew},
	}
	if err := tx.PutToast(row); errors.Is(err, ErrBound) {
		s.drop(capKind, dropBound)
		return nil
	} else if err != nil {
		return err
	}
	s.metrics.raised.Inc(levelLabels[k.Level-1])
	return nil
}

// digestTriggers delivers every digest kind's digests whose trigger time
// has passed on the receiver's local date: At, 09:00 when none is
// declared, or an Event kind's Fallback.
func (s *Service) digestTriggers(tx Tx) error {
	for i := range s.cfg.Table.Kinds {
		gk := s.kinds.byName[s.cfg.Table.Kinds[i].Name]
		if gk.Digest == nil {
			continue
		}
		at := policy.LocalTime(digestAt(gk.Digest))
		if gk.Digest.Event {
			at = policy.LocalTime(gk.Digest.Fallback)
		}
		err := s.digestPass(tx, gk, func(now time.Time, loc *time.Location, last time.Time) bool {
			return policy.DigestDue(now, loc, at, last)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
