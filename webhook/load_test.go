package webhook

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// small is a whole template file; replace changes one thing in it.
const small = `{
  "version": 1, "name": "Mine", "link": "https://example.com/",
  "fields": [
    {"id": "address", "kind": "address", "name": "Address", "needed": true},
    {"id": "pick", "kind": "choice", "name": "Pick", "value": "a", "choices": ["a", {"value": "b", "name": "B"}]}
  ],
  "levels": {"c": {"info": 1, "important": 2, "critical": 3, "over": 0}},
  "request": {"address": "{{my.address}}", "body": {"t": "{{title}}", "c": "{{level.c}}"}}
}`

func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoad_ownFiles(t *testing.T) {
	dir := folder(t, map[string]string{"mine.json": small, "discord.json": small, "readme.txt": "x"})
	ts, bad := Load(t.Context(), dir)
	if len(bad) > 0 {
		t.Fatalf("problems: %v", bad)
	}
	for _, id := range []string{"mine", "discord"} {
		if x, ok := ts.Get(id); !ok || !x.Own || x.Name != "Mine" {
			t.Errorf("Get(%s) = %+v, %v; want the folder's", id, x, ok)
		}
	}
	if x, ok := ts.Get("ntfy"); !ok || x.Own {
		t.Errorf("Get(ntfy) = own %v, %v; want the one that comes along", x.Own, ok)
	}
}

func TestLoad_noFolder(t *testing.T) {
	ts, bad := Load(t.Context(), filepath.Join(t.TempDir(), "none"))
	if len(bad) > 0 || len(ts.All()) == 0 {
		t.Errorf("Load = %d templates, %v", len(ts.All()), bad)
	}
}

func TestLoad_brokenOneDoesNotFallBack(t *testing.T) {
	ts, bad := Load(t.Context(), folder(t, map[string]string{"discord.json": "{", "mine.json": small}))
	if _, ok := ts.Get("discord"); ok {
		t.Error("a broken file let the one that comes along step in")
	}
	if _, ok := ts.Get("mine"); !ok {
		t.Error("a broken file took another one with it")
	}
	if len(bad) != 1 || bad[0].File != "discord.json" || bad[0].Reason != ProblemMalformed {
		t.Errorf("problems = %v", bad)
	}
}

func TestLoad_problems(t *testing.T) {
	for _, c := range []struct {
		name, old, with string
		want            Problem
	}{
		{"another version", `"version": 1`, `"version": 2`, Problem{Place: "/version", Reason: ProblemVersion}},
		{"no name", `"name": "Mine"`, `"name": " "`, Problem{Place: "/name", Reason: ProblemMissing}},
		{"an unknown key", `"name": "Mine"`, `"name": "Mine", "label": "x"`, Problem{Place: "/label", Reason: ProblemUnknownKey}},
		{"a key twice", `"name": "Mine"`, `"name": "Mine", "name": "x"`, Problem{Place: "/name", Reason: ProblemMalformed}},
		{"a link that is none", `https://example.com/`, `javascript:alert(1)`, Problem{Place: "/link", Reason: ProblemValue}},
		{"another markup", `"version": 1`, `"version": 1, "markup": "html"`, Problem{Place: "/markup", Reason: ProblemValue}},
		{"another kind", `"kind": "address"`, `"kind": "server"`, Problem{Place: "/fields/0/kind", Reason: ProblemValue}},
		{"an id twice", `"id": "pick"`, `"id": "address"`, Problem{Place: "/fields/1/id", Reason: ProblemValue}},
		{"a first value that is no choice", `"value": "a"`, `"value": "z"`, Problem{Place: "/fields/1/value", Reason: ProblemValue}},
		{"a level without a value", `"over": 0`, `"other": 0`, Problem{Place: "/levels/c/over", Reason: ProblemMissing}},
		{"a name nobody fills", `{{title}}`, `{{titel}}`, Problem{Place: "/request/body", Reason: ProblemUnknownName}},
		{"the address in the body", `{{title}}`, `{{my.address}}`, Problem{Place: "/request/body", Reason: ProblemUnknownName}},
		{"a fixed server without https", `"{{my.address}}"`, `"http://example.com/"`, Problem{Place: "/request/address", Reason: ProblemValue}},
		{"a name in the server", `"{{my.address}}"`, `"https://{{title}}/"`, Problem{Place: "/request/address", Reason: ProblemValue}},
		{"no body", `, "body": {"t": "{{title}}", "c": "{{level.c}}"}`, ``, Problem{Place: "/request/body", Reason: ProblemMissing}},
		{"a header a proxy sets", `"body"`, `"headers": {"Forwarded": "x"}, "body"`, Problem{Place: "/request/headers", Reason: ProblemValue}},
		{"a part's own id", `"id": "pick"`, `"id": "data"`, Problem{Place: "/fields/1/id", Reason: ProblemValue}},
		{"a header of two lines", `"body"`, `"headers": {"A": "x\ny"}, "body"`, Problem{Place: "/request/headers", Reason: ProblemValue}},
		{"a level that is no value", `"over": 0`, `"over": true`, Problem{Place: "/levels/c/over", Reason: ProblemValue}},
		{"a name in a key", `"t": "{{title}}"`, `"{{app}}": "{{title}}"`, Problem{Place: "/request/body", Reason: ProblemValue}},
		{"broken XML", `"body": {"t": "{{title}}", "c": "{{level.c}}"}`, `"format": "xml", "body": "<a>{{title}}"`, Problem{Place: "/request/body", Reason: ProblemValue}},
		{"a path that cannot be read", `"{{my.address}}"`, `"{{my.address}}/100%/x"`, Problem{Place: "/request/address", Reason: ProblemValue}},
		{"up behind the address", `"{{my.address}}"`, `"{{my.address}}/../x"`, Problem{Place: "/request/address", Reason: ProblemValue}},
		{"a list among the fields", `"kind": "address"`, `"kind": "pairs"`, Problem{Place: "/fields/0/kind", Reason: ProblemValue}},
		{"a choice twice", `{"value": "b", "name": "B"}`, `"a"`, Problem{Place: "/fields/1/choices/1", Reason: ProblemValue}},
		{"a first value nobody can use", `"needed": true`, `"value": "nowhere"`, Problem{Place: "/fields/0/value", Reason: ProblemValue}},
		{"up in the address", `"{{my.address}}"`, `"https://example.com/a/../b"`, Problem{Place: "/request/address", Reason: ProblemValue}},
		{"a limit at no place", `"body"`, `"limits": {"/x": {"bytes": 5}}, "body"`, Problem{Place: "/request/limits/~1x", Reason: ProblemValue}},
		{"a limit at a level", `"body"`, `"limits": {"/c": {"bytes": 5}}, "body"`, Problem{Place: "/request/limits/~1c", Reason: ProblemValue}},
		{"a limit in no unit", `"body"`, `"limits": {"/t": {}}, "body"`, Problem{Place: "/request/limits/~1t", Reason: ProblemValue}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(small, c.old) {
				t.Fatalf("%q is not in the file", c.old)
			}
			c.want.File = "mine.json"
			_, bad := Load(t.Context(), folder(t, map[string]string{"mine.json": strings.Replace(small, c.old, c.with, 1)}))
			if !slices.Equal(bad, []Problem{c.want}) {
				t.Errorf("problems = %+v, want %+v", bad, c.want)
			}
		})
	}
}

func TestLoad_doubtAboutTheFolder(t *testing.T) {
	many := map[string]string{}
	for i := range maxFiles + 1 {
		many["t"+strconv.Itoa(i)+".json"] = small
	}
	dangling := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("nowhere", dangling); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		dir  string
		want ProblemReason
	}{
		"too many files":    {folder(t, many), ProblemTooMany},
		"no folder":         {filepath.Join(folder(t, map[string]string{"file": ""}), "file"), ProblemUnreadable},
		"a link to nowhere": {dangling, ProblemUnreadable},
	} {
		ts, bad := Load(t.Context(), c.dir)
		if len(ts.All()) > 0 || !slices.Equal(bad, []Problem{{Reason: c.want}}) {
			t.Errorf("%s: %d templates, %+v; want none, %s", name, len(ts.All()), bad, c.want)
		}
	}
}

func TestLoad_smallForms(t *testing.T) {
	const head = `{"version": 1, "name": "N", "request": {"address": "https://example.com`
	ts, bad := Load(t.Context(), folder(t, map[string]string{
		"get.json":  head + `", "method": "GET", "query": {"m": "{{title}}"}}}`,
		"text.json": head + `/x", "format": "text", "body": "See {{link}}"}}`,
	}))
	if len(bad) > 0 {
		t.Fatalf("problems: %+v", bad)
	}
	for id, want := range map[string]string{
		"get":  "GET https://example.com?m=T\n\n\n",
		"text": "POST https://example.com/x\nContent-Type: text/plain; charset=utf-8\n\n\n",
	} {
		x, _ := ts.Get(id)
		if got := written(t, &x, nil, Message{Title: "T"}); got != want {
			t.Errorf("%s: sent %q, want %q", id, got, want)
		}
	}
}

func TestLoad_filesThatAreNone(t *testing.T) {
	dir := folder(t, map[string]string{"big.json": strings.Repeat(" ", maxFile+1), "Bad Name.json": small, "real": small})
	if err := os.Mkdir(filepath.Join(dir, "folder.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(small), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"out.json": outside, "in.json": "real"} {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	ts, bad := Load(t.Context(), dir)
	want := []Problem{
		{File: "Bad Name.json", Reason: ProblemFileName},
		{File: "big.json", Reason: ProblemTooLarge},
		{File: "folder.json", Reason: ProblemUnreadable},
		{File: "out.json", Reason: ProblemUnreadable},
	}
	if !slices.Equal(bad, want) {
		t.Errorf("problems = %+v, want %+v", bad, want)
	}
	if _, ok := ts.Get("in"); !ok {
		t.Error("a link inside the folder was not followed")
	}
}

func TestTemplates_areCopies(t *testing.T) {
	ts := load(t)
	x, _ := ts.Get("generic")
	pick := func(f []Field) *Field { return &f[2] } // the method
	fields := x.Fields()
	fields[0].Name, pick(fields).Choices[0].Name = "changed", "changed"
	again := x.Fields()
	if again[0].Name == "changed" || pick(again).Choices[0].Name == "changed" {
		t.Error("a change of one copy reached the next")
	}
}
