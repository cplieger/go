package settingsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

// anew is an app that deletes by its hours and finds data from before its settings.
func anew(t *testing.T, edit ...func(*settingsapi.Set)) *app {
	t.Helper()
	a := newApp(t, append([]func(*settingsapi.Set){func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Effects = byHours
			}
		}
	}}, edit...)...)
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from settingsapi_confirmed")
		return err
	})
	a.begin(t, true)
	return a
}

// waits are the effects that nobody has confirmed, by the list and by Confirmed.
func (a *app) waits(t *testing.T) (open []settingsapi.Effect) {
	t.Helper()
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		for _, e := range settingsapi.Effect("").Values() {
			is, err := settingsapi.Confirmed(ctx, tx, settingsapi.Effect(e))
			if err != nil {
				return err
			}
			if !is {
				open = append(open, settingsapi.Effect(e))
			}
		}
		return nil
	})
	var s settingsapi.Sections
	if got := a.call(t, http.MethodGet, "sections", "", ""); json.Unmarshal([]byte(got.body), &s) != nil || s.Confirmed == nil || *s.Confirmed != (len(open) == 0) || !slices.Equal(s.Waits, open) || s.Waits == nil {
		t.Errorf("the list says %s, and Confirmed that %v wait", got.body, open)
	}
	a.condition(t, open)
	return open
}

// condition holds the condition for the status to the same.
func (a *app) condition(t *testing.T, open []settingsapi.Effect) {
	t.Helper()
	var all []health.Condition
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = settingsapi.Conditions(ctx, tx)
		return err
	})
	if len(open) == 0 {
		if len(all) != 0 {
			t.Errorf("nothing waits, and the status says %+v", all)
		}
		return
	}
	var want []string
	for _, e := range open {
		want = append(want, string(e))
	}
	if len(all) != 1 {
		t.Fatalf("the conditions are %+v, want one", all)
	}
	if err := settingsapi.ConditionCodes().Check(all[0]); err != nil {
		t.Error(err)
	}
	if effects, _ := all[0].Facts.Text("effects"); effects != strings.Join(want, ", ") || time.Since(all[0].Since) > time.Minute {
		t.Errorf("the status says %+v, want %v", all[0], want)
	}
}

// tag is that of the list, for whoever may read all of it.
func (a *app) tag(t *testing.T) string {
	t.Helper()
	lacks := a.lacks
	a.lacks = "nothing"
	defer func() { a.lacks = lacks }()
	var s settingsapi.Sections
	if got := a.call(t, http.MethodGet, "sections", "", ""); json.Unmarshal([]byte(got.body), &s) != nil || s.Tag == "" {
		t.Fatalf("no tag in %s", got.body)
	}
	return s.Tag
}

func (a *app) confirmed(t *testing.T) bool {
	t.Helper()
	return len(a.waits(t)) == 0
}

func TestSettingsYoungerThanTheDataAreConfirmedOnce(t *testing.T) {
	var a *app
	var landed []bool
	a = anew(t, func(s *settingsapi.Set) {
		s.Landed = func(context.Context) error {
			landed = append(landed, a.confirmed(t))
			return nil
		}
	})
	if a.confirmed(t) {
		t.Fatal("nobody has looked at them, and they count as confirmed")
	}
	view[scan](t, a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":30,"report":false}}`))
	if a.confirmed(t) {
		t.Error("a save of one section confirms all")
	}
	for range 2 {
		if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.status != http.StatusNoContent || !a.confirmed(t) {
			t.Fatalf("%d %s", got.status, got.body)
		}
	}
	if len(landed) != 3 || landed[0] || !landed[1] {
		t.Errorf("when the app takes the settings over they are confirmed: %v, want no, yes and yes", landed)
	}
	a.begin(t, true) // the next start
	if !a.confirmed(t) {
		t.Error("the app asks again at its next start")
	}
}

// Somebody brings a backup back and reads what a yes to its hours deletes.
func TestTheListSaysHowMuchAYesDeletes(t *testing.T) {
	count, broken, yes := 212, error(nil), false
	a := anew(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.RemoveRight = fewerHours, "history.delete"
				r.Losses = func(_ context.Context, _ sqlitestore.Queryer, now scan, field string) (settingsapi.Loss, error) {
					if now.Hours != 24 || field != "hours" || yes {
						t.Errorf("asked for %q of %+v, after a yes: %t; want the hours of now, before it", field, now, yes)
					}
					return settingsapi.Loss{Count: count, OldestAt: time.Date(2026, 3, 3, 8, 0, 0, 0, time.UTC)}, broken
				}
			}
		}
	})
	deletes := func(section string) string {
		t.Helper()
		var list struct {
			Sections []map[string]json.RawMessage `json:"sections"`
		}
		got := a.call(t, http.MethodGet, "sections", "", "")
		if err := json.Unmarshal([]byte(got.body), &list); err != nil {
			t.Fatal(err)
		}
		for _, s := range list.Sections {
			if string(s["name"]) == `"`+section+`"` {
				return string(s["deletes"])
			}
		}
		return "no section"
	}
	if got, want := deletes("scan"), `[{"oldest_at":"2026-03-03T08:00:00Z","field":"hours","count":212}]`; got != want {
		t.Errorf("before a yes the list says %s, want %s", got, want)
	}
	if got := deletes("mail"); got != "" {
		t.Errorf("a section that deletes nothing says %s", got)
	}
	count = 0
	if got := deletes("scan"); got != "[]" {
		t.Errorf("where nothing goes the list says %s, want an empty list", got)
	}
	broken = errors.New("the disk does not answer")
	if got := a.call(t, http.MethodGet, "sections", "", ""); got.status != http.StatusInternalServerError {
		t.Errorf("a count that fails: %d %s", got.status, got.body)
	}
	broken, count = nil, 212
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
	yes = true
	if got := deletes("scan"); got != "" {
		t.Errorf("after the yes the list still says %s", got)
	}
}

// Each machine of a map has hours of its own. One that this version cannot read waits also
// after a yes, so nobody says how much goes by it.
func TestTheListCountsEachEntryOfAMap(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{
			Section: section, RemoveAction: "shorten_history", Effects: byHours,
			Removes: func(_, _ map[string]scan) []string { return nil },
			Losses: func(_ context.Context, _ sqlitestore.Queryer, now map[string]scan, field string) (settingsapi.Loss, error) {
				name, _, _ := strings.Cut(strings.TrimPrefix(field, "["), "]")
				return settingsapi.Loss{Count: int(now[name].Hours)}, nil
			},
		}}
	})
	view[map[string]scan](t, a.call(t, http.MethodPut, "machines", view[map[string]scan](t, a.call(t, http.MethodGet, "machines", "", "")).Tag, `{"value":{"nas":{"hours":9,"report":false},"/config":{"hours":4,"report":false}}}`))
	a.inSave(t, settingsapi.AskAgain)
	a.begin(t, true)
	const folder, nas = `{"field":"[/config].hours","count":4}`, `{"field":"[nas].hours","count":9}`
	if got := a.call(t, http.MethodGet, "sections", "", "").body; !strings.Contains(got, `"deletes":[`+folder+","+nas+"]") {
		t.Errorf("the list says %s, want 4 and 9", got)
	}
	a.breakStored(t, "$.nas.hours")
	if got := a.call(t, http.MethodGet, "sections", "", "").body; !strings.Contains(got, `"deletes":[`+folder+"]") {
		t.Errorf("the list says %s, want nothing of the one that cannot be read", got)
	}
}

// An app names each field that deletes in an effect of its own.
func TestTheListCountsByEveryEffectThatDeletes(t *testing.T) {
	a := anew(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.RemoveRight = fewerHours, "history.delete"
				r.Effects = []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"hours"}}, {Effect: settingsapi.Deletes, Fields: []string{"report"}}}
				r.Losses = func(_ context.Context, _ sqlitestore.Queryer, _ scan, field string) (settingsapi.Loss, error) {
					return map[string]settingsapi.Loss{"report": {Count: 212}}[field], nil
				}
			}
		}
	})
	if got := a.call(t, http.MethodGet, "sections", "", "").body; !strings.Contains(got, `"deletes":[{"field":"report","count":212}]`) {
		t.Errorf("the list says %s, want what goes by the second effect", got)
	}
}

// The question is on a page already when somebody brings the data of last week back. Whoever
// says yes there has not seen that.
func TestAYesFromBeforeARestoreCountsForNothing(t *testing.T) {
	a := anew(t)
	before := a.tag(t)
	time.Sleep(2 * time.Millisecond) // the store keeps whole ones
	a.inSave(t, settingsapi.AskAgain)
	a.begin(t, true)
	if got := a.call(t, http.MethodPost, "confirm", before, ""); got.code != httpwire.CodeStaleVersion || a.confirmed(t) {
		t.Errorf("the page from before the restore: %d %s, confirmed %t", got.status, got.body, a.confirmed(t))
	}
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.status != http.StatusNoContent || !a.confirmed(t) {
		t.Errorf("one from after it: %d %s", got.status, got.body)
	}
}

// changing is an app whose versions begin with other values, and do other things by them.
type changing struct {
	*app
	hours   int
	effects []settingsapi.SectionEffect
}

func newChanging(t *testing.T) *changing {
	t.Helper()
	c := &changing{hours: 24, effects: byHours}
	c.app = newApp(t, c.version)
	return c
}

func (c *changing) version(s *settingsapi.Set) {
	for _, r := range s.Rows {
		if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
			r.Section.Default, r.Effects = func() scan { return scan{Hours: port(c.hours)} }, c.effects
		}
	}
}

// next is the next start.
func (c *changing) next(t *testing.T, name string, hasData bool, want ...settingsapi.Effect) {
	t.Helper()
	c.version(c.of)
	c.begin(t, hasData)
	if open := c.waits(t); !slices.Equal(open, want) {
		t.Errorf("%s: %v wait, want %v", name, open, want)
	}
}

func (c *changing) confirm(t *testing.T) {
	t.Helper()
	if got := c.call(t, http.MethodPost, "confirm", c.tag(t), ""); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
}

func (c *changing) save(t *testing.T, value string) {
	t.Helper()
	time.Sleep(2 * time.Millisecond) // the store keeps whole ones
	view[scan](t, c.call(t, http.MethodPut, "scan", view[scan](t, c.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":`+value+`}`))
}

// A version of the app begins with fewer hours, or shares something new. Nobody has said yes
// to that, and what has nothing to do with it goes on.
func TestAnotherStartValueIsAskedAbout(t *testing.T) {
	shares := append(slices.Clone(byHours), settingsapi.SectionEffect{Effect: settingsapi.Shares, Fields: []string{"report"}})
	c := newChanging(t) // a new app, so it is confirmed
	c.next(t, "the same version", true)
	c.hours = 12
	c.next(t, "fewer hours and no data", false)
	c.next(t, "the same once more", true)
	c.hours = 6
	c.next(t, "fewer hours and data", true, settingsapi.Deletes)
	c.next(t, "the next start of it", true, settingsapi.Deletes)
	c.confirm(t)
	c.next(t, "once somebody has confirmed it", true)
	c.effects = shares
	c.next(t, "it shares something new", true, settingsapi.Shares)
	c.effects = byHours
	c.next(t, "it shares no longer", true)
	c.effects = shares
	c.next(t, "it shares again", true, settingsapi.Shares)
	c.confirm(t)
	c.inSave(t, settingsapi.AskAgain)
	c.next(t, "the data of another file is from a backup", true, settingsapi.Deletes, settingsapi.Shares)
	c.effects = nil
	c.next(t, "nothing is left that anybody could say yes to", true)
}

// Whoever has chosen 40 hours goes by 40 before and after an update.
func TestWhatSomebodyHasSavedIsNotAskedAbout(t *testing.T) {
	c := newChanging(t)
	c.save(t, `{"hours":40,"report":false}`)
	c.next(t, "after a save", true)
	c.hours = 6
	c.next(t, "the version begins with fewer hours", true)
	c.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settings_sections set body = json_remove(body, '$.hours') where name = 'scan'")
		return err
	})
	c.next(t, "an old save without the hours, which somebody has confirmed since", true, settingsapi.Deletes)
	c.confirm(t)
	time.Sleep(2 * time.Millisecond)
	c.save(t, `{"hours":3,"report":false}`)
	c.next(t, "after another save", true)

	// This version does not know the field that the next one deletes by, so no save had it.
	c.effects = []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"report"}}}
	c.save(t, `{"hours":4,"report":false}`)
	c.next(t, "it deletes by a field that is new to it", true, settingsapi.Deletes)
}

// keep is a section with a part, which can be one of the forms that have no value.
type keep[R any] struct {
	Retention R `json:"retention"`
}

type keepOne struct {
	Count int `json:"count"`
}

type keepTwo struct {
	Count int `json:"count"`
	Days  int `json:"days"`
}

// one is an app with a single section that deletes by all of its retention.
func one[T any](t *testing.T, dir string, open func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), start T) *app {
	t.Helper()
	section := &settings.Section[T]{Name: "history", Default: func() T { return start }}
	return appIn(t, dir, open, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[T, settingsapi.NoSecrets]{
			Section: section, Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"retention"}}},
		}}
	})
}

// A version adds a number of days to what an app deletes by. The save of somebody before it had
// none, so nobody has chosen the days, whether the app has started since that save or not.
func TestAMemberThatIsNewIsAskedAbout(t *testing.T) {
	week := keepTwo{Days: 7}
	for _, again := range []bool{false, true} {
		update(t, again, keep[keepOne]{}, keep[keepTwo]{week}, settingsapi.Deletes)
		update(t, again, keep[httpwire.Null[keepOne]]{}, keep[httpwire.Null[keepTwo]]{httpwire.Null[keepTwo]{V: week, Valid: true}}, settingsapi.Deletes)
		update(t, again, keep[*httpwire.Null[keepOne]]{}, keep[*httpwire.Null[keepTwo]]{&httpwire.Null[keepTwo]{V: week, Valid: true}}, settingsapi.Deletes)
	}
}

// A version lets the same part be null. The value of somebody is the one it was.
func TestAPartThatCanBeNullIsNotAskedAbout(t *testing.T) {
	update(t, true, keep[keepOne]{}, keep[httpwire.Null[keepOne]]{})
	update(t, true, keep[keepOne]{}, keep[*httpwire.Null[keepOne]]{})
}

// update goes from the version with before to that with after, and holds what waits then to waits.
// Somebody saves 400 before it. again says whether the app has started between the two.
func update[A, B any](t *testing.T, again bool, before A, after B, waits ...settingsapi.Effect) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "live")
	a := one(t, dir, sqlitestore.Create, before)
	a.begin(t, true)
	time.Sleep(2 * time.Millisecond)
	view[A](t, a.call(t, http.MethodPut, "history", view[A](t, a.call(t, http.MethodGet, "history", "", "")).Tag, `{"value":{"retention":{"count":400}}}`))
	if again {
		a.begin(t, true)
	}
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	a = one(t, dir, sqlitestore.Open, after)
	a.begin(t, true)
	want := `"value":{"retention":{"count":400}}`
	if len(waits) > 0 {
		want = `"value":{"retention":{"count":400,"days":7}}`
	}
	if got := a.call(t, http.MethodGet, "history", "", ""); !strings.Contains(got.body, want) {
		t.Fatalf("%T: the app goes by %s, want the 400 of somebody and a 7 of nobody where there are days", after, got.body)
	}
	if open := a.waits(t); !slices.Equal(open, waits) {
		t.Errorf("%T, a start between the save and the version: %t; %v wait, want %v", after, again, open, waits)
	}
}

// A value that this version cannot read is replaced by the start value. That was confirmed once,
// and somebody has chosen another one since.
func TestAValueThatCannotBeReadIsAskedAbout(t *testing.T) {
	c := newChanging(t)
	c.save(t, `{"hours":40,"report":false}`)
	c.breakHours(t)
	c.next(t, "the 40 hours cannot be read, and it goes by the 24 of the start", true, settingsapi.Deletes)
	c.confirm(t)
	c.next(t, "somebody has said yes to the 24", true)
	c.save(t, `{"hours":30,"report":false}`)
	c.next(t, "and saved 30", true)
}

func (c *changing) breakHours(t *testing.T) {
	t.Helper()
	c.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settings_sections set body = json_set(body, '$.hours', 'many') where name = 'scan'")
		return err
	})
}

// A file of settings can be older than what somebody has chosen since, or lack a field. What it
// changes waits, and what it leaves goes on.
func TestWhatAFileChangesIsAskedAbout(t *testing.T) {
	c := newChanging(t)
	c.save(t, `{"hours":30,"report":false}`)
	file := c.call(t, http.MethodGet, "export", "", "").body
	bring := func(name string, want ...settingsapi.Effect) {
		t.Helper()
		if got := c.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK {
			t.Fatalf("%d %s", got.status, got.body)
		}
		if open := c.waits(t); !slices.Equal(open, want) {
			t.Errorf("%s: %v wait, want %v", name, open, want)
		}
	}
	bring("the file has what is there")
	c.save(t, `{"hours":400,"report":false}`)
	bring("somebody has chosen 400 since", settingsapi.Deletes)
	c.next(t, "the next start", true, settingsapi.Deletes)
	c.confirm(t)
	c.next(t, "once it is confirmed", true)
}

// Somebody looks at the settings, another person changes them, and the first one says yes. That
// is a yes to something they have not seen.
func TestAYesIsToWhatSomebodyHasSeen(t *testing.T) {
	c := newChanging(t)
	c.hours = 6
	c.next(t, "a version with fewer hours", true, settingsapi.Deletes)
	seen := c.tag(t)
	c.save(t, `{"hours":2,"report":false}`)
	if got := c.call(t, http.MethodPost, "confirm", seen, ""); got.code != httpwire.CodeStaleVersion || c.confirmed(t) {
		t.Errorf("a yes to the hours of before: %d %s", got.status, got.body)
	}
	if got := c.call(t, http.MethodPost, "confirm", "", ""); got.status < 400 || c.confirmed(t) {
		t.Errorf("a yes to nothing: %d %s", got.status, got.body)
	}
	seen = c.tag(t)
	for range 2 { // the answer to the first one was lost
		if got := c.call(t, http.MethodPost, "confirm", seen, ""); got.status != http.StatusNoContent {
			t.Fatalf("%d %s", got.status, got.body)
		}
	}
	c.next(t, "a yes to the hours of now", true)

	time.Sleep(2 * time.Millisecond)
	c.inSave(t, settingsapi.AskAgain) // as after a restore, with the same hours
	c.next(t, "other data under the same hours", true, settingsapi.Deletes)
	if got := c.call(t, http.MethodPost, "confirm", seen, ""); got.code != httpwire.CodeStaleVersion {
		t.Errorf("a yes from before the restore: %d %s", got.status, got.body)
	}

	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
				r.ReadRight = "site_read"
			}
		}
	})
	a.lacks = "site_read"
	if got := a.call(t, http.MethodGet, "sections", "", ""); strings.Contains(got.body, `"tag"`) {
		t.Errorf("whoever may not read all of it hears a tag made of all: %s", got.body)
	}
}

// Somebody goes back to the state before an update, which has changed these tables too. The yes in
// it is of then, and what was new then is old now, so the job would delete it at once.
func TestTheWayBackAsksOnceMore(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Effects = byHours
			}
		}
	})
	a.begin(t, true)
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.status != http.StatusNoContent || !a.confirmed(t) {
		t.Fatalf("%d %s", got.status, got.body)
	}
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error { // another effect waits
		_, err := tx.ExecContext(ctx, "insert into settingsapi_waits values('trusts', 1)")
		return err
	})
	before := a.config
	a.config = func() sqlitestore.Config {
		c := before()
		for i := range c.Files[0].Parts {
			if p := &c.Files[0].Parts[i]; p.Name == "settingsapi" {
				p.Steps = append(p.Steps, sqlitestore.Step{SQL: "create table settingsapi_later(text text primary key) strict"})
			}
		}
		return c
	}
	a.again(t)
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.config = before
	if err := sqlitestore.Back(t.Context(), a.config(), ""); err != nil {
		t.Fatal(err)
	}
	var err error
	if a.set, err = sqlitestore.Open(t.Context(), a.config()); err != nil {
		t.Fatal(err)
	}
	var rows int
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, "select (select count(*) from settingsapi_confirmed) + (select count(*) from settingsapi_waits)").Scan(&rows)
	})
	if rows != 0 {
		t.Errorf("%d rows of then are still there", rows)
	}
	a.begin(t, true)
	if open := a.waits(t); !slices.Equal(open, []settingsapi.Effect{settingsapi.Deletes}) {
		t.Errorf("after the way back %v wait, want deletes", open)
	}
}

// An app deletes in its own Saved, in the save that a file comes in with. The file has fewer
// hours than somebody has chosen, so it deletes nothing yet.
func TestTheAppsSavedFindsThatAFileWaits(t *testing.T) {
	var asked []bool
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Effects = byHours
				r.Saved = func(ctx context.Context, tx *sqlitestore.Tx, _ settings.Stored[scan]) error {
					is, err := settingsapi.Confirmed(ctx, tx, settingsapi.Deletes)
					asked = append(asked, is)
					return err
				}
			}
		}
	})
	c := &changing{app: a, hours: 24, effects: byHours}
	c.save(t, `{"hours":30,"report":false}`)
	file := c.call(t, http.MethodGet, "export", "", "").body
	c.save(t, `{"hours":400,"report":false}`)
	if got := c.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	if !slices.Equal(asked, []bool{true, true, false}) {
		t.Errorf("Saved hears that the settings are confirmed: %v, want yes for both saves and no for the file", asked)
	}
}

// In a map each entry has the fields. A new entry is somebody's doing, a new field is not.
func TestTheEntriesOfAMapAreConfirmed(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	row := &settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{Section: section, Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Starts, Fields: []string{"hours"}}}}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{row}
	})
	next := func(name string, want ...settingsapi.Effect) {
		t.Helper()
		a.begin(t, true)
		if open := a.waits(t); !slices.Equal(open, want) {
			t.Errorf("%s: %v wait, want %v", name, open, want)
		}
	}
	next("no machine yet")
	time.Sleep(2 * time.Millisecond)
	view[map[string]scan](t, a.call(t, http.MethodPut, "machines", view[map[string]scan](t, a.call(t, http.MethodGet, "machines", "", "")).Tag, `{"value":{"nas.home":{"hours":9,"report":false}}}`))
	next("somebody has added one")
	next("and nothing since")
	row.Effects = []settingsapi.SectionEffect{{Effect: settingsapi.Starts, Fields: []string{"hours", "report"}}}
	next("a version starts something by a field that is new", settingsapi.Starts)
	row.Effects = []settingsapi.SectionEffect{{Effect: settingsapi.Starts}}
	next("a version starts something by all of it", settingsapi.Starts)
}

// A section that only a person saves is confirmed by a person, and Saving is asked as in every
// write.
func TestAConfirmationIsHeldLikeASave(t *testing.T) {
	stops := false
	a := anew(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
				r.SaveAccess = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "admin", PersonOnly: true}
			}
		}
		s.Codes = []errcode.Code{"scan_no_mail"}
		s.Saving = func(context.Context, *sqlitestore.Tx) error {
			if stops {
				return &httpwire.Error{Code: "scan_no_mail", Message: "no longer an owner"}
			}
			return nil
		}
	})
	a.key = true
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.code != "auth_forbidden" {
		t.Errorf("a key: %d %s", got.status, got.body)
	}
	a.key, stops = false, true
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.code != "scan_no_mail" {
		t.Errorf("while Saving refuses: %d %s", got.status, got.body)
	}
	stops = false
	if a.confirmed(t) {
		t.Fatal("they are confirmed after two refusals")
	}
	if got := a.call(t, http.MethodPost, "confirm", a.tag(t), ""); got.status != http.StatusNoContent || !a.confirmed(t) {
		t.Errorf("a person: %d %s", got.status, got.body)
	}
}

// To confirm a start value that deletes is to save it.
func TestWhoMayConfirm(t *testing.T) {
	deletes := func(byKey bool) func(*settingsapi.Set) {
		return func(s *settingsapi.Set) {
			for _, r := range s.Rows {
				if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
					r.Removes, r.Effects, r.RemoveRight, r.RemoveAction, r.RemoveByKey = fewerHours, byHours, "history.delete", "shorten_history", byKey
				}
				if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
					r.ReadRight = "site_read"
				}
			}
		}
	}
	for name, tc := range map[string]struct {
		lacks      string
		code       errcode.Code
		key, old   bool
		byKey      bool
		keyMay     bool
		wantReason string
	}{
		"a person who has just signed in":         {},
		"a person who has signed in before":       {old: true, code: "auth_forbidden"},
		"without the right of one section":        {lacks: "connections", code: settingsapi.CodeRightMissing, wantReason: "connections"},
		"without the right to delete":             {lacks: "history.delete", code: settingsapi.CodeRightMissing, wantReason: "history.delete"},
		"a key where only a person deletes":       {key: true, code: httpwire.CodePersonRequired},
		"a key that may delete":                   {key: true, byKey: true},
		"a key that the guard lets":               {key: true, keyMay: true},
		"a key that the guard lets, no right":     {key: true, keyMay: true, lacks: "history.delete", code: settingsapi.CodeRightMissing, wantReason: "history.delete"},
		"without the right to read one section":   {lacks: "site_read", code: settingsapi.CodeRightMissing, wantReason: "site_read"},
		"a key without the right that this takes": {key: true, byKey: true, lacks: "history.delete", code: settingsapi.CodeRightMissing, wantReason: "history.delete"},
	} {
		t.Run(name, func(t *testing.T) {
			a := anew(t, deletes(tc.byKey))
			a.key, a.keyMay, a.old, a.lacks = tc.key, tc.keyMay, tc.old, "nothing"
			if tc.lacks != "" {
				a.lacks = tc.lacks
			}
			got := a.call(t, http.MethodPost, "confirm", a.tag(t), "")
			if got.code != tc.code || !strings.Contains(got.body, tc.wantReason) {
				t.Errorf("%d %s, want the code %q and %q", got.status, got.body, tc.code, tc.wantReason)
			}
			a.lacks = "nothing"
			if is := a.confirmed(t); is != (tc.code == "") {
				t.Errorf("after it they are confirmed: %t", is)
			}
		})
	}
}

func TestTheEffectsOfASection(t *testing.T) {
	with := func(effects ...settingsapi.SectionEffect) func(*settingsapi.Set) {
		return func(s *settingsapi.Set) {
			for _, r := range s.Rows {
				if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
					r.Effects = effects
				}
			}
		}
	}
	a := newApp(t, with(settingsapi.SectionEffect{Effect: settingsapi.Deletes, Fields: []string{"hours"}}, settingsapi.SectionEffect{Effect: settingsapi.Shares, Fields: []string{"report"}}))
	if got := a.call(t, http.MethodGet, "sections", "", ""); !strings.Contains(got.body, `"effects":[{"effect":"deletes","fields":["hours"]},{"effect":"shares","fields":["report"]}]`) || strings.Count(got.body, `"effects":[]`) != 2 {
		t.Errorf("the list says %s", got.body)
	}
	for name, e := range map[string]settingsapi.SectionEffect{
		"an effect there is not": {Effect: "burns", Fields: []string{"hours"}},
		"no field":               {Effect: settingsapi.Deletes},
		"a field there is not":   {Effect: settingsapi.Deletes, Fields: []string{"days"}},
		"a field below a number": {Effect: settingsapi.Deletes, Fields: []string{"hours.days"}},
	} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		with(e)(&set)
		if _, err := settingsapi.Adapter(set); err == nil || !strings.Contains(err.Error(), "effect") {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
	type Keep struct {
		Days int `json:"days"`
	}
	type Plain struct {
		Folder string `json:"folder"`
	}
	type nested struct {
		Plain
		Keep   `json:"retention"`
		ByHost map[string]Keep      `json:"by_host"`
		Unset  httpwire.Null[Keep]  `json:"unset"`
		Left   *httpwire.Null[Keep] `json:"left"`
	}
	for field, want := range map[string]bool{"folder": true, "retention.days": true, "unset.days": true, "left.days": true, "by_host": true, "by_host.nas": false, "days": false, "Plain.folder": false} {
		section := &settings.Section[nested]{Name: "history"} // nobody has chosen what is unset
		sections, err := settings.New("test", nil, httpwire.FieldsRefused, section)
		if err != nil {
			t.Fatal(err)
		}
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Settings, set.Tables = sections, nil
		set.Rows = []settingsapi.Row{&settingsapi.Section[nested, settingsapi.NoSecrets]{Section: section, Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Trusts, Fields: []string{field}}}}}
		if _, err := settingsapi.Adapter(set); (err == nil) != want {
			t.Errorf("the field %q: %v, want it taken: %t", field, err, want)
		}
	}
	var set settingsapi.Set
	newApp(t, func(s *settingsapi.Set) { set = *s })
	for _, r := range set.Rows {
		if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
			r.Removes, r.RemoveRight = fewerHours, "history.delete"
		}
	}
	if _, err := settingsapi.Adapter(set); err == nil || !strings.Contains(err.Error(), "effect") {
		t.Errorf("a section that deletes and does not say by which field: %v", err)
	}
}
