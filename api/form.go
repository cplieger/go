package api

import (
	"errors"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Form is a small page for a person: a heading, a sentence and one button that
// sends Fields to another site. Some sites take a prepared order only that
// way, such as GitHub the description of a new app.
//
// The page runs nothing, so nothing on it can send the form elsewhere, and
// nobody can show it in a frame. With the common style sheet at
// /css/system.css it looks like the sign-in, without it plain. When such a
// call refuses, a browser gets a page that says so.
//
// Without To, Fields and Button the page only says something: the way back from
// another site for an app that has no page of its own to go to.
//
// Whoever opens the address has not agreed to anything yet, and a preview in a
// chat opens it too: change nothing before the other site sends the browser
// back.
type Form struct {
	To     string            // https address the form goes to
	Fields map[string]string // sent along
	Title  string            // the heading
	Text   string            // where the button leads, and what comes back
	Button string            // what it does, such as "Go to GitHub"
}

const formPage = `<!doctype html>
<html class="cp" lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>%[1]s</title><link rel="stylesheet" href="/css/system.css"></head>
<body><main class="cp-gate"><section class="cp-panel cp-stack"><h1>%[1]s</h1><p>%[2]s</p>%[3]s</section></main></body></html>
`

const wayBack = `<p><a class="cp-button" href="/">Back to the app</a></p>`

// formRules let the form go to any https address, not only to the one it
// names: Chrome holds a redirect after it to the same rule, and a site may
// first send the person to the login of their company.
const formRules = "default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self'; form-action https:; frame-ancestors 'none'; base-uri 'none'"

func (f Form) answer(x *exchange) error {
	if f.Title == "" || f.Text == "" {
		return errors.New("a Form needs a Title and a Text")
	}
	if f.To == "" && f.Button == "" && len(f.Fields) == 0 {
		writePage(x.w, http.StatusOK, f.Title, f.Text, "")
		return nil
	}
	to, err := url.Parse(f.To)
	if err != nil || to.Scheme != "https" || to.User != nil || to.Hostname() == "" {
		return errors.New("a Form goes to an https address")
	}
	if f.Button == "" {
		return errors.New("a Form with a To needs a Button")
	}
	var form strings.Builder
	fmt.Fprintf(&form, `<form method="post" action="%s">`, html.EscapeString(to.String()))
	for _, name := range slices.Sorted(maps.Keys(f.Fields)) {
		fmt.Fprintf(&form, `<input type="hidden" name="%s" value="%s">`, html.EscapeString(name), html.EscapeString(f.Fields[name]))
	}
	fmt.Fprintf(&form, `<button class="cp-button" data-variant="primary">%s</button></form>`, html.EscapeString(f.Button))
	writePage(x.w, http.StatusOK, f.Title, f.Text, form.String())
	return nil
}

// writePage writes title and text, and what follows as it is.
func writePage(w http.ResponseWriter, status int, title, text, follows string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", formRules)
	h.Set("Referrer-Policy", "strict-origin") // the other site learns this app's name, never the address with its secret
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, formPage, html.EscapeString(title), html.EscapeString(text), follows)
}

// asPage reports that a person waits for the answer of c in a browser.
func asPage(r *http.Request, c *Call) bool {
	return c != nil && c.kind == answerForm && strings.Contains(r.Header.Get("Accept"), "text/html")
}
