package webhook

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
)

const theKey = "KEY/1+secret"

// values are typed for the template t: something for each field it has.
func values(t *Template) Values {
	all := map[string]string{
		"address": "https://hooks.example.com/hook/" + theKeyInPath, "key": theKey, "user": "USER1",
		"channel": "735481457153277994", "topic": "home", "chat": "-1001234567890",
	}
	if t.ID == "telegram" {
		delete(all, "topic")
	}
	v := Values{}
	for id, s := range all {
		if _, ok := t.field(id); ok {
			v[id] = masked.NewSecret(s)
		}
	}
	return v
}

const theKeyInPath = "PATHSECRET"

func set(v Values, id, s string) Values {
	v[id] = masked.NewSecret(s)
	return v
}

// nasty is a message whose words try to break out of every form.
func nasty() Message {
	return Message{
		Title: `Backup "my_big_job" is late`,
		Text:  "Line one\nLine two \\ @everyone <!channel> [x](http://evil.example) & more\n# *b* ~~s~~ ||p|| `c`",
		App:   "knell on node_1", Kind: "backup_late", ID: "k7", Link: "https://app.example.com/m/7?a=1&b=2",
		Details: []Detail{{"Silent for", "2h"}, {"Seen\nby", "node_1 @here"}},
		Time:    time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), Level: Critical,
	}
}

// over is the same message when it has ended, with nothing beside its words.
func over() Message {
	m := nasty()
	m.Over, m.Link, m.Details = true, "", nil
	return m
}

func load(t *testing.T) *Templates {
	t.Helper()
	all, bad := Load(t.Context(), "")
	if len(bad) > 0 {
		t.Fatalf("problems without a folder: %v", bad)
	}
	return all
}

func get(t *testing.T, id string) *Template {
	t.Helper()
	x, ok := load(t).Get(id)
	if !ok {
		t.Fatalf("no template %q", id)
	}
	return &x
}

// written is a request as text.
func written(t *testing.T, x *Template, v Values, m Message) string {
	t.Helper()
	req, ok := x.build(v, &m)
	if !ok {
		t.Fatalf("%s: no request", x.ID)
	}
	return asText(t, req)
}

func asText(t *testing.T, req *http.Request) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(req.Method + " " + req.URL.String() + "\n")
	if err := req.Header.Write(&b); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString("\n" + string(body) + "\n")
	return strings.ReplaceAll(b.String(), "\r\n", "\n")
}

// sprintAll prints v in every way a log might.
func sprintAll(v any) string {
	return fmt.Sprintf("%v %+v %#v %s %q", v, v, v, v, v)
}
