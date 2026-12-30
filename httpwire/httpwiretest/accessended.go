package httpwiretest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// AccessEnded proves that an ended sign-in opens nothing, on the API the app
// builds, with its own handlers. Each case is a request that its sign-in may
// make, and end ends every sign-in of the cases. AccessEnded serves the cases,
// calls end, and asks again: for the same, for a List row's next page and for
// a Conditional row's 304. It fails t where the guard does not refuse one, or
// a row's handler ran. Call it once for each way a sign-in ends.
func AccessEnded(t testing.TB, api *httpwire.API, cases []Case, end func()) {
	t.Helper()
	if api == nil || len(cases) == 0 || end == nil {
		t.Fatal("httpwiretest: AccessEnded needs an API, cases and what ends their sign-in")
		return
	}
	c := newChecker(t, api)
	var asks []later
	for _, cs := range cases {
		ep, body, ok := c.admit(cs)
		switch {
		case !ok:
		case ep.Access.Class == httpwire.Public:
			t.Errorf("httpwiretest: AccessEnded: row %q is Public, so it asks for no sign-in", ep.Name)
		default:
			asks = append(asks, c.laterAsks(ep, cs.Request, body)...)
		}
	}
	end()
	for _, a := range asks {
		c.closed(a)
	}
}

// later is a request that follows an answer: what it asks for, and of which row.
type later struct {
	ep   *httpwire.Endpoint
	r    *http.Request
	what string
}

// laterAsks serves r, which has to pass, and answers what can follow it.
func (c *checker) laterAsks(ep *httpwire.Endpoint, r *http.Request, body []byte) []later {
	first := c.serve(ep, withBody(r, body))
	if first.Code >= http.StatusBadRequest {
		c.t.Errorf("httpwiretest: AccessEnded: row %q, %s %s answered %d %s before the sign-in ended: give a request that passes", ep.Name, r.Method, r.URL.RequestURI(), first.Code, clip(first.Body.Bytes()))
		return nil
	}
	asks := []later{{ep, withBody(r, body), "the same request"}}
	if etag, _ := entityTag(first.Result().Header); ep.Conditional && etag != "" {
		again := r.Clone(r.Context())
		again.Header.Set(headerIfNoneMatch, etag)
		asks = append(asks, later{ep, again, "a request for its 304"})
	}
	if ep.List {
		page, _ := jsonValue(first.Body.Bytes(), false)
		members, _ := page.(map[string]any)
		next, _ := members["next_cursor"].(string)
		if next == "" {
			c.t.Errorf("httpwiretest: AccessEnded: row %q, %s %s names no next page: give a smaller limit, or the store more entries", ep.Name, r.Method, r.URL.RequestURI())
			return asks
		}
		again := r.Clone(r.Context())
		q := again.URL.Query()
		q.Set("cursor", next)
		again.URL.RawQuery, again.RequestURI = q.Encode(), ""
		asks = append(asks, later{ep, again, "a request for the next page"})
	}
	return asks
}

// closed fails a's row unless the guard refuses a.
func (c *checker) closed(a later) {
	got := c.ask(a.r)
	code := answerCode(got.ResponseRecorder)
	own := c.table.AdmittedBy(a.ep) != ""
	guards := c.guard != nil && slices.Contains(c.guard.Codes(a.ep.Access), code)
	if got.Code >= http.StatusBadRequest && got.Code < http.StatusInternalServerError && (own || !got.ran && guards) {
		return
	}
	how := "without the handler"
	if got.ran {
		how = "and the handler ran"
	}
	c.t.Errorf("httpwiretest: AccessEnded: row %q: after the sign-in ended, %s answered %d %s %s, want a refusal of the guard: look the sign-in up on every request", a.ep.Name, a.what, got.Code, code, how)
}
