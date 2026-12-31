package backup

import (
	"context"
	"slices"
	"time"

	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
)

// Metrics are the figures of the backups, for the registry of the app. What is wrong with them
// is not among them: that is [State.Conditions].
func (b *Backups) Metrics() *measure.Collector {
	file := []string{"file"}
	good := measure.NewGaugeDesc("backup_last_success_timestamp_seconds", "When the last good backup of the file was made, 0 before any, in Unix seconds.", measure.UnitSeconds, file)
	failures := measure.NewCounterDesc("backup_failures_total", "Tries to make a backup of the file that failed.", measure.UnitCount, file)
	deadline := measure.NewGaugeDesc("backup_deadline_timestamp_seconds", "By when the next nightly backup has to have ended, 0 while there are none, in Unix seconds.", measure.UnitSeconds, nil)
	enabled := measure.NewGaugeDesc("backup_enabled", "1 while nightly backups are on, else 0.", measure.UnitNone, nil)
	return measure.NewCollector(func(_ context.Context, e *measure.Emitter) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, f := range b.c.Store.Files {
			if b.keep[f.Name].any() {
				e.Emit(good, seconds(b.files[f.Name].LastGood), f.Name)
				e.Emit(failures, float64(b.fails[f.Name]), f.Name)
			}
		}
		on := 0.0
		if b.nightly() {
			on = 1
		}
		e.Emit(enabled, on)
		e.Emit(deadline, seconds(b.deadline()))
		return nil
	}, good, failures, deadline, enabled)
}

func seconds(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.Unix())
}

// nightly reports that some file has nightly backups. b.mu is held.
func (b *Backups) nightly() bool {
	return slices.ContainsFunc(b.c.Store.Files, func(f sqlitestore.File) bool { return b.keep[f.Name].of(Nightly) > 0 })
}

// deadline is by when the next nightly run has to have ended, zero while there is none. Only what
// happens moves it, and never the time that goes by, or a night that nobody makes would look
// like one that is still to come. b.mu is held.
func (b *Backups) deadline() time.Time {
	if b.plan == nil || !b.nightly() {
		return time.Time{}
	}
	last, next := b.plan(b.event)
	if !b.ended && b.missing(last) { // made up for at once
		return b.event.Add(late)
	}
	return next.Add(late)
}

// counts has the deadline count from now on: with ended a nightly run has ended, good or not,
// and else the nights have begun or have another hour. b.mu is held.
func (b *Backups) counts(from time.Time, ended bool) { b.event, b.ended = from, ended }
