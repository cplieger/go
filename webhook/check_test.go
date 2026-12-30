package webhook

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
)

func codeAt(err error, path string) errcode.Code {
	bad, _ := errors.AsType[errcode.FieldErrors](err)
	for _, f := range bad {
		if f.Path == path {
			return f.Code
		}
	}
	return ""
}

func TestCheck_fields(t *testing.T) {
	const at = "https://hooks.example.com/x"
	for _, c := range []struct {
		name, template, field, value string
		want                         errcode.Code
	}{
		{"nothing where something is needed", "discord", "address", " ", errcode.FieldRequired},
		{"no address", "discord", "address", "discord", errcode.FieldMalformed},
		{"another scheme", "discord", "address", "file:///etc/passwd", errcode.FieldMalformed},
		{"a user name in the address", "discord", "address", "https://me:pw@hooks.example.com/x", errcode.FieldMalformed},
		{"up in the address", "discord", "address", at + "/../y", errcode.FieldMalformed},
		{"up in the address, with a parameter", "discord", "address", at + "/..;/y", errcode.FieldMalformed},
		{"up in the address, with a blank", "discord", "address", at + "/..%20/y", errcode.FieldMalformed},
		{"a line break hidden in the address", "discord", "address", at + "/a%0ab", errcode.FieldMalformed},
		{"a sign no name of a server has", "discord", "address", "https://a%e2%80%a8b.example/", errcode.FieldMalformed},
		{"up as a value in the path", "notifiarr", "key", "..", errcode.FieldMalformed},
		{"names without end", "discord", "content", strings.Repeat("{{text}}", maxNames+1), errcode.FieldMalformed},
		{"its own name", "discord", "title", "{{my.title}}", errcode.FieldUnknown},
		{"up in the address, escaped", "discord", "address", at + "/%2e%2e/y", errcode.FieldMalformed},
		{"a fragment", "discord", "address", at + "#y", errcode.FieldMalformed},
		{"a line break in the address", "discord", "address", at + "\nHost: x", errcode.FieldMalformed},
		{"a name in the address", "discord", "address", at + "/{{title}}", errcode.FieldMalformed},
		{"no number", "notifiarr", "channel", "12a", errcode.FieldPattern},
		{"a number that is no JSON", "notifiarr", "channel", "007", errcode.FieldPattern},
		{"a line break in a key", "notifiarr", "key", "a\nb", errcode.FieldMalformed},
		{"a name nobody fills", "discord", "title", "{{titel}}", errcode.FieldUnknown},
		{"another field's name", "discord", "title", "{{my.address}}", errcode.FieldUnknown},
		{"open braces", "discord", "content", "{{ title", errcode.FieldMalformed},
		{"too long", "discord", "content", strings.Repeat("x", maxTyped+1), errcode.FieldRange},
		{"no choice", "generic", "method", "DELETE", errcode.FieldEnum},
		{"data that is no JSON", "generic", "data", `{"a": }`, errcode.FieldMalformed},
		{"a key that stands twice", "generic", "data", `{"a": 1, "a": 2}`, errcode.FieldMalformed},
		{"a name nobody fills in the data", "generic", "data", `{"a": "{{b}}"}`, errcode.FieldUnknown},
		{"the address in the data", "generic", "data", `{"a": "{{my.address}}"}`, errcode.FieldUnknown},
		{"a header the transport sets", "generic", "headers", "Content-Length: 5", errcode.FieldPattern},
		{"a header a proxy sets", "generic", "headers", "X-Forwarded-For: 127.0.0.1", errcode.FieldPattern},
		{"a header a proxy sets, spelled for CGI", "generic", "headers", "X_Forwarded_For: 127.0.0.1", errcode.FieldPattern},
		{"a header some servers take for the path", "generic", "headers", "X-Original-URL: /admin", errcode.FieldPattern},
		{"a name in the name of a header", "generic", "headers", "{{app}}: x", errcode.FieldMalformed},
		{"a name in a key of the data", "generic", "data", `{"{{app}}": 1}`, errcode.FieldMalformed},
		{"a tab in a header", "generic", "headers", "A: b\tc", errcode.FieldMalformed},
		{"a header without a value", "generic", "headers", "Authorization", errcode.FieldMalformed},
		{"too many headers", "generic", "headers", strings.Repeat("A: b\n", maxPairs+1), errcode.FieldMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := get(t, c.template)
			err := x.Check(set(values(x), c.field, c.value), Reach{})
			got := codeAt(err, "values."+c.field)
			if c.template == "notifiarr" && got == "" {
				got = codeAt(err, "values") // its address is no field
			}
			if got != c.want {
				t.Errorf("Check = %v (%q at %s), want %q", err, got, c.field, c.want)
			}
			if strings.Contains(sprintAll(err), "passwd") {
				t.Errorf("the refusal repeats the value: %v", err)
			}
			if _, err := x.Preview(set(values(x), c.field, c.value), nasty()); err == nil {
				t.Error("Preview took what Check refuses")
			}
			m := nasty()
			if _, ok := x.build(set(values(x), c.field, c.value), &m); ok {
				t.Error("a send took what Check refuses")
			}
		})
	}
}

func TestCheck_unknownField(t *testing.T) {
	x := get(t, "discord")
	if got := codeAt(x.Check(set(values(x), "nope", "x"), Reach{}), "values"); got != errcode.FieldUnknown {
		t.Errorf("code = %q, want unknown", got)
	}
}

func TestCheck_withoutHTTPS(t *testing.T) {
	x := get(t, "gotify")
	v := set(values(x), "address", "http://gotify.lan:8080")
	if got := codeAt(x.Check(v, Reach{}), "values.address"); got != CodeNotAllowed {
		t.Errorf("not an admin: code = %q, want %q", got, CodeNotAllowed)
	}
	for _, r := range []Reach{{Home: true}, {Servers: []string{"http://gotify.lan:8080/"}}} {
		if err := x.Check(v, r); err != nil {
			t.Errorf("%+v: Check = %v, want nil", r, err)
		}
	}
	p, err := x.Preview(v, nasty())
	if err != nil || p.Encrypted || p.Host != "gotify.lan:8080" {
		t.Errorf("Preview = %+v, %v; want not encrypted at gotify.lan:8080", p, err)
	}
}

// TestCheck_agreesWithSend holds that what Check lets through is not refused
// for its address before anything is looked up.
func TestCheck_agreesWithSend(t *testing.T) {
	x := get(t, "discord")
	for _, address := range []string{"https://10.0.0.9/x", "https://localhost/x", "https://ha/x", "https://[::1]/x"} {
		if got := codeAt(x.Check(set(values(x), "address", address), Reach{}), "values.address"); got != CodeNotAllowed {
			t.Errorf("%s: code = %q, want %q", address, got, CodeNotAllowed)
		}
	}
}

// TestSize_namesOfNames holds that a small text of names cannot fill the memory.
func TestSize_namesOfNames(t *testing.T) {
	x := get(t, "discord")
	y := x.Opened()
	v := set(set(set(values(x), "content", strings.Repeat("{{text}}", maxNames)), partFormat, "text"),
		partData, strings.Repeat("{{my.content}}", maxNames))
	m := nasty()
	m.Text = strings.Repeat("x", 10_000)
	if n := testing.AllocsPerRun(1, func() { _, _ = y.build(v, &m) }); n > 50_000 {
		t.Errorf("%v allocations", n)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, ok := y.build(v, &m); ok {
		t.Error("25 million characters were taken")
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 64<<20 {
		t.Errorf("%d MB for a text of 25 million characters", used>>20)
	}
}

// TestSize_smallTextsBigWork holds that what fits a field cannot keep the app
// busy.
func TestSize_smallTextsBigWork(t *testing.T) {
	refs := strings.Repeat("{{my.content}}", maxNames)
	for name, c := range map[string]struct{ template, content, format, data string }{
		"lines without end":  {"discord", strings.Repeat("\n", maxTyped-1), "text", refs},
		"signs without end":  {"slack", strings.Repeat("&", maxTyped-1), "json", `{"text": "` + refs + `"}`},
		"a key without end":  {"discord", "x", "json", `{"` + strings.Repeat("~", 8000) + `": [""` + strings.Repeat(`,""`, 2700) + "]}"},
		"typed without end":  {"slack", strings.Repeat("a", maxTyped-1), "json", `{"text": "` + refs + `"}`},
		"levels without end": {"discord", "x", "json", strings.Repeat("[", 8000) + strings.Repeat("]", 8000)},
	} {
		t.Run(name, func(t *testing.T) {
			closed := get(t, c.template)
			x := closed.Opened()
			v := set(set(set(values(closed), "content", c.content), partFormat, c.format), partData, c.data)
			m := nasty()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			_ = x.Check(v, Reach{})
			_, _ = x.Preview(v, m)
			_, _ = x.build(v, &m)
			took := time.Since(start)
			runtime.ReadMemStats(&after)
			if used := after.TotalAlloc - before.TotalAlloc; used > 128<<20 || took > 5*time.Second {
				t.Errorf("%d MB and %v", used>>20, took)
			}
		})
	}
}

// TestCheck_headersAreJudgedAsSent holds that a header too long to send is
// refused, not left out in silence.
func TestCheck_headersAreJudgedAsSent(t *testing.T) {
	x := get(t, "generic")
	v := set(set(values(x), "key", strings.Repeat("k", maxTyped)), partHeaders, "A: "+strings.Repeat("{{my.key}}", 5))
	if err := x.Check(v, Reach{}); codeAt(err, "values.headers") != errcode.FieldMalformed {
		t.Errorf("Check = %v, want headers malformed", err)
	}
}

func TestPreview_coversTypedHeaders(t *testing.T) {
	x := get(t, "generic")
	p, err := x.Preview(set(values(x), partHeaders, "Authorization: Bearer typed-by-hand"), nasty())
	if err != nil || len(p.Headers) != 1 || p.Headers[0] != (Detail{"Authorization", covered}) {
		t.Errorf("Preview = %+v, %v; want the value covered", p.Headers, err)
	}
}

func TestCheckServer(t *testing.T) {
	for entry, fine := range map[string]bool{
		"http://ha.lan:8123/api/webhook/": true, "https://ntfy.lan": true, "http://10.0.0.9/": true,
		"ha.lan:8123": false, "": false, "http://ha.lan/?x=1": false, "http://ha.lan/a/../b": false, "http://ha.lan/a%2fb": false, "ftp://ha.lan": false,
	} {
		if err := CheckServer(entry); (err == nil) != fine {
			t.Errorf("CheckServer(%q) = %v, want fine %v", entry, err, fine)
		}
	}
}

func TestGeneric_forms(t *testing.T) {
	for _, c := range []struct{ format, data, contentType, want string }{
		{
			"xml", `<m a="{{title}}"><t>{{text}}</t></m>`, "application/xml; charset=utf-8",
			`<m a="Backup &#34;my_big_job&#34; is late"><t>Line one` + "\n" + `Line two \ @everyone &lt;!channel&gt; [x](http://evil.example) &amp; more` + "\n# *b* ~~s~~ ||p|| `c`</t></m>",
		},
		{"form", "t={{title}}\nk={{my.key}}\nt=2\nempty={{link}}", "application/x-www-form-urlencoded", "t=Backup+%22my_big_job%22+is+late&k=KEY%2F1%2Bsecret&t=2"},
		{"text", "{{title}} ({{app}})\n{{link}}\nend", "text/plain; charset=utf-8", "Backup \"my_big_job\" is late (knell on node_1)\nend"},
		{"json", `{"a": "", "b": "{{link}}", "c": [1.50, "{{link}}", null], "d": "{{level}}"}`, "application/json", `{"a":"","c":[1.50,null],"d":"critical"}`},
	} {
		t.Run(c.format, func(t *testing.T) {
			x := get(t, "generic")
			v := set(set(values(x), "format", c.format), "data", c.data)
			if err := x.Check(v, Reach{}); err != nil {
				t.Fatalf("Check = %v", err)
			}
			m := nasty()
			m.Link = ""
			req, ok := x.build(v, &m)
			if !ok {
				t.Fatal("no request")
			}
			if got := req.Header.Get("Content-Type"); got != c.contentType {
				t.Errorf("Content-Type = %q, want %q", got, c.contentType)
			}
			if got := asText(t, req); !strings.HasSuffix(got, "\n\n"+c.want+"\n") {
				t.Errorf("sent\n%s\nwant the body\n%s", got, c.want)
			}
		})
	}
	x := get(t, "generic")
	for _, broken := range []string{`<a b="1" b="2"/>`, "<a><!-- {{title}} --></a>", "<{{app}}/>", "<a>{{title}}</b>", "<a/><b/>", "{{title}}", "<a/>x", ""} {
		v := set(set(values(x), "format", "xml"), "data", broken)
		if err := x.Check(v, Reach{}); codeAt(err, "values.data") != errcode.FieldMalformed {
			t.Errorf("XML %q: Check = %v, want malformed", broken, err)
		}
	}
}

func TestGeneric_getHasNoBody(t *testing.T) {
	x := get(t, "generic")
	v := set(set(set(values(x), "method", "GET"), "query", "msg: {{title}}\nk: {{my.key}}"), "headers", "X-Title: {{text}}")
	m := nasty()
	got := written(t, x, v, m)
	want := "GET https://hooks.example.com/hook/PATHSECRET?msg=Backup+%22my_big_job%22+is+late&k=KEY%2F1%2Bsecret\n" +
		"X-Title: Line one Line two \\ @everyone <!channel> [x](http://evil.example) & more # *b* ~~s~~ ||p|| `c`\n\n\n"
	if got != want {
		t.Errorf("sent\n%s\nwant\n%s", got, want)
	}
}

func TestShown(t *testing.T) {
	x := get(t, "ntfy")
	got := x.Shown(values(x))
	if got["address"] != "hooks.example.com" || got["title"] != "{{title}}" {
		t.Errorf("Shown = %v", got)
	}
	for _, id := range []string{"key", "topic"} {
		if _, ok := got[id]; ok {
			t.Errorf("Shown holds the sealed field %s", id)
		}
	}
}
