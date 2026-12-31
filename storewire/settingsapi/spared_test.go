package settingsapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

// One machine of a map is saved by a call of the app's own.
func TestASaveOfTheAppsOwnSparesToo(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	row := &settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{
		Section: section, OwnCalls: true, RemoveAction: "shorten_history", Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"hours"}}},
		Removes: func(was, now map[string]scan) (fields []string) {
			for name, m := range was {
				if now[name].Hours < m.Hours {
					fields = append(fields, "["+name+"].hours")
				}
			}
			return fields
		},
	}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{row}
	})
	for _, hours := range []port{30, 3} {
		var at time.Time
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
			was, err := section.Stored(ctx, tx)
			if err != nil {
				return err
			}
			now := map[string]scan{"nas": {Hours: hours}}
			if _, err = section.Set(ctx, tx, "ada", settings.Input[map[string]scan]{Tag: was.Tag, Value: now}); err != nil {
				return err
			}
			if err = row.Shorter(ctx, tx, &was, now); err != nil {
				return err
			}
			at, err = settingsapi.SparedBefore(ctx, tx, "machines")
			return err
		})
		if at.IsZero() != (hours == 30) {
			t.Errorf("after %d hours everything before %v is spared", hours, at)
		}
	}
}

// Somebody types 3 hours in place of 30. What is there stays for a day.
func TestAShorterTimeSparesWhatIsThereForADay(t *testing.T) {
	var inSaved []time.Time
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.RemoveRight, r.Effects = fewerHours, "history.delete", byHours
				r.Saved = func(ctx context.Context, tx *sqlitestore.Tx, _ settings.Stored[scan]) error {
					at, err := settingsapi.SparedBefore(ctx, tx, "scan")
					inSaved = append(inSaved, at)
					return err
				}
			}
		}
	})
	spared := func() (at time.Time) {
		t.Helper()
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			at, err = settingsapi.SparedBefore(ctx, tx, "scan")
			return err
		})
		return at
	}
	save := func(hours string) answer {
		t.Helper()
		return a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":`+hours+`,"report":false}}`)
	}
	view[scan](t, save("30")) // the default is 24
	if at := spared(); !at.IsZero() {
		t.Errorf("after a longer time everything before %v is spared", at)
	}
	file := a.call(t, http.MethodGet, "export", "", "").body
	a.lacks = "history.delete"
	if got := save("3"); got.status == http.StatusOK || !spared().IsZero() {
		t.Errorf("a save that is refused: %d, and %v", got.status, spared())
	}
	a.lacks = "nothing"
	before := time.Now().Add(-time.Millisecond)
	view[scan](t, save("3"))
	first := spared()
	if first.Before(before) || time.Since(first) > time.Minute {
		t.Errorf("what is there is spared before %v, want about now", first)
	}
	if last := inSaved[len(inSaved)-1]; !last.Equal(first) {
		t.Errorf("the app's Saved finds %v, want %v", last, first)
	}
	view[scan](t, save("40"))
	if at := spared(); !at.Equal(first) {
		t.Errorf("a longer time changes it to %v", at)
	}
	time.Sleep(2 * time.Millisecond)
	if got := a.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK || !spared().After(first) {
		t.Errorf("a file with fewer hours: %d %s, and %v, want the day to begin anew after %v", got.status, got.body, spared(), first)
	}
	for hours, want := range []bool{23: true, 24: false} {
		if hours < 23 {
			continue
		}
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settingsapi_shorter set saved_at = ?", time.Now().Add(-time.Duration(hours)*time.Hour).UnixMilli())
			return err
		})
		if at := spared(); at.IsZero() == want {
			t.Errorf("%d hours later everything before %v is spared, want something: %t", hours, at, want)
		}
	}
}

// The version before kept everything, and this one goes by 24 hours until somebody has said yes
// to that. Then everything stays for a day all the same.
func TestAYesSparesWhatIsThereForADay(t *testing.T) {
	a := anew(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
				r.Effects = []settingsapi.SectionEffect{{Effect: settingsapi.Trusts, Fields: []string{"address"}}}
			}
		}
	})
	spared := func(section string) bool {
		t.Helper()
		var at time.Time
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			at, err = settingsapi.SparedBefore(ctx, tx, section)
			return err
		})
		return !at.IsZero()
	}
	if spared("scan") {
		t.Error("before the yes nothing may be deleted at all, and the day has begun")
	}
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
	if !spared("scan") || spared("site") {
		t.Errorf("after the yes: the scan is spared %t, the site, which deletes nothing, %t", spared("scan"), spared("site"))
	}
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settingsapi_shorter set saved_at = ?", time.Now().Add(-24*time.Hour).UnixMilli())
		return err
	})
	if spared("scan") {
		t.Error("a day later the scan is still spared")
	}
}

// Somebody types 3 hours in place of 30 on Friday, and the server is off until Monday.
func TestADayThatEndsWhileTheAppIsOffComesOnceMore(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.RemoveRight, r.Effects = fewerHours, "history.delete", byHours
			}
		}
	})
	save := func() {
		t.Helper()
		for _, hours := range []string{"30", "3"} {
			view[scan](t, a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":`+hours+`,"report":false}}`))
		}
	}
	passed := time.Duration(0) // since the save
	later := func(name string, spared bool) {
		t.Helper()
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
			at, err := settingsapi.SparedBefore(ctx, tx, "scan")
			if at.IsZero() == spared {
				t.Errorf("%s: everything before %v is spared, want something: %t", name, at, spared)
			}
			if ago := time.Since(at); spared && (ago < passed || ago > passed+time.Minute) {
				t.Errorf("%s: what is older than %v is spared, want what is older than the save %v ago", name, ago, passed)
			}
			return err
		})
	}
	pass := func(hours int) {
		t.Helper()
		passed += time.Duration(hours) * time.Hour
		a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
			ms := time.Duration(hours) * time.Hour / time.Millisecond
			_, err := tx.ExecContext(ctx, "update settingsapi_shorter set saved_at = saved_at - ?1, again_at = max(again_at - ?1, 0)", int64(ms))
			return err
		})
	}
	save()
	pass(20)
	a.begin(t, true)
	pass(5)
	later("the day is over, and the app was on", false)
	pass(40)
	a.begin(t, true)
	later("the first start after the day", true)
	pass(23)
	a.begin(t, true)
	later("the second day goes on", true)
	pass(1)
	later("the second day is over", false)
	a.begin(t, true)
	later("the next start", false)
	save()
	passed = 0
	pass(25)
	a.begin(t, true)
	later("the first start after the day of another save", true)
}
