package settingsapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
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
	if got := a.call(t, http.MethodGet, "sections", "", ""); json.Unmarshal([]byte(got.body), &s) != nil || s.Confirmed == nil || *s.Confirmed != (len(open) == 0) || !slices.Equal(s.Waits, open) {
		t.Errorf("the list says %s, and Confirmed that %v wait", got.body, open)
	}
	return open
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
		if got := a.call(t, http.MethodPost, "confirm", "", ""); got.status != http.StatusNoContent || !a.confirmed(t) {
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
	if got := c.call(t, http.MethodPost, "confirm", "", ""); got.status != http.StatusNoContent {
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
	c.save(t, `{"hours":3,"report":false}`)
	c.next(t, "after another save", true)

	// This version does not know the field that the next one deletes by, so no save had it.
	c.effects = []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"report"}}}
	c.save(t, `{"hours":4,"report":false}`)
	c.next(t, "it deletes by a field that is new to it", true, settingsapi.Deletes)
}

// In a map each entry has the fields. A new entry is somebody's doing, a new field is not.
func TestTheEntriesOfAMapAreConfirmed(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	row := &settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{Section: section, Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Starts, Fields: []string{"hours"}}}}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, section); err != nil {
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
	if got := a.call(t, http.MethodPost, "confirm", "", ""); got.code != "auth_forbidden" {
		t.Errorf("a key: %d %s", got.status, got.body)
	}
	a.key, stops = false, true
	if got := a.call(t, http.MethodPost, "confirm", "", ""); got.code != "scan_no_mail" {
		t.Errorf("while Saving refuses: %d %s", got.status, got.body)
	}
	stops = false
	if a.confirmed(t) {
		t.Fatal("they are confirmed after two refusals")
	}
	if got := a.call(t, http.MethodPost, "confirm", "", ""); got.status != http.StatusNoContent || !a.confirmed(t) {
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
		wantReason string
	}{
		"a person who has just signed in":         {},
		"a person who has signed in before":       {old: true, code: "auth_forbidden"},
		"without the right of one section":        {lacks: "connections", code: settingsapi.CodeRightMissing, wantReason: "connections"},
		"without the right to delete":             {lacks: "history.delete", code: settingsapi.CodeRightMissing, wantReason: "history.delete"},
		"a key where only a person deletes":       {key: true, code: httpwire.CodePersonRequired},
		"a key that may delete":                   {key: true, byKey: true},
		"without the right to read one section":   {lacks: "site_read", code: settingsapi.CodeRightMissing, wantReason: "site_read"},
		"a key without the right that this takes": {key: true, byKey: true, lacks: "history.delete", code: settingsapi.CodeRightMissing, wantReason: "history.delete"},
	} {
		t.Run(name, func(t *testing.T) {
			a := anew(t, deletes(tc.byKey))
			a.key, a.old, a.lacks = tc.key, tc.old, "nothing"
			if tc.lacks != "" {
				a.lacks = tc.lacks
			}
			got := a.call(t, http.MethodPost, "confirm", "", "")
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
		Keep    `json:"retention"`
		ByHost  map[string]Keep `json:"by_host"`
		Pointer *Keep           `json:"pointer"`
	}
	for field, want := range map[string]bool{"folder": true, "retention.days": true, "pointer.days": true, "by_host": true, "by_host.nas": false, "days": false, "Plain.folder": false} {
		section := &settings.Section[nested]{Name: "history"}
		sections, err := settings.New("test", nil, section)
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
