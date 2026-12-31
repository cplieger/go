package backup_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/backup"
)

// codes are the codes of these conditions, each of which has to be as the list says.
func codes(t *testing.T, all []health.Condition) (names []string) {
	t.Helper()
	for _, c := range all {
		if err := backup.ConditionCodes().Check(c); err != nil {
			t.Error(err)
		}
		names = append(names, c.Code)
	}
	return names
}

func TestConditionCodes(t *testing.T) {
	if err := backup.ConditionCodes().Validate(); err != nil {
		t.Error(err)
	}
}

// Two nights fail, and somebody looks only then.
func TestState_sinceWhen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fails error
		a := newApp(t, func(c *backup.Config) {
			c.Keep = map[string]backup.Keep{"accounts": none}
			c.Before = func(context.Context) error { return fails }
		})
		defer func() { _ = a.set.Close(context.Background()) }()
		good := a.run(t, backup.ByHand)[0].Made
		time.Sleep(time.Hour)
		fails = errors.New("no")
		first := time.Now()
		for range 2 {
			if _, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, fails) {
				t.Fatalf("Run() error = %v, want %v", err, fails)
			}
			time.Sleep(time.Hour)
		}
		all := a.b.State(time.Now()).Conditions
		if got := codes(t, all); len(got) != 1 || got[0] != backup.CondFailed {
			t.Fatalf("conditions = %v, want %s", got, backup.CondFailed)
		}
		last, is := all[0].Facts.Instant("last_good_at")
		if !all[0].Since.Equal(first.Truncate(time.Second)) || !is || last.Sub(good).Abs() > time.Second {
			t.Errorf("failing since %v with the last good one at %v, want %v and %v", all[0].Since, last, first, good)
		}

		// Switched off and on again, and nobody has looked in between.
		for _, k := range []backup.Keep{none, {}} {
			if err := a.b.SetKeep(map[string]backup.Keep{"accounts": none, "notes": k}); err != nil {
				t.Fatal(err)
			}
		}
		again := time.Now()
		if _, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, fails) {
			t.Fatalf("Run() error = %v, want %v", err, fails)
		}
		if all = a.b.State(time.Now()).Conditions; len(all) != 1 || !all[0].Since.Equal(again.Truncate(time.Second)) {
			t.Errorf("after they were off = %+v, want failing since %v", all, again)
		}
	})
}
