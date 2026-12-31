package backup_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore/backup"
)

// A first night, a failed one, and then none any more.
func TestMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fails error
		a := newApp(t, func(c *backup.Config) {
			c.Keep = map[string]backup.Keep{"accounts": none}
			c.Before = func(context.Context) error { return fails }
		})
		defer func() { _ = a.set.Close(context.Background()) }()
		r := measure.NewRegistry("notes")
		if err := r.Register(a.b.Metrics()); err != nil {
			t.Fatal(err)
		}
		look := func() map[string]float64 {
			t.Helper()
			all, err := r.Gather(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]float64{}
			for _, f := range all {
				if name, is := strings.CutPrefix(f.Name, "notes_backup_"); is {
					for _, s := range f.Samples {
						for _, l := range s.Labels {
							name += " " + l.Value
						}
						out[name] = s.Value
					}
				}
			}
			return out
		}
		check := func(when string, want map[string]float64) {
			t.Helper()
			got := look()
			for name, v := range want {
				if x, is := got[name]; !is || x != v {
					t.Errorf("%s: %s = %v, %t, want %v", when, name, x, is, v)
				}
			}
			if len(got) != 4 {
				t.Errorf("%s: %v, want four figures and none of the file that keeps no backups", when, got)
			}
		}
		at := func(t time.Time) float64 { return float64(t.Unix()) }
		start := time.Now().UTC()
		next := func() { a.b.Next(t.Context(), time.Now().UTC(), 2) }
		night := func(day int) time.Time {
			return time.Date(start.Year(), start.Month(), start.Day()+day, 2, 0, 0, 0, time.UTC)
		}

		next()
		check("at the start", map[string]float64{"last_success_timestamp_seconds notes": 0, "failures_total notes": 0, "enabled": 1, "deadline_timestamp_seconds": at(start.Add(2 * time.Hour))})
		time.Sleep(time.Until(night(1)))
		next()
		made := time.Now()
		a.run(t, backup.Nightly)
		check("after a good night", map[string]float64{"last_success_timestamp_seconds notes": at(made), "deadline_timestamp_seconds": at(night(2).Add(2 * time.Hour))})
		time.Sleep(time.Until(night(4)) + time.Minute)
		next()
		check("after two nights that nobody has made", map[string]float64{"deadline_timestamp_seconds": at(night(2).Add(2 * time.Hour))})

		fails = errors.New("no")
		if _, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, fails) {
			t.Fatalf("Run() error = %v, want %v", err, fails)
		}
		check("after a failed one by hand", map[string]float64{"failures_total notes": 1, "deadline_timestamp_seconds": at(night(2).Add(2 * time.Hour))})
		if _, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, fails) {
			t.Fatalf("Run() error = %v, want %v", err, fails)
		}
		check("after a failed night", map[string]float64{"last_success_timestamp_seconds notes": at(made), "failures_total notes": 2, "deadline_timestamp_seconds": at(night(5).Add(2 * time.Hour))})
		moved := time.Now()
		a.b.Next(t.Context(), moved.UTC(), 1)
		check("with an hour that has passed today", map[string]float64{"deadline_timestamp_seconds": at(moved.Add(2 * time.Hour))})
		if err := a.b.SetKeep(map[string]backup.Keep{"accounts": none, "notes": {Nightly: backup.None}}); err != nil {
			t.Fatal(err)
		}
		check("with the nights off", map[string]float64{"enabled": 0, "deadline_timestamp_seconds": 0})
		time.Sleep(48 * time.Hour)
		if err := a.b.SetKeep(map[string]backup.Keep{"accounts": none}); err != nil {
			t.Fatal(err)
		}
		check("switched on again", map[string]float64{"enabled": 1, "deadline_timestamp_seconds": at(time.Now().Add(2 * time.Hour))})
	})
}
