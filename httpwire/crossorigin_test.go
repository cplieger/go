package httpwire_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// exportWrite is a POST to the fixture's archive.export row, which answers
// 200 when its handler runs.
func exportWrite(header ...string) *http.Request {
	return request(http.MethodPost, "/api/archive", "", header...)
}

// wantAnswer checks a write's status, and on a 403 that it is
// cross_origin_refused.
func wantAnswer(t *testing.T, api http.Handler, r *http.Request, want int) {
	t.Helper()
	rec := answer(api, r)
	if rec.Code != want {
		t.Fatalf("answer %d %q, want %d", rec.Code, rec.Body.String(), want)
	}
	if want == http.StatusForbidden {
		if env := envelopeOf(t, rec); env.Code != "cross_origin_refused" {
			t.Errorf("code %s, want cross_origin_refused", env.Code)
		}
	}
}

// A write carrying the table's session cookie passes only with
// Sec-Fetch-Site: same-origin or an Origin equal to a WithOrigins entry.
func TestCookieWriteNeedsItsOrigin(t *testing.T) {
	for name, c := range map[string]struct {
		header []string
		want   int
	}{
		"the session cookie and neither fetch header": {[]string{"Cookie", "sid=s1"}, http.StatusForbidden},
		"an http Origin for an https entry":           {[]string{"Cookie", "sid=s1", "Origin", "http://example.com"}, http.StatusForbidden},
		"the session cookie in mixed case on a second Cookie line": {
			[]string{"Cookie", "theme=dark", "Cookie", "SID=s1"}, http.StatusForbidden,
		},
		"the exact Origin":            {[]string{"Cookie", "sid=s1", "Origin", "https://example.com"}, http.StatusOK},
		"Sec-Fetch-Site: same-origin": {[]string{"Cookie", "sid=s1", "Sec-Fetch-Site", "same-origin"}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			tc := newCase(t)
			tc.opts["origins"] = httpwire.WithOrigins(func() []string { return []string{"https://example.com"} })
			wantAnswer(t, tc.mustBuild(t), exportWrite(c.header...), c.want)
		})
	}
}

// A write with no table cookie passes whatever its fetch headers say.
func TestCookielessWritePasses(t *testing.T) {
	t.Run("a key header and neither fetch header", func(t *testing.T) {
		tc := newCase(t)
		acceptKey(t, tc)
		ep := row(tc.tb, "archive.export")
		ep.Access, ep.PersonActions = httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}}, nil
		wantAnswer(t, tc.mustBuild(t), exportWrite("Authorization", "Bearer k1", "Scheme", "key", "Cookie", "theme=dark"), http.StatusOK)
	})
	t.Run("an anonymous cross-site write", func(t *testing.T) {
		tc := newCase(t)
		ep := row(tc.tb, "archive.export")
		ep.Access, ep.PersonActions = httpwire.Access{Class: httpwire.Public}, nil
		wantAnswer(t, tc.mustBuild(t), exportWrite("Sec-Fetch-Site", "cross-site"), http.StatusOK)
	})
}

// A table with no cookie scheme mounts no cross-origin check, so even a
// cross-site write carrying a cookie of the same name passes.
func TestKeysOnlyTableMountsNoCrossOriginCheck(t *testing.T) {
	tc := newCase(t)
	tc.tb.Schemes = []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeBearer}}
	wantAnswer(t, tc.mustBuild(t), exportWrite("Cookie", "sid=s1", "Sec-Fetch-Site", "cross-site"), http.StatusOK)
}

// WithOrigins is asked on each request, so a changed answer applies to the
// next one.
func TestChangedOriginsApplyToTheNextRequest(t *testing.T) {
	var mu sync.Mutex
	current := "https://a.example"
	tc := newCase(t)
	tc.opts["origins"] = httpwire.WithOrigins(func() []string {
		mu.Lock()
		defer mu.Unlock()
		return []string{current}
	})
	api := tc.mustBuild(t)
	wantAnswer(t, api, exportWrite("Cookie", "sid=s1", "Origin", "https://a.example"), http.StatusOK)
	mu.Lock()
	current = "https://b.example"
	mu.Unlock()
	wantAnswer(t, api, exportWrite("Cookie", "sid=s1", "Origin", "https://a.example"), http.StatusForbidden)
	wantAnswer(t, api, exportWrite("Cookie", "sid=s1", "Origin", "https://b.example"), http.StatusOK)
}

// A write row lists cross_origin_refused only on a table whose binder mounts
// the cross-origin check, one with a SchemeAPIKeyCookie scheme, and the
// binder answers it on exactly the rows that list it.
func TestCrossOriginCodeOnlyWhereTheCheckIsMounted(t *testing.T) {
	for name, cookie := range map[string]bool{"a cookie table": true, "a cookieless table": false} {
		t.Run(name, func(t *testing.T) {
			tc := newCase(t)
			if !cookie {
				tc.tb.Schemes = []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeBearer}}
			}
			d, err := httpwire.Derive(described(tc.tb), guardCodes)
			if err != nil {
				t.Fatal(err)
			}
			listed := slices.Contains(row(d, "archive.export").Errors, "cross_origin_refused")
			if listed != cookie {
				t.Errorf("archive.export lists cross_origin_refused: %v, want %v", listed, cookie)
			}
			for _, ep := range d.Endpoints {
				if ep.Method != http.MethodGet && ep.Method != http.MethodHead && slices.Contains(ep.Errors, "cross_origin_refused") != cookie {
					t.Errorf("write row %s lists cross_origin_refused: %v, want %v", ep.Name, !cookie, cookie)
				}
			}
			want := http.StatusOK
			if listed {
				want = http.StatusForbidden
			}
			wantAnswer(t, tc.mustBuild(t), exportWrite("Cookie", "sid=s1", "Sec-Fetch-Site", "cross-site"), want)
		})
	}
}
