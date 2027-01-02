package backupapi_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
)

type mail struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

type mailSecrets struct {
	Password httpwire.Secret `json:"password,omitzero"`
}

func (a *app) mail(t *testing.T) settingsapi.View[mail] {
	t.Helper()
	return as[settingsapi.View[mail]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/mail", ""))
}

func (a *app) saveMail(t *testing.T, body string) {
	t.Helper()
	if got := a.call(t, http.MethodPut, "settings/mail", body, "If-Match", `"`+a.mail(t).Tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
}

func (a *app) saveHour(t *testing.T, hour string) {
	t.Helper()
	tag := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", "")).Tag
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":`+hour+`,"nightly":7,"by_hand":7,"by_key":3}}`, "If-Match", `"`+tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
}

func (a *app) settingsOf(t *testing.T, run backupapi.Name, agreed string) answer {
	t.Helper()
	return a.call(t, http.MethodPost, "backups/settings", `{"run":"`+string(run)+`"`+agreed+`}`)
}

// changedSince makes a backup, and then changes the settings and the data.
func changedSince(t *testing.T) (a *app, run backupapi.Name) {
	t.Helper()
	a = newApp(t)
	a.saveHour(t, "3")
	a.saveMail(t, `{"value":{"host":"old.example.org","port":25},"secrets":{"password":"made-up one"}}`)
	a.note1(t, "app", "notes", "one")
	a.note1(t, "app", "links", "https://old.example.org")
	run = a.made(t).Run
	a.saveMail(t, `{"value":{"host":"new.example.org","port":587},"secrets":{"password":"made-up two"}}`)
	a.note1(t, "app", "notes", "two")
	a.note1(t, "app", "links", "https://www.example.org") // the greater one, which the table would give today
	return a, run
}

func TestTheSettingsOfABackupAlone(t *testing.T) {
	a, run := changedSince(t)
	a.saveHour(t, "4")
	landed := 0
	a.landed = func() error { landed++; return nil }

	v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.settingsOf(t, run, "")).Attempt)
	if v.Failed != "" || v.Run != run || v.Settings == nil || len(v.Fields) != 0 {
		t.Fatalf("the attempt: %+v", v)
	}
	if s := v.Settings; !slices.Equal(s.Sections, []string{"mail"}) || !slices.Equal(s.Changed["mail"], []string{"host", "port", "secrets.password"}) || !slices.Equal(s.Kept, []string{"backups"}) || !slices.Equal(s.SecretsMissing, []string{"mail.password"}) {
		t.Errorf("what came back: %+v", s)
	}
	if m := a.mail(t); m.Value != (mail{Host: "old.example.org", Port: 25}) || m.Saved.By != "ada" || m.Secrets["password"] != "again" {
		t.Errorf("the section: %+v", m)
	}
	if o := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", "")); o.Value.Hour != 4 || o.Offered == nil || o.Offered.Hour != 3 {
		t.Errorf("what belongs to this installation: %+v", o)
	}
	if !slices.Equal(a.links, []string{"https://old.example.org"}) {
		t.Errorf("the table of the settings: %v", a.links)
	}
	if n := a.state(t).Counts["notes"]; n != 2 || a.restart.Load() != 0 || landed != 1 {
		t.Errorf("%d notes, %d restarts, the app took the settings over %d times; want 2, 0 and 1", n, a.restart.Load(), landed)
	}
	if want := (backupapi.Act{Does: backupapi.DeedSettings, Run: run}); len(a.acts) != 1 || a.acts[0] != want {
		t.Errorf("the app heard of %+v", a.acts)
	}
	a.made(t) // the turn is free again
}

func TestSettingsThatAreRefusedAtOnce(t *testing.T) {
	a, run := changedSince(t)
	refused := func(name string, got answer, code errcode.Code) {
		t.Helper()
		if got.code != code {
			t.Errorf("%s: %d %s, want %s", name, got.status, got.body, code)
		}
	}
	refused("a run nobody made", a.settingsOf(t, "20200101T000000Z-00000000", ""), backupapi.CodeUnknown)
	a.stops = errors.New("the log is full")
	refused("one that the app stops", a.settingsOf(t, run, ""), httpwire.CodeInternalError)
	a.stops = nil
	a.lacks = "settings"
	refused("somebody who may not save settings", a.settingsOf(t, run, ""), settingsapi.CodeRightMissing)
	a.lacks = "admin"
	refused("somebody who may not bring a backup back", a.settingsOf(t, run, ""), "auth_forbidden")
	a.lacks = "nothing"

	var begun answer
	a.during = func() { begun = a.call(t, http.MethodPost, "backups/make", "") }
	refused("one beside a backup that has just begun", a.settingsOf(t, run, ""), backupapi.CodeRunning)
	a.during = nil
	a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, begun).Attempt)

	other := newApp(t)
	carry := func(run backupapi.Name) {
		t.Helper()
		runs := a.runs(t)
		for _, f := range runs[slices.IndexFunc(runs, func(r backupapi.Run) bool { return r.Run == run })].Files {
			b, err := os.ReadFile(filepath.Join(a.root, "backups", f.Name))
			if err == nil {
				err = os.WriteFile(filepath.Join(other.root, "backups", f.Name), b, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	carry(run)
	got := other.settingsOf(t, run, "")
	if refused("another server's", got, backupapi.CodeNotAgreed); got.reason != "other_store" {
		t.Errorf("its reason is %q", got.reason)
	}
	v := other.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, other.settingsOf(t, run, `,"agreed":["other_store"]`)).Attempt)
	if v.Failed != "" || other.mail(t).Value.Host != "old.example.org" {
		t.Errorf("another server's that a person has agreed to: %+v, %+v", v, other.mail(t))
	}

	a.later = true
	a.again(t)
	newer := a.made(t).Run
	carry(newer)
	refused("one of a newer version", other.settingsOf(t, newer, `,"agreed":["other_store"]`), backupapi.CodeNewer)

	for _, f := range a.runs(t)[0].Files {
		if f.File == "app" {
			if err := os.WriteFile(filepath.Join(a.root, "backups", f.Name), []byte("SQLite format 3\x00 and nothing more"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, r := range a.runs(t) {
		if r.Refused != "" {
			refused("a damaged one", a.settingsOf(t, r.Run, ""), backupapi.CodeDamaged)
		} else if slices.Contains(r.Missing, "app") {
			got := a.settingsOf(t, r.Run, "")
			if got.code != httpwire.CodeInvalidBody || !slices.Equal(got.fields, []string{"run unknown"}) {
				t.Errorf("one without the file of the settings: %d %s", got.status, got.body)
			}
		}
	}
	if m := a.mail(t); m.Value.Host != "new.example.org" {
		t.Errorf("after all this: %+v", m)
	}
}

func TestSettingsThatDoNotComeBack(t *testing.T) {
	a, run := changedSince(t)
	fails := func(name string, failed backupapi.Trouble, fields []string, saved bool) {
		t.Helper()
		v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.settingsOf(t, run, "")).Attempt)
		var named []string
		for _, f := range v.Fields {
			named = append(named, f.Path+" "+string(f.Code))
		}
		if v.Failed != failed || !slices.Equal(named, fields) || (v.Settings != nil) != saved {
			t.Errorf("%s: %+v, %+v", name, v, v.Settings)
		}
		if m := a.mail(t).Value; (m.Host == "old.example.org") != saved {
			t.Errorf("%s: the section is %+v", name, m)
		}
	}
	a.rule = func(f *settingsapi.Findings, m mail) error {
		if m.Port == 25 {
			f.RefuseRange("port", errcode.Range{Min: new(int64(26)), Max: new(int64(65535)), Of: errcode.RangeValue})
		}
		return nil
	}
	fails("a value this version does not take", backupapi.TroubleRefused, []string{"mail.port range"}, false)
	a.rule = func(f *settingsapi.Findings, m mail) error {
		if m.Host == "old.example.org" {
			f.Refuse("host", "mail_unknown_host")
		}
		return nil
	}
	fails("a refusal with a code of the app's own", backupapi.TroubleRefused, []string{"mail.host mail_unknown_host"}, false)
	a.rule = func(*settingsapi.Findings, mail) error { return &httpwire.Error{Code: httpwire.CodeInvalidBody} }
	fails("a refusal of no field", backupapi.TroubleRefused, nil, false)
	a.rule = func(*settingsapi.Findings, mail) error {
		return &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: "value.host", Code: errcode.FieldUnknown}}}
	}
	fails("a refusal that the rule has written itself", backupapi.TroubleRefused, []string{"mail.host unknown"}, false)
	a.rule = func(*settingsapi.Findings, mail) error { return errors.New("sonarr does not answer") }
	fails("a rule that fails", backupapi.TroubleFailed, nil, false)
	a.rule = func(*settingsapi.Findings, mail) error { panic("a mistake") }
	fails("a rule that panics", backupapi.TroubleFailed, nil, false)
	a.rule = func(*settingsapi.Findings, mail) error { return sqlitestore.ErrDamaged } // of today's file
	fails("a rule that cannot read", backupapi.TroubleFailed, nil, false)
	a.rule = func(*settingsapi.Findings, mail) error { return sqlitestore.ErrSilent } // of a share of the app's own
	fails("a rule whose share is silent", backupapi.TroubleFailed, nil, false)
	a.rule = func(*settingsapi.Findings, mail) error { return sqlitestore.ErrFull }
	fails("a disk that is full", backupapi.TroubleNoRoom, nil, false)
	a.rule = nil
	a.saving = errors.New("not an owner any more")
	fails("somebody who is no owner in the moment of the save", backupapi.TroubleFailed, nil, false)
	a.saving = nil
	if log := a.log.String(); !strings.Contains(log, "sonarr does not answer") || !strings.Contains(log, "panic_type=string") || strings.Contains(log, "a mistake") {
		t.Errorf("the log has not why, or the value of a panic: %s", log)
	}

	begun, goOn := make(chan struct{}), make(chan struct{})
	a.rule = func(*settingsapi.Findings, mail) error { close(begun); <-goOn; return errors.New("enough") }
	heard := a.heard.Load()
	first := as[backupapi.Attempt](t, http.StatusAccepted, a.settingsOf(t, run, ""))
	if <-begun; a.heard.Load() == heard {
		t.Error("no open page hears that it has begun")
	}
	if s := a.state(t); s.Running == nil || !s.Running.Equal(first.Began) {
		t.Errorf("the state while they come back: %+v", s)
	}
	for name, got := range map[string]answer{
		"the settings again": a.settingsOf(t, run, ""),
		"a backup":           a.call(t, http.MethodPost, "backups/make", ""),
		"a restore":          a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`"}`),
	} {
		if got.code != backupapi.CodeRunning {
			t.Errorf("%s beside it: %d %s", name, got.status, got.body)
		}
	}
	close(goOn)
	a.ended(t, first.Attempt)
	a.rule = nil

	a.landed = func() error { return errors.New("the mail does not start") }
	fails("saved, and not taken over", backupapi.TroubleFailed, nil, true)
	a.saveMail2(t)
	a.landed = func() error { panic("a mistake") }
	fails("saved, and a panic", backupapi.TroubleFailed, nil, true)
	a.saveMail2(t)

	db, err := a.set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	storetest.LoseTrack(t, db, storetest.Stored)
	v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.settingsOf(t, run, "")).Attempt)
	if a.again(t); v.Failed != backupapi.TroubleUnknown || v.Settings != nil || a.mail(t).Value.Host != "old.example.org" {
		t.Errorf("a save that nobody knows the end of: %+v, and then %+v", v, a.mail(t))
	}
}

// saveMail2 is saveMail with the values of today.
func (a *app) saveMail2(t *testing.T) {
	t.Helper()
	a.landed = nil
	a.saveMail(t, `{"value":{"host":"new.example.org","port":587}}`)
}

// The list reads only what a backup says of itself. What is broken deeper inside shows when
// it is read.
func TestTheSettingsOfABackupThatIsBroken(t *testing.T) {
	a, run := changedSince(t)
	files := a.runs(t)[0].Files
	p := filepath.Join(a.root, "backups", files[slices.IndexFunc(files, func(f backupapi.File) bool { return f.File == "app" })].Name)
	refused := func(name string) {
		t.Helper()
		v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.settingsOf(t, run, "")).Attempt)
		if v.Failed != backupapi.TroubleDamaged || v.Settings != nil || a.mail(t).Value.Host != "new.example.org" {
			t.Errorf("%s: %+v", name, v)
		}
	}
	whole, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	page := int(whole[16])<<8 | int(whole[17])
	for at := page; ; at += page { // the first page of which the list says nothing
		if at >= len(whole) {
			t.Fatal("the list knows of every page")
		}
		broken := slices.Clone(whole)
		copy(broken[at:at+page], slices.Repeat([]byte{0xff}, page))
		if err := os.WriteFile(p, broken, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := a.runs(t); len(r) == 1 && r[0].Refused == "" {
			break
		}
	}
	refused("a broken page")

	if err := os.WriteFile(p, whole, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", p)
	if err == nil {
		_, err = db.ExecContext(t.Context(), "create trigger more after insert on notes begin delete from notes; end")
		err = errors.Join(err, db.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
	refused("a trigger that somebody has added")
}

// After an update a saved number can be one that this version does not read. Then nobody knows
// how many somebody wanted, and none may go until a person has said it again.
func TestANumberThatCannotBeReadRemovesNoBackup(t *testing.T) {
	for name, stored := range map[string]string{
		"a word":            `json_set(body, '$.by_hand', 'nine')`,
		"less than nothing": `json_set(body, '$.by_hand', -5)`,
		"no section at all": `'[]'`,
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			section := func() settingsapi.View[backupapi.Settings] {
				return as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
			}
			save := func(byHand string, by ...string) answer {
				return a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":`+byHand+`,"by_key":3}}`, append([]string{"If-Match", `"` + section().Tag + `"`}, by...)...)
			}
			if got := save("9"); got.status != http.StatusOK {
				t.Fatalf("%d %s", got.status, got.body)
			}
			for range 8 {
				a.made(t)
			}
			a.stored(t, stored)
			if err := a.calls.Apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			a.made(t)
			if n := len(a.runs(t)); n != 9 {
				t.Errorf("%d backups are left, want all 9", n)
			}
			if got := save("7", "Authorization", "Bearer made-up", "Account-Expect", ""); got.code != httpwire.CodePersonRequired || !strings.Contains(got.body, `"path":"value`) {
				t.Errorf("a key sets it to the default: %d %s", got.status, got.body)
			}
			if got := save("2"); got.status != http.StatusOK {
				t.Errorf("a person sets it: %d %s", got.status, got.body)
			}
			a.made(t)
			if n := len(a.runs(t)); n != 10 {
				t.Errorf("within a day of a save with 2 there are %d, want all 10", n)
			}
			a.saved(t, 24*time.Hour)
			if err := a.calls.Apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			a.made(t)
			if n := len(a.runs(t)); n != 2 {
				t.Errorf("a day after a person has set it to 2 there are %d", n)
			}
		})
	}
}

// Somebody types 2 in place of 20. All stay for a day, and then the app goes by the 2 without
// a start or another save.
func TestFewerBackupsWaitADay(t *testing.T) {
	a := newApp(t)
	was := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":2,"by_key":3}}`, "If-Match", `"`+was.Tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	for range 4 {
		a.made(t)
	}
	if n := len(a.runs(t)); n != 4 {
		t.Errorf("within the day there are %d, want all 4", n)
	}
	a.saved(t, 24*time.Hour-time.Second)
	if err := a.calls.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // the day is over in the first two
	a.made(t)
	if n := len(a.runs(t)); n != 2 {
		t.Errorf("after the day there are %d, want 2", n)
	}
}

// The server was off when the day ended. The first start gives one more, and then the app
// looks once an hour whether it is over.
func TestFewerBackupsWaitOneMoreDayAfterTheFirst(t *testing.T) {
	a := newApp(t)
	was := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":2,"by_key":3}}`, "If-Match", `"`+was.Tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	for range 4 {
		a.made(t)
	}
	a.saved(t, 60*time.Hour)
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var looks atomic.Int32
	a.start(t, sqlitestore.Open, func(c *backupapi.Config) {
		opened := c.Open
		c.Open = func() *sqlitestore.Set { looks.Add(1); return opened() }
	})
	before := looks.Load()
	time.Sleep(1500 * time.Millisecond)
	if n := looks.Load() - before; before == 0 || n != 0 {
		t.Errorf("the app has looked %d times at its start and %d times within a moment, want once an hour", before, n)
	}
	a.made(t)
	if n := len(a.runs(t)); n != 5 {
		t.Errorf("within the second day there are %d, want all 5", n)
	}
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settingsapi_shorter set again_at = ?", time.Now().Add(-24*time.Hour).UnixMilli())
			return err
		})
	}
	if err = errors.Join(err, a.calls.Apply(t.Context())); err != nil {
		t.Fatal(err)
	}
	a.made(t)
	if n := len(a.runs(t)); n != 2 {
		t.Errorf("after the second day there are %d, want 2", n)
	}
}

// saved puts the last save of fewer into the past.
func (a *app) saved(t *testing.T, ago time.Duration) {
	t.Helper()
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settingsapi_shorter set saved_at = ? where section = 'backups'", time.Now().Add(-ago).UnixMilli())
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// stored puts something into the row of the section that no save of this version writes.
func (a *app) stored(t *testing.T, body string) {
	t.Helper()
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settings_sections set body = "+body+" where name = 'backups'")
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// An app that has not taken the saved numbers over, or could not, goes on all the same. Its
// backups stay.
func TestWithoutTheSavedNumbersNoBackupIsRemoved(t *testing.T) {
	a := newApp(t)
	was := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":9,"by_key":3}}`, "If-Match", `"`+was.Tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	for range 8 {
		a.made(t)
	}
	a.stored(t, `'{'`)
	a.again(t)
	a.made(t)
	if n := len(a.runs(t)); n != 9 {
		t.Errorf("%d backups are left beside a section that is no JSON, want all 9", n)
	}
	a.goesOn = true
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	away := true
	a.start(t, sqlitestore.Open, func(c *backupapi.Config) {
		opened := c.Open
		c.Open = func() *sqlitestore.Set {
			if away {
				return nil
			}
			return opened()
		}
	})
	if away = false; !errors.Is(a.applied, sqlitestore.ErrClosed) {
		t.Fatalf("Apply says %v, want that nothing is open", a.applied)
	}
	a.made(t)
	if n := len(a.runs(t)); n != 10 {
		t.Errorf("%d backups are left after an Apply that has failed, want all 10", n)
	}
}

// An agent sets the backups up. Fewer of them take a person who has just signed in, since
// the next run removes the older ones.
func TestAKeySetsTheBackups(t *testing.T) {
	a := newApp(t)
	run := string(a.made(t).Run)
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	section := func() settingsapi.View[backupapi.Settings] {
		return as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
	}
	save := func(tag, value string, by ...string) answer {
		return a.call(t, http.MethodPut, "settings/backups", `{"value":`+value+`}`, append([]string{"If-Match", `"` + tag + `"`}, by...)...)
	}
	if got := save(section().Tag, `{"hour":2,"nightly":6,"by_hand":7,"by_key":3}`, key...); got.code != httpwire.CodePersonRequired {
		t.Errorf("fewer than the defaults by a key: %d %s", got.status, got.body)
	}
	if got := save(section().Tag, `{"hour":5,"nightly":9,"by_hand":7,"by_key":4}`, key...); got.status != http.StatusOK || len(a.asked) != 0 {
		t.Fatalf("a key keeps more of them: %d %s, and the guard was asked for %v", got.status, got.body, a.asked)
	}
	if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`, key...); got.status != http.StatusNoContent || a.chosen(t) != "nas" {
		t.Errorf("a key chooses the folder: %d %s", got.status, got.body)
	}
	if got := a.call(t, http.MethodGet, "backups/folders", "", key...); got.status != http.StatusOK {
		t.Errorf("a key reads the folders: %d %s", got.status, got.body)
	}

	is := section()
	for name, value := range map[string]string{
		"fewer nightly ones":             `{"hour":5,"nightly":8,"by_hand":7,"by_key":4}`,
		"fewer by hand, and more others": `{"hour":5,"nightly":20,"by_hand":6,"by_key":20}`,
		"fewer by a key":                 `{"hour":5,"nightly":9,"by_hand":7,"by_key":3}`,
		"none by a key":                  `{"hour":5,"nightly":9,"by_hand":7,"by_key":0}`,
	} {
		if got := save(is.Tag, value, key...); got.code != httpwire.CodePersonRequired || got.reason != "keep_fewer_backups" || !strings.Contains(got.body, `"path":"value.`) || strings.Contains(got.body, "value.hour") {
			t.Errorf("%s by a key: %d %s", name, got.status, got.body)
		}
		if got := save("0123456789ABCDEFGHIJKLMNOP", value, key...); got.code != "stale_version" {
			t.Errorf("%s by a key that has not seen the last save: %d %s", name, got.status, got.body)
		}
		a.old = true
		if got := save(is.Tag, value); got.code != "auth_forbidden" {
			t.Errorf("%s by a person who has signed in long ago: %d %s", name, got.status, got.body)
		}
		a.old = false
		a.lacks = "admin"
		if got := save(is.Tag, value, key...); got.code != httpwire.CodePersonRequired {
			t.Errorf("%s by a key that may not delete a backup: %d %s", name, got.status, got.body)
		}
		if got := save(is.Tag, value); got.code != settingsapi.CodeRightMissing {
			t.Errorf("%s by a person who may not delete a backup: %d %s", name, got.status, got.body)
		}
		a.lacks = "nothing"
	}
	if now := section(); now.Value != is.Value || now.Tag != is.Tag {
		t.Errorf("after all these: %+v, want %+v", now, is)
	}
	a.old = true
	if got := save(is.Tag, `{"hour":6,"nightly":9,"by_hand":7,"by_key":4}`); got.status != http.StatusOK {
		t.Errorf("another hour by a person who has signed in long ago: %d %s", got.status, got.body)
	}
	a.old = false
	if got := save(section().Tag, `{"hour":6,"nightly":1,"by_hand":0,"by_key":0}`); got.status != http.StatusOK {
		t.Errorf("fewer by a person: %d %s", got.status, got.body)
	}
	// While none is made the old ones stay, so the first one after that removes them.
	if got := save(section().Tag, `{"hour":6,"nightly":1,"by_hand":7,"by_key":0}`, key...); got.code != httpwire.CodePersonRequired {
		t.Errorf("a kind switched on again by a key: %d %s", got.status, got.body)
	}
	if !slices.Equal(slices.Compact(a.asked), []string{"keep_fewer_backups"}) {
		t.Errorf("the guard was asked for %v", a.asked)
	}
	if got := a.call(t, http.MethodPost, "backups/move", `{"folder":""}`, key...); got.status != http.StatusNoContent || len(a.runs(t)) != 1 {
		t.Fatalf("back to the first folder: %d %s, %+v", got.status, got.body, a.runs(t))
	}
	for name, got := range map[string]answer{
		"a restore":  a.call(t, http.MethodPost, "backups/restore", `{"run":"`+run+`"}`, key...),
		"a deletion": a.call(t, http.MethodDelete, "backups/runs/"+run, "", key...),
	} {
		if got.code != httpwire.CodePersonRequired || len(a.runs(t)) != 1 || a.state(t).Change != nil {
			t.Errorf("%s by a key: %d %s", name, got.status, got.body)
		}
	}
}

// Somebody gives a key the right for the backups, and an agent does with it all that they
// could do themselves. Without that right it sets them up and removes none.
func TestAKeyWithTheRightForTheBackups(t *testing.T) {
	a := newApp(t, func(c *backupapi.Config) { c.Restore = keys })
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	byHand := func(n string, by ...string) answer {
		tag := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", "")).Tag
		return a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":`+n+`,"by_key":3}}`, append([]string{"If-Match", `"` + tag + `"`}, by...)...)
	}
	confirm := func(by ...string) answer {
		tag := as[settingsapi.Sections](t, http.StatusOK, a.call(t, http.MethodGet, "settings/sections", "")).Tag
		return a.call(t, http.MethodPost, "settings/confirm", "", append([]string{"If-Match", `"` + tag + `"`}, by...)...)
	}
	askAgain := func() {
		t.Helper()
		db, err := a.set.DB("app")
		if err == nil {
			err = db.Save(t.Context(), settingsapi.AskAgain)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	first, second := string(a.made(t).Run), string(a.made(t).Run)
	askAgain()

	a.lacks = "admin"
	for what, got := range map[string]answer{"fewer": byHand("6", key...), "none": byHand("0", key...), "a yes to what is deleted": confirm(key...)} {
		if got.code != settingsapi.CodeRightMissing || got.reason != "admin" {
			t.Errorf("%s by a key without the right: %d %s", what, got.status, got.body)
		}
	}
	for what, got := range map[string]answer{
		"a deletion": a.call(t, http.MethodDelete, "backups/runs/"+first, "", key...),
		"a restore":  a.call(t, http.MethodPost, "backups/restore", `{"run":"`+first+`"}`, key...),
	} {
		if got.code != "auth_forbidden" {
			t.Errorf("%s by a key without the right: %d %s", what, got.status, got.body)
		}
	}
	if got := byHand("8", key...); got.status != http.StatusOK || a.confirmed(t) || len(a.runs(t)) != 2 {
		t.Errorf("more by a key without the right: %d %s", got.status, got.body)
	}

	a.lacks = "nothing"
	if got := byHand("0", key...); got.status != http.StatusOK {
		t.Errorf("none by a key: %d %s", got.status, got.body)
	}
	a.lacks = "admin"
	if got := byHand("7", key...); got.code != settingsapi.CodeRightMissing || got.reason != "admin" {
		t.Errorf("a kind on again by a key without the right: %d %s", got.status, got.body)
	}
	a.lacks = "nothing"
	for _, n := range []string{"7", "6"} {
		if got := byHand(n, key...); got.status != http.StatusOK {
			t.Errorf("%s by hand by a key: %d %s", n, got.status, got.body)
		}
	}
	if got := confirm(key...); got.status != http.StatusNoContent || !a.confirmed(t) {
		t.Errorf("a yes by a key: %d %s", got.status, got.body)
	}
	if got := a.call(t, http.MethodDelete, "backups/runs/"+first, "", key...); got.status != http.StatusNoContent || len(a.runs(t)) != 1 {
		t.Errorf("a deletion by a key: %d %s", got.status, got.body)
	}
	if len(a.asked) != 0 {
		t.Errorf("the guard was asked for a person: %v", a.asked)
	}
	a.old = true
	if got := byHand("5"); got.code != "auth_forbidden" {
		t.Errorf("fewer by a person who has signed in long ago: %d %s", got.status, got.body)
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+second+`"}`, key...))
}

// Where a deletion asks for a right alone, a key with it saves, and one without it does not.
func TestAKeyDeletesWithTheRightForIt(t *testing.T) {
	a := newApp(t)
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	port := func(n string) answer {
		return a.call(t, http.MethodPut, "settings/mail", `{"value":{"host":"mail.example.org","port":`+n+`}}`, append([]string{"If-Match", `"` + a.mail(t).Tag + `"`}, key...)...)
	}
	a.lacks = "mail.delete"
	if got := port("500"); got.status != http.StatusOK {
		t.Errorf("a save that deletes nothing: %d %s", got.status, got.body)
	}
	if got := port("25"); got.code != settingsapi.CodeRightMissing || a.mail(t).Value.Port != 500 {
		t.Errorf("a deletion without the right: %d %s, %+v", got.status, got.body, a.mail(t))
	}
	a.lacks = "nothing"
	if got := port("25"); got.status != http.StatusOK || len(a.asked) != 0 {
		t.Errorf("a deletion with the right: %d %s, and the guard was asked for %v", got.status, got.body, a.asked)
	}
}

// An app whose settings only a person saves keeps them so. Each save asks for the sign-in then.
func TestTheBackupsWhereOnlyAPersonSaves(t *testing.T) {
	was := maySet
	defer func() { maySet = was }()
	maySet = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "settings", PersonOnly: true}
	a := newApp(t)
	save := func(hour string) answer {
		tag := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", "")).Tag
		return a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":`+hour+`,"nightly":7,"by_hand":7,"by_key":3}}`, "If-Match", `"`+tag+`"`)
	}
	if got := save("4"); got.status != http.StatusOK {
		t.Errorf("another hour: %d %s", got.status, got.body)
	}
	a.old = true
	if got := save("5"); got.code != "auth_forbidden" {
		t.Errorf("another hour after an old sign-in: %d %s", got.status, got.body)
	}
}

// An Importer that no set knows says so, and does not end the app.
func TestAnImporterWithoutASet(t *testing.T) {
	var i settingsapi.Importer
	if err := i.May(t.Context()); err == nil {
		t.Error("everybody may")
	}
	if _, err := i.Import(context.Background(), nil); err == nil {
		t.Error("it is done")
	}
}

// Whoever may see the backups and not change the settings learns when one is made and how
// many stay, and is told no number that nobody can read.
func TestTheStateSaysWhenAndHowMany(t *testing.T) {
	a := newApp(t)
	a.saveHour(t, "4")
	a.lacks = "settings"
	if got := a.state(t).Settings; got == nil || *got != (backupapi.Settings{Hour: 4, Nightly: 7, ByHand: 7, ByKey: 3}) {
		t.Errorf("the state says %+v", got)
	}
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":5,"nightly":7,"by_hand":7,"by_key":3}}`, "If-Match", `"x"`); got.code != "auth_forbidden" {
		t.Errorf("somebody who may only look saves: %d %s", got.status, got.body)
	}
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, `update settings_sections set body = '{"hour":99,"nightly":7,"by_hand":7,"by_key":3}' where name = 'backups'`)
			return err
		})
	}
	if err = errors.Join(err, a.calls.Apply(t.Context())); err != nil {
		t.Fatal(err)
	}
	if got := a.state(t).Settings; got != nil {
		t.Errorf("an hour that nobody can read: %+v", got)
	}
}

// The hour is one in the app's own time zone, also after somebody has changed it.
func TestTheNightIsInTheAppsTimeZone(t *testing.T) {
	paris, tokyo := time.FixedZone("Europe/Paris", 3600), time.FixedZone("Asia/Tokyo", 9*3600)
	zone := paris
	a := newApp(t, func(c *backupapi.Config) { c.Zone = func() *time.Location { return zone } })
	for _, zone = range []*time.Location{paris, tokyo} {
		if hour, in := a.calls.Night(); hour != 2 || in != zone || a.state(t).TimeZone != zone.String() {
			t.Errorf("the night is at %d in %v, and the state says %q; want 2 in %v", hour, in, a.state(t).TimeZone, zone)
		}
	}
	heard := a.heard.Load()
	if err := a.calls.Apply(t.Context()); err != nil || a.heard.Load() == heard {
		t.Errorf("no open page hears of another time zone: %v", err)
	}
	was := time.Local
	t.Cleanup(func() { time.Local = was })
	none := newApp(t)
	for name, tc := range map[string]struct {
		c    *app
		here *time.Location
		want string
	}{
		"no setting yet":               {a, paris, "Europe/Paris"},
		"an app without Zone":          {none, tokyo, "Asia/Tokyo"},
		"a container without its name": {none, time.FixedZone("Local", 0), ""},
	} {
		zone, time.Local = nil, tc.here
		if _, in := tc.c.calls.Night(); in != tc.here || tc.c.state(t).TimeZone != tc.want {
			t.Errorf("%s: %v, and the state says %q, want %q", name, in, tc.c.state(t).TimeZone, tc.want)
		}
	}
}
