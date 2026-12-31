package settingsapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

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
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settingsapi_shorter set saved_at = saved_at - ?", settingsapi.SpareTime.Milliseconds())
		return err
	})
	if at := spared(); !at.IsZero() {
		t.Errorf("a day later everything before %v is spared", at)
	}
}
