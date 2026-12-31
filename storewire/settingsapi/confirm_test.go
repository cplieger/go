package settingsapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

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

func (a *app) confirmed(t *testing.T) (is bool) {
	t.Helper()
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		is, err = settingsapi.Confirmed(ctx, tx)
		return err
	})
	var s settingsapi.Sections
	if got := a.call(t, http.MethodGet, "sections", "", ""); json.Unmarshal([]byte(got.body), &s) != nil || s.Confirmed == nil || *s.Confirmed != is {
		t.Errorf("the list says %s, and Confirmed %t", got.body, is)
	}
	return is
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

// A version of the app begins with fewer hours, or deletes by something new. Nobody has said
// yes to that.
func TestAnotherStartValueIsAskedAbout(t *testing.T) {
	hours := 24
	effects := byHours
	version := func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Section.Default, r.Effects = func() scan { return scan{Hours: port(hours)} }, effects
			}
		}
	}
	a := newApp(t, version) // a new app, so it is confirmed
	next := func(name string, hasData, want bool) {
		t.Helper()
		version(a.of)
		a.begin(t, hasData)
		if is := a.confirmed(t); is != want {
			t.Errorf("%s: confirmed %t, want %t", name, is, want)
		}
	}
	next("the same version", true, true)
	hours = 12
	next("fewer hours and no data", false, true)
	next("the same once more", true, true)
	hours = 6
	next("fewer hours and data", true, false)
	next("the next start of it", true, false)
	if got := a.call(t, http.MethodPost, "confirm", "", ""); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
	next("once somebody has confirmed it", true, true)
	effects = append(slices.Clone(byHours), settingsapi.SectionEffect{Effect: settingsapi.Shares, Fields: []string{"report"}})
	next("something new that it shares", true, false)
	effects = byHours
	next("no longer, and no yes was given meanwhile", true, false)
	effects = append(slices.Clone(byHours), settingsapi.SectionEffect{Effect: settingsapi.Shares, Fields: []string{"report"}})
	next("the version that shares, once more", true, false)
	if got := a.call(t, http.MethodPost, "confirm", "", ""); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
	next("once it is confirmed", true, true)
	effects = byHours
	next("it no longer shares, so there is nothing new", true, true)
	a.inSave(t, settingsapi.AskAgain)
	next("the data of another file is from a backup", true, false)
	effects = nil
	next("nothing is left that anybody could say yes to", true, true)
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
