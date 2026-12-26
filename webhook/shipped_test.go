package webhook

import (
	"encoding/json/v2"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestShipped_requests holds the request each template that comes along makes.
// The expected files are written from the service's own published form.
func TestShipped_requests(t *testing.T) {
	all := load(t).All()
	files, err := fs.Glob(shipped, "templates/*.json")
	if err != nil || len(all) != len(files) {
		t.Fatalf("%d templates from %d files (%v)", len(all), len(files), err)
	}
	if all[0].ID != genericID {
		t.Errorf("first template = %q, want the generic one", all[0].ID)
	}
	for i := range all {
		x := &all[i]
		t.Run(x.ID, func(t *testing.T) {
			v := values(x)
			if err := x.Check(v, Reach{}); err != nil {
				t.Fatalf("Check = %v", err)
			}
			got := written(t, x, v, nasty()) + "---\n" + written(t, x, v, over())
			name := filepath.Join("testdata", "requests", x.ID+".txt")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(name, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(name)
			if err != nil {
				t.Fatalf("%v; write it with UPDATE_GOLDEN=1 go test -run TestShipped_requests", err)
			}
			if got != string(want) {
				t.Errorf("request changed; look at it, then UPDATE_GOLDEN=1 go test -run TestShipped_requests\ngot:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestShipped_sealedStaysSealed holds which fields are sealed. One that turns
// into a plain field would show a stored key.
func TestShipped_sealedStaysSealed(t *testing.T) {
	want := map[string]string{
		"apprise": "address key", "discord": "address", "generic": "address key query headers",
		"gotify": "address key", "home-assistant": "address", "mattermost": "address", "notifiarr": "key",
		"ntfy": "address topic key", "pushover": "key user", "rocketchat": "address", "slack": "address",
		"telegram": "key",
	}
	all := load(t).All()
	if len(all) != len(want) {
		t.Errorf("%d templates come along, want the %d of this list", len(all), len(want))
	}
	for _, x := range all {
		var got []string
		for _, f := range x.Fields() {
			if f.Kind.Sealed() {
				got = append(got, f.ID)
			}
		}
		if s := strings.Join(got, " "); s != want[x.ID] {
			t.Errorf("%s: sealed fields = %q, want %q", x.ID, s, want[x.ID])
		}
	}
}

// TestShipped_openedIsTheSameRequest holds that "show everything" changes
// nothing until somebody types.
func TestShipped_openedIsTheSameRequest(t *testing.T) {
	ts := load(t)
	for _, x := range ts.All() {
		t.Run(x.ID, func(t *testing.T) {
			v := values(&x)
			y, w := x.Opened(), v
			if err := y.Check(w, Reach{}); err != nil {
				t.Fatalf("Check of the opened one = %v", err)
			}
			again, ok := ts.Get(y.ID)
			if !ok {
				t.Fatalf("Get(%q) found nothing", y.ID)
			}
			for _, m := range []Message{nasty(), over()} {
				want := written(t, &x, v, m)
				if got := written(t, &y, w, m); got != want {
					t.Errorf("opened:\n%s\nwant:\n%s", got, want)
				}
				if got := written(t, &again, w, m); got != want {
					t.Errorf("opened, stored and read again:\n%s\nwant:\n%s", got, want)
				}
			}
		})
	}
}

// TestOpened_editIsKept holds that what a person changes in an opened template
// is sent, also after its ID and values were stored and read again.
func TestOpened_editIsKept(t *testing.T) {
	ts := load(t)
	x, _ := ts.Get("discord")
	y := x.Opened()
	if got, want := len(y.Fields()), len(x.Fields())+len(partIDs); got != want {
		t.Fatalf("%d fields, want %d", got, want)
	}
	v := set(set(values(&x), partData, `{"content": "{{my.title}}!"}`), partHeaders, "X-Mine: {{app}}")
	again, ok := ts.Get(y.ID)
	if !ok || y.ID != "discord:open" {
		t.Fatalf("Get(%q) = %v", y.ID, ok)
	}
	got := written(t, &again, v, nasty())
	want := "POST https://hooks.example.com/hook/PATHSECRET?wait=true\nContent-Type: application/json\nX-Mine: knell on node\\_1\n\n" +
		`{"content":"Backup \"my\\_big\\_job\" is late!"}` + "\n"
	if got != want {
		t.Errorf("sent\n%s\nwant\n%s", got, want)
	}
	if err := x.Check(v, Reach{}); err == nil {
		t.Error("the closed template took the values of the opened one")
	}
}

// TestShipped_nobodyIsCalled holds what keeps a message from calling everybody
// in a channel, whatever the recorded requests say.
func TestShipped_nobodyIsCalled(t *testing.T) {
	for id, want := range map[string]string{
		"discord": `"allowed_mentions":{"parse":[]}`, "slack": "&lt;!channel&gt;", "mattermost": "@" + afterAt + "everyone",
		"rocketchat": "@" + afterAt + "everyone", "notifiarr": "@" + afterAt + "everyone",
	} {
		x := get(t, id)
		if got := written(t, x, values(x), nasty()); !strings.Contains(got, want) {
			t.Errorf("%s: %q is not in\n%s", id, want, got)
		}
	}
}

func TestShipped_openedKeepsNoSecretInSight(t *testing.T) {
	for _, x := range load(t).All() {
		y, w := x.Opened(), values(&x)
		for id, s := range y.Shown(w) {
			if strings.Contains(s, "secret") || strings.Contains(s, theKeyInPath) {
				t.Errorf("%s: field %s shows a secret: %q", x.ID, id, s)
			}
		}
	}
}

func TestShipped_previewCoversSecrets(t *testing.T) {
	for _, x := range load(t).All() {
		v := values(&x)
		y, w := x.Opened(), v
		for _, one := range []struct {
			t *Template
			v Values
		}{{&x, v}, {&y, w}} {
			p, err := one.t.Preview(one.v, nasty())
			if err != nil {
				t.Fatalf("%s: Preview = %v", one.t.ID, err)
			}
			all, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"KEY/1", "secret", theKeyInPath, "USER1"} {
				if strings.Contains(string(all), secret) {
					t.Errorf("%s: preview shows %q: %s", one.t.ID, secret, all)
				}
			}
			if !p.Encrypted {
				t.Errorf("%s: preview says not encrypted", one.t.ID)
			}
		}
	}
}
