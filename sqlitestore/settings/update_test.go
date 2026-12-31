package settings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// Somebody exports the settings, updates the app on a new machine, and brings them in there.
func TestUpdate(t *testing.T) {
	type before struct {
		Server string `json:"server"`
	}
	type today struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	old := &settings.Section[before]{Name: "mail", Secrets: []settings.Secret{{Name: "password", For: []string{"server"}}}}
	section := &settings.Section[today]{Name: "mail", Secrets: []settings.Secret{{Name: "password", For: []string{"host"}}}}
	steps := []sqlitestore.Step{
		{SQL: "create table sites(id text primary key, url text not null, token text, loud text generated always as (upper(url)) virtual) strict; insert into sites(id, url) values('home', 'https://first')"}, // what every new file begins with
		{SQL: "alter table sites add column kind text not null default 'forgejo'; create table ports(host text primary key check(length(host) < 40), port int not null) strict; create table empty(x int) strict; insert into ports select body ->> 'server', 25 from settings_sections where name = 'mail'; update settings_sections set body = json_object('host', body ->> 'server', 'port', 25) where name = 'mail'; update sites set kind = json_extract(url, '$') where url like '{%'"},
	}
	start := func(all *settings.Settings, steps []sqlitestore.Step) *sqlitestore.DB {
		t.Helper()
		return appWith(t, all, sqlitestore.Part{Name: "app", Steps: steps, Secret: []string{"sites.token"}})
	}
	was, err := settings.New("notes", sealed.NewEphemeral(), nil, old)
	if err != nil {
		t.Fatal(err)
	}
	now, err := settings.New("notes", sealed.NewEphemeral(), nil, section)
	if err != nil {
		t.Fatal(err)
	}

	then := start(was, steps[:1])
	if err := then.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		new, err := old.Stored(ctx, tx)
		if err == nil {
			_, err = old.Set(ctx, tx, alice, settings.Input[before]{Tag: new.Tag, Value: before{"mail.example"}, Secrets: withPassword("", "", "hunter2").Secrets})
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, "update sites set url = 'https://git', token = 'sealed'")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	given := func(context.Context, *sqlitestore.Tx) ([]map[string]any, error) {
		return []map[string]any{{"any": "form"}}, nil
	}
	export := func(all *settings.Settings, db *sqlitestore.DB, tables map[string]settings.GiveRows) []byte {
		t.Helper()
		text, err := all.Export(t.Context(), db, tables)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	text := export(was, then, map[string]settings.GiveRows{"sites": nil})

	db := start(now, steps)
	in := func(text []byte) (rows []map[string]any, rep settings.Report, err error) {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			rep, err = now.Import(ctx, tx, alice, text, map[string]settings.TakeRows{"sites": func(_ context.Context, _ *sqlitestore.Tx, r []map[string]any) error { rows = r; return nil }})
			return err
		})
		return rows, rep, err
	}
	if _, _, err := in(text); !errors.Is(err, settings.ErrOtherForm) {
		t.Fatalf("Import() of the older text error = %v, want %v", err, settings.ErrOtherForm)
	}
	updated, err := now.Update(t.Context(), db, text, map[string]settings.GiveRows{"sites": nil, "ports": nil, "empty": nil})
	if err != nil {
		t.Fatal(err)
	}
	rows, rep, err := in(updated)
	if err != nil {
		t.Fatalf("Import() error = %v of\n%s", err, updated)
	}
	if len(rows) != 1 || rows[0]["id"] != "home" || rows[0]["kind"] != "forgejo" || rows[0]["url"] != "https://git" || rows[0]["token"] != nil {
		t.Errorf("the sites are %v, want home with the column of today and without its token", rows)
	}
	if !bytes.Contains(updated, []byte(`"ports"`)) || bytes.Contains(updated, []byte(`"empty"`)) {
		t.Errorf("a step has moved something into a table of today, and the text has\n%s", updated)
	}
	if len(rep.Again) != 1 || rep.Again[0] != "mail.password" {
		t.Errorf("to give again: %q, want the password", rep.Again)
	}
	if err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		s, err := section.Stored(ctx, tx)
		if want := (today{"mail.example", 25}); err == nil && s.Value != want {
			t.Errorf("the mail server is %+v, want %+v", s.Value, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// What does not fit is not left out without a word.
	strange := bytes.Replace(text, []byte(`"server": "mail.example"`), []byte(`"server": 7`), 1)
	if bytes.Equal(strange, text) {
		t.Fatalf("the text is\n%s", text)
	}
	if strange, err = now.Update(t.Context(), db, strange, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := in(strange); err == nil {
		t.Error("Import() takes a number for the name of a server")
	}
	column := bytes.Replace(text, []byte(`"url"`), []byte(`"nobody"`), 1)
	if out, err := now.Update(t.Context(), db, column, map[string]settings.GiveRows{"sites": nil}); !errors.Is(err, settings.ErrOtherForm) {
		t.Errorf("a column that there never was: Update() = %s, %v, want %v", out, err, settings.ErrOtherForm)
	}

	// One of this version stays as it is, byte for byte.
	if same, err := now.Update(t.Context(), db, updated, map[string]settings.GiveRows{"sites": nil}); err != nil || !bytes.Equal(same, updated) {
		t.Errorf("Update() of a text of today = %s, %v", same, err)
	}
	// A library that the app has given up since does not stand in the way.
	left := bytes.Replace(text, []byte(`"app": "1 `), []byte(`"lib": "2 x", "app": "1 `), 1)
	if out, err := now.Update(t.Context(), db, left, map[string]settings.GiveRows{"sites": nil, "ports": nil, "empty": nil}); err != nil || !bytes.Equal(out, updated) {
		t.Errorf("Update() of a text with a part that is gone = %s, %v, want %s", out, err, updated)
	}
	// No step reaches rows that the app gave.
	columns := text
	text = export(was, then, map[string]settings.GiveRows{"sites": given})
	updated, err = now.Update(t.Context(), db, text, map[string]settings.GiveRows{"sites": given})
	if err != nil {
		t.Fatal(err)
	}
	if rows, _, err = in(updated); err != nil || len(rows) != 1 || rows[0]["any"] != "form" {
		t.Errorf("the app takes %v, %v, want its own rows", rows, err)
	}

	newer := export(now, db, nil)
	for name, bad := range map[string]struct {
		all  *settings.Settings
		db   *sqlitestore.DB
		text []byte
		also error
	}{
		"of a newer version": {was, then, newer, sqlitestore.ErrNewer},
		"of other steps":     {now, db, bytes.Replace(text, []byte(`"app": "1 `), []byte(`"app": "1 0`), 1), sqlitestore.ErrEdited},
		"nothing for a url":  {now, db, bytes.Replace(columns, []byte(`"https://git"`), []byte("null"), 1), sqlitestore.ErrRule},
		"no JSON for a step": {now, db, bytes.Replace(columns, []byte(`"https://git"`), []byte(`"{"`), 1), sqlitestore.ErrRule},
		"a list for a url":   {now, db, bytes.Replace(columns, []byte(`"https://git"`), []byte(`["x"]`), 1), nil},
		"steps below zero":   {now, db, bytes.Replace(text, []byte(`"app": "1 `), []byte(`"app": "-1 `), 1), nil},
		"bytes for a url":    {now, db, bytes.Replace(columns, []byte(`"https://git"`), []byte(`{"base64:": "eA=="}`), 1), sqlitestore.ErrRule},
		"too long for today": {now, db, bytes.Replace(columns, []byte("mail.example"), bytes.Repeat([]byte("x"), 50), 1), sqlitestore.ErrRule},
		"of another app":     {now, db, bytes.Replace(text, []byte(`"app": "notes"`), []byte(`"app": "films"`), 1), nil},
		"no file":            {now, db, []byte("x"), nil},
		"no steps":           {now, db, regexp.MustCompile(`"steps": \{[^}]*\}`).ReplaceAll(text, []byte(`"steps": {}`)), nil},
		"an empty row":       {now, db, regexp.MustCompile(`"sites": \[[^\]]*\]`).ReplaceAll(columns, []byte(`"sites": [{}]`)), sqlitestore.ErrRule},
		"no row":             {now, db, regexp.MustCompile(`"sites": \[[^\]]*\]`).ReplaceAll(columns, []byte(`"sites": [null]`)), sqlitestore.ErrRule},
		"no number of steps": {now, db, bytes.Replace(text, []byte(`"app": "1 `), []byte(`"app": "x `), 1), nil},
	} {
		out, err := bad.all.Update(t.Context(), bad.db, bad.text, map[string]settings.GiveRows{"sites": nil})
		if !errors.Is(err, settings.ErrOtherForm) {
			t.Errorf("%s: Update() = %s, %v, want %v", name, out, err, settings.ErrOtherForm)
		}
		for _, is := range []error{sqlitestore.ErrNewer, sqlitestore.ErrEdited, sqlitestore.ErrRule} {
			if errors.Is(err, is) != (is == bad.also) {
				t.Errorf("%s: Update() error = %v, want %v and no other", name, err, bad.also)
			}
		}
	}
}

// appWith is an app with these settings and tables that has given up the part "lib".
func appWith(t *testing.T, all *settings.Settings, part sqlitestore.Part) *sqlitestore.DB {
	t.Helper()
	set, err := sqlitestore.Create(t.Context(), sqlitestore.Config{
		Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part(), part}, Gone: []string{"lib"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { set.Close(context.Background()) })
	db, err := set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestUpdate_tablesOfThen(t *testing.T) {
	type mail struct {
		Host string `json:"host"`
	}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, &settings.Section[mail]{Name: "mail"})
	if err != nil {
		t.Fatal(err)
	}
	steps := []sqlitestore.Step{
		{SQL: `create table hosts(name text primary key) strict; create table looks(name text primary key) strict; insert into hosts values('mine');
			create table tags(name text primary key) strict; insert into tags values('new');
			insert into settings_sections(name, body, tag, was, mark, who, at) values('look', json_object('dark', 1), 't', '', '', '', 0)`},
		{SQL: `create table machines(name text primary key) strict; insert into machines select name || '.local' from hosts; drop table hosts;
			create table labels(name text primary key) strict; insert into labels select name from tags; drop table tags;
			create table palette(name text) strict; insert into palette select coalesce((select body ->> 'dark' from settings_sections where name = 'look'), 'none');
			create table profiles(id text primary key, name text not null, at int not null) strict, without rowid;
			insert into profiles values(hex(randomblob(8)), 'first', unixepoch()), (hex(randomblob(8)), 'second', unixepoch()), (hex(randomblob(8)), 'third', unixepoch());
			insert into settings_sections(name, body, tag, was, mark, who, at) values('theme', json_object('dark', 1, 'id', hex(randomblob(8))), 't', '', '', '', 0)`},
	}
	then := appWith(t, all, sqlitestore.Part{Name: "app", Steps: steps[:1]})
	if err := then.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into hosts values('second'); delete from tags")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text, err := all.Export(t.Context(), then, map[string]settings.GiveRows{"hosts": nil, "tags": nil, "looks": func(context.Context, *sqlitestore.Tx) ([]map[string]any, error) {
		return []map[string]any{{"any": "form"}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := all.Update(t.Context(), appWith(t, all, sqlitestore.Part{Name: "app", Steps: steps}), text, map[string]settings.GiveRows{"machines": nil, "labels": nil, "palette": nil, "profiles": nil})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sections map[string]any              `json:"sections"`
		Tables   map[string][]map[string]any `json:"tables"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	// hosts and tags have moved on, looks is for Import to name, and palette and profiles are in every new file.
	want := map[string][]map[string]any{"machines": {{"name": "mine.local"}, {"name": "second.local"}}, "labels": nil, "looks": {{"any": "form"}}}
	if !reflect.DeepEqual(got.Tables, want) {
		t.Errorf("Update() has the tables %v, want %v", got.Tables, want)
	}
	if len(got.Sections) > 0 {
		t.Errorf("Update() has the sections %v, want none: a step makes that one in every new file", got.Sections)
	}
}
