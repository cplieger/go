package settingsapi_test

import (
	"context"
	"encoding/json"
	"maps"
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

// checked is what the check says of the file. Nothing of it is there afterwards.
func (a *app) checked(t *testing.T, file string) settingsapi.CheckedFile {
	t.Helper()
	all := func() string {
		return a.call(t, http.MethodGet, "export", "", "").body + a.call(t, http.MethodGet, "changes", "", "").body + a.call(t, http.MethodGet, "sections", "", "").body
	}
	was, saved := all(), len(a.saved)
	got := a.call(t, http.MethodPost, "import/check", "", file)
	if now := all(); now != was || len(a.saved) != saved {
		t.Errorf("the check has changed\n%s\nto\n%s", was, now)
	}
	var out settingsapi.CheckedFile
	if err := json.Unmarshal([]byte(got.body), &out); err != nil || got.status != http.StatusOK {
		t.Fatalf("%d %s: %v", got.status, got.body, err)
	}
	return out
}

func deletesByHours(right string) func(*settingsapi.Set) {
	return func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.Effects, r.RemoveRight = fewerHours, byHours, right
				r.Losses = func(_ context.Context, _ sqlitestore.Queryer, now scan, _ string) (settingsapi.Loss, error) {
					return settingsapi.Loss{Count: 100 - int(now.Hours)}, nil
				}
			}
		}
	}
}

// Somebody has the file of another server and wants to know what it does here before they say yes.
func TestACheckSaysWhatAFileWouldChange(t *testing.T) {
	a := newApp(t, deletesByHours("history.delete"))
	view[mail](t, a.call(t, http.MethodPut, "mail", view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag, `{"value":{"host":"mail.example.com","port":587,"user":"ada","headers":null},"secrets":{"password":"made-up"}}`))
	view[scan](t, a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":40,"report":false}}`))
	file := a.call(t, http.MethodGet, "export", "", "").body
	if out := a.checked(t, file); len(out.Changed)+len(out.After)+len(out.Tables)+len(out.Fields)+len(out.Warnings) != 0 || !slices.Equal(out.Sections, []string{"mail", "scan"}) {
		t.Errorf("the app's own file changes %+v", out)
	}
	edited := strings.NewReplacer(`"hours": 40`, `"hours": 30`, `"mail.example.com"`, `"smtp.example.com"`, `"hosts": [`, `"hosts": [{"name": "nas"}, `).Replace(file)
	out := a.checked(t, edited)
	if !maps.EqualFunc(out.Changed, map[string][]string{"mail": {"host", "secrets.password"}, "scan": {"hours"}}, slices.Equal) {
		t.Errorf("it changes %v", out.Changed)
	}
	var after struct {
		Mail mail `json:"mail"`
		Scan scan `json:"scan"`
	}
	if b, err := json.Marshal(out.After); err != nil || json.Unmarshal(b, &after) != nil || after.Scan != (scan{Hours: 30}) || after.Mail.Host != "smtp.example.com" || len(out.After) != 2 {
		t.Errorf("the values after it are %s", out.After)
	}
	if !slices.Equal(out.Tables, []settingsapi.ChangedTable{{Name: "hosts", Added: 2}}) { // the nas and the smtp
		t.Errorf("the tables: %+v", out.Tables)
	}
	if !slices.Equal(out.Warnings, []httpwire.CheckedWarning{{Code: settingsapi.CodeDeletes, Field: "scan.hours", Count: 70}}) {
		t.Errorf("it deletes %+v", out.Warnings)
	}
	if !slices.Equal(out.SecretsMissing, []string{"mail.password"}) || len(out.Fields) != 0 {
		t.Errorf("to type again: %v, refused: %v", out.SecretsMissing, out.Fields)
	}
	// It is what the file does.
	var in settingsapi.Imported
	if got := a.call(t, http.MethodPost, "import", "", edited); got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &in) != nil {
		t.Fatalf("%d %s", got.status, got.body)
	}
	if !maps.EqualFunc(in.Changed, out.Changed, slices.Equal) || !slices.Equal(in.SecretsMissing, out.SecretsMissing) || !slices.Equal(in.Sections, out.Sections) {
		t.Errorf("the check said %+v, and it was %+v", out.Imported, in)
	}
	if now := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Value; now != after.Scan {
		t.Errorf("the section is %+v, and the check said %+v", now, after.Scan)
	}
}

// A machine that the file lacks goes, since a map is taken whole.
func TestACheckNamesAnEntryThatGoes(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{Section: section}}
	})
	save := func(value string) {
		t.Helper()
		view[map[string]scan](t, a.call(t, http.MethodPut, "machines", view[map[string]scan](t, a.call(t, http.MethodGet, "machines", "", "")).Tag, `{"value":`+value+`}`))
	}
	save(`{"nas":{"hours":9,"report":false}}`)
	file := a.call(t, http.MethodGet, "export", "", "").body
	save(`{"nas":{"hours":9,"report":false},"attic":{"hours":3,"report":true}}`)
	if out := a.checked(t, file); !slices.Equal(out.Changed["machines"], []string{"[attic]"}) || !strings.HasPrefix(string(out.After["machines"]), `{"nas":{`) {
		t.Errorf("it changes %v to %s", out.Changed, out.After)
	}
}

// The check says at once what the store and what the rules of all sections have against a file.
func TestACheckSaysWhatAFileIsRefusedFor(t *testing.T) {
	a := newApp(t)
	view[mail](t, a.call(t, http.MethodPut, "mail", view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag, `{"value":{"host":"mail.example.com","port":587,"user":"","headers":null}}`))
	view[scan](t, a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":40,"report":false}}`))
	file := a.call(t, http.MethodGet, "export", "", "").body
	for name, tc := range map[string]struct {
		edit *strings.Replacer
		want map[string]errcode.Code
	}{
		"a number beyond its limit": {strings.NewReplacer(`"port": 587`, `"port": 99999`), map[string]errcode.Code{"mail.port": errcode.FieldRange}},
		"the app's own check":       {strings.NewReplacer(`"user": ""`, `"user": "root"`), map[string]errcode.Code{"mail.user": "mail_no_root"}},
		"a rule":                    {strings.NewReplacer(`"report": false`, `"report": true`, `"mail.example.com"`, `""`), map[string]errcode.Code{"scan.report": "scan_no_mail"}},
	} {
		out := a.checked(t, tc.edit.Replace(file))
		got := map[string]errcode.Code{}
		for at, f := range out.Fields {
			got[at] = f.Code
		}
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
		if in := a.call(t, http.MethodPost, "import", "", tc.edit.Replace(file)); in.status == http.StatusOK || !maps.Equal(in.fields, tc.want) {
			t.Errorf("%s: the file itself: %d %s", name, in.status, in.body)
		}
	}
	for name, body := range map[string]string{"no file of settings": "{}", "a refusal at no field": strings.Replace(file, "mail.example.com", "nowhere", 1)} {
		check, in := a.call(t, http.MethodPost, "import/check", "", body), a.call(t, http.MethodPost, "import", "", body)
		if check.status == http.StatusOK || check.code != in.code {
			t.Errorf("%s: %d %s, and the file itself: %d %s", name, check.status, check.body, in.status, in.body)
		}
	}
}

// Whoever reads the check hears what the rules warn of, as in the check of one section.
func TestACheckOfAFileWarns(t *testing.T) {
	a := newApp(t)
	view[mail](t, a.call(t, http.MethodPut, "mail", view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag, `{"value":{"host":"mail.example.com","port":587,"user":"","headers":null}}`))
	file := a.call(t, http.MethodGet, "export", "", "").body
	if out := a.checked(t, strings.Replace(file, `"port": 587`, `"port": 25`, 1)); !slices.Equal(out.Warnings, []httpwire.CheckedWarning{{Code: "mail_in_the_open", Field: "mail"}}) {
		t.Errorf("it warns of %+v", out.Warnings)
	}
}

// Somebody reads what a file would change, and a machine joins before they press the button.
func TestAFileIsRefusedWhenSomethingWasSavedSinceItsCheck(t *testing.T) {
	a := newApp(t)
	save := func(hours string) {
		t.Helper()
		view[scan](t, a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":`+hours+`,"report":false}}`))
	}
	save("40")
	file := a.call(t, http.MethodGet, "export", "", "").body
	save("30")
	tag := a.checked(t, file).Tag
	save("20")
	if got := a.call(t, http.MethodPost, "import?tag="+tag, "", file); got.code != httpwire.CodeStaleVersion {
		t.Errorf("after another save: %d %s, want stale_version", got.status, got.body)
	}
	if now := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Value.Hours; now != 20 {
		t.Errorf("%d hours, want the 20 of the last save", now)
	}
	if got := a.call(t, http.MethodPost, "import?tag="+a.checked(t, file).Tag, "", file); got.status != http.StatusOK {
		t.Errorf("after a new check: %d %s", got.status, got.body)
	}
	// A yes to one file is none to another.
	other := strings.Replace(file, `"hours": 40`, `"hours": 5`, 1)
	if got := a.call(t, http.MethodPost, "import?tag="+a.checked(t, file).Tag, "", other); got.code != httpwire.CodeStaleVersion {
		t.Errorf("another file: %d %s, want stale_version", got.status, got.body)
	}
	// Rows count too.
	tag = a.checked(t, file).Tag
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into hosts values('attic')")
		return err
	})
	if got := a.call(t, http.MethodPost, "import?tag="+tag, "", file); got.code != httpwire.CodeStaleVersion {
		t.Errorf("after a new row: %d %s, want stale_version", got.status, got.body)
	}
}

// A check shows what is stored, so it asks for the right to read each section. It asks for no
// recent sign-in, as every check.
func TestACheckAsksForTheRightToRead(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		s.Save.RecentAuth = httpwire.RecentFullSignIn
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[mail, mailSecrets]); is {
				r.ReadRight = "mail_read"
			}
		}
	})
	file := a.call(t, http.MethodGet, "export", "", "").body
	for lacks, want := range map[string]errcode.Code{"nothing": "", "read": settingsapi.CodeRightMissing, "mail_read": settingsapi.CodeRightMissing, "connections": settingsapi.CodeRightMissing} {
		a.lacks = lacks
		if got := a.call(t, http.MethodPost, "import/check", "", file); got.code != want {
			t.Errorf("without %s: %d %s", lacks, got.status, got.body)
		}
	}
	table := a.api.Table()
	for i := range table.Endpoints {
		switch ep := &table.Endpoints[i]; {
		case ep.Name == "settings.import" && ep.Access.RecentAuth != httpwire.RecentFullSignIn, ep.Name == "settings.import.check" && ep.Access.RecentAuth != 0:
			t.Errorf("%s asks for a recent sign-in: %v", ep.Name, ep.Access.RecentAuth)
		case ep.Name == "settings.import.check" && (httpwire.FindingsAt(ep) != http.StatusOK || !slices.Contains(ep.Warns, "mail_in_the_open")):
			t.Errorf("%s does not say what it warns with: %q at %d", ep.Name, ep.Warns, httpwire.FindingsAt(ep))
		}
	}
}
