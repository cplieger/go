package trial

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
)

func giveForm(f api.Form) api.Handler {
	return api.Do(func(context.Context, none) (api.Form, error) { return f, nil })
}

// The page holds one form to one site, and what stands in it can neither
// leave its place nor change the page's rules.
func TestForm(t *testing.T) {
	t.Parallel()
	good := api.Form{To: `https://git.example:8443/new?a=1&b="x"`, Fields: map[string]string{"b": `"><script>1</script>`, "a": "1\n2"}, Title: "<b>Title", Text: "Where & what", Button: "Go >"}
	a := small(t, nil, one("GET", "/a", giveForm(good))).do(t, "GET", "/a", "", key)
	const form = `<form method="post" action="https://git.example:8443/new?a=1&amp;b=&#34;x&#34;"><input type="hidden" name="a" value="1` + "\n" + `2"><input type="hidden" name="b" value="&#34;&gt;&lt;script&gt;1&lt;/script&gt;"><button class="cp-button" data-variant="primary">Go &gt;</button></form>`
	if a.status != 200 || !strings.Contains(a.body, form) || !strings.Contains(a.body, "<h1>&lt;b&gt;Title</h1><p>Where &amp; what</p>") {
		t.Error(a.status, a.body)
	}
	for name, value := range map[string]string{
		"Content-Type": "text/html; charset=utf-8", "Referrer-Policy": "strict-origin", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'; style-src 'self'; font-src 'self'; form-action https://git.example:8443; frame-ancestors 'none'; base-uri 'none'",
	} {
		if got := a.head.Get(name); got != value {
			t.Errorf("%s: %s, want %s", name, got, value)
		}
	}
	for _, change := range []func(*api.Form){
		func(f *api.Form) { f.To = "http://git.example/new" },
		func(f *api.Form) { f.To = "javascript:alert(1)" },
		func(f *api.Form) { f.To = "https://git.example;script-src/new" },
		func(f *api.Form) { f.To = "https://git.example,x/new" },
		func(f *api.Form) { f.To = "https://me@git.example/new" },
		func(f *api.Form) { f.To = "https:///new" },
		func(f *api.Form) { f.To = "/new" },
		func(f *api.Form) { f.Title = "" },
		func(f *api.Form) { f.Text = "" },
		func(f *api.Form) { f.Button = "" },
	} {
		bad := good
		change(&bad)
		want(t, small(t, nil, one("GET", "/a", giveForm(bad))).do(t, "GET", "/a", "", key), 500, "internal_error")
	}
	if starts(one("POST", "/a", giveForm(good))) == nil {
		t.Error("a write answers with a page")
	}
}

// A person who comes too late reads a sentence, a program its code.
func TestFormRefuses(t *testing.T) {
	t.Parallel()
	e := start(t)
	w := ask(e.api.Bare(), "GET", "/api/visit/old", "", map[string]string{"Accept": "text/html,*/*;q=0.8"})
	if body := w.Body.String(); w.Code != http.StatusNotFound || !strings.Contains(body, "<p>This link has ended. Ask for a new one.</p>") || strings.Contains(body, "<form") ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'none'") {
		t.Error(w.Code, w.Header(), body)
	}
	want(t, e.do(t, "GET", "/api/visit/old", "", "Accept: */*"), 404, "no_such_ticket")
	want(t, e.do(t, "GET", "/api/titles/900", "", full, "Accept: text/html"), 404, "no_such_title") // no page for a person
}
