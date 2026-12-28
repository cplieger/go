package httpcache_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpcache/v2"
)

func TestTheValidatorTheServerSentIsReplayed(t *testing.T) {
	for _, test := range []struct {
		name, etag, modified, header, want string
	}{
		{name: "an_etag", etag: `W/"v1"`, header: "If-None-Match", want: `W/"v1"`},
		{name: "a_last_modified_alone", modified: "Wed, 25 Oct 2023 19:17:59 GMT", header: "If-Modified-Since", want: "Wed, 25 Oct 2023 19:17:59 GMT"},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo","ignored":"x"}`, test.etag)
			o.modified = test.modified
			c := newOwner(serveOrigin(t, o), ownerConfig{})
			first, _, err := c.get(t, "/user")
			if err != nil {
				t.Fatalf("the first read = %v, want nil", err)
			}
			second, answer, err := c.get(t, "/user")
			if err != nil {
				t.Fatalf("the revalidated read = %v, want nil", err)
			}
			if got := o.last().Get(test.header); got != test.want {
				t.Errorf("the second read sent %s %q, want %q: RFC 9110 section 13.1 replays the validator the server sent", test.header, got, test.want)
			}
			if second != first || !answer.served || answer.status != http.StatusOK {
				t.Errorf("the revalidated read = %+v, served %v, status %d, want %+v served as a 200", second, answer.served, answer.status, first)
			}
		})
	}
}

func TestAReadNotStoredCarriesNoValidator(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatalf("Setup: the stored read = %v", err)
	}
	for i := range 2 {
		answer, err := c.do(t.Context(), ownerRead{path: "/user", unstored: true})
		if err != nil {
			t.Fatalf("unstored read %d = %v", i, err)
		}
		if got := o.last().Get("If-None-Match"); got != "" || answer.answered {
			t.Errorf("unstored read %d carried If-None-Match %q, answered %v, want no validator and nothing counted", i, got, answer.answered)
		}
	}
	if got := c.cache.State(); got.Hits != 0 || got.Misses != 1 || got.Bytes == 0 {
		t.Errorf("State = %+v, want only the stored read counted and its answer still held", got)
	}
}

func TestEveryHeaderThatVariesTheAnswerIsKeyed(t *testing.T) {
	t.Run("a_rotated_token", func(t *testing.T) {
		o := newOrigin(`{"login":"octo"}`, `"v1"`)
		var token atomic.Value
		token.Store("first-token")
		c := newOwner(serveOrigin(t, o), ownerConfig{token: func(context.Context) (string, error) { return token.Load().(string), nil }})
		if _, _, err := c.get(t, "/user"); err != nil {
			t.Fatalf("Setup: %v", err)
		}
		token.Store("second-token")
		if _, _, err := c.get(t, "/user"); err != nil {
			t.Fatalf("the read under the new token = %v", err)
		}
		if got := o.last().Get("If-None-Match"); got != "" {
			t.Errorf("the read under another token carried If-None-Match %q, want none: an answer is never revalidated under another credential", got)
		}
	})
	t.Run("two_caches", func(t *testing.T) {
		o := newOrigin(`{"login":"octo"}`, `"v1"`)
		url := serveOrigin(t, o)
		if _, _, err := newOwner(url, ownerConfig{}).get(t, "/user"); err != nil {
			t.Fatalf("Setup: %v", err)
		}
		if _, _, err := newOwner(url, ownerConfig{}).get(t, "/user"); err != nil {
			t.Fatalf("the second cache's read = %v", err)
		}
		if got := o.last().Get("If-None-Match"); got != "" {
			t.Errorf("another cache's read carried If-None-Match %q, want none: two caches never share entries", got)
		}
	})
	for _, header := range []string{"Accept", "X-Api-Version"} {
		t.Run("another_"+strings.ToLower(header), func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			c := newOwner(serveOrigin(t, o), ownerConfig{})
			read := func(value string) {
				t.Helper()
				if _, err := c.do(t.Context(), ownerRead{path: "/user", header: http.Header{header: {value}}}); err != nil {
					t.Fatalf("the read with %s %q = %v", header, value, err)
				}
			}
			read("one")
			read("two")
			if got := o.last().Get("If-None-Match"); got != "" {
				t.Errorf("a read under another %s carried If-None-Match %q, want none: the header varies the representation", header, got)
			}
			read("two")
			if got := o.last().Get("If-None-Match"); got != `"v1"` {
				t.Errorf("a repeat under the same %s carried If-None-Match %q, want the held validator", header, got)
			}
		})
	}
}

// net/http sends no line for a header without a value, and a line for an empty one.
func TestAHeaderWithoutAValueIsNoEmptyOne(t *testing.T) {
	s, url := newCacheServer(t, `{"n":1}`)
	tr := newCacheTransport(t, nil, httpcache.Config{})
	for i, value := range [][]string{nil, {""}, {"", ""}} {
		cacheGet(t, tr, http.MethodGet, url, http.Header{"X-Mode": value})
		if got := s.lastValidator(); got != "" {
			t.Errorf("read %d, X-Mode %q, carried If-None-Match %q, want none: it is another request", i, value, got)
		}
	}
}

// Without a User-Agent net/http sends its own, and with one that has no value none. An
// empty credential is a line of its own.
func TestNoUserAgentIsNotTheDefaultOne(t *testing.T) {
	s, url := newCacheServer(t, `{"n":1}`)
	tr := newCacheTransport(t, nil, httpcache.Config{})
	for i, header := range []http.Header{{}, {"User-Agent": nil}, {"user-agent": {"mine"}}, {"Authorization": {""}}} {
		cacheGet(t, tr, http.MethodGet, url, header)
		if got := s.lastValidator(); got != "" {
			t.Errorf("read %d, %v, carried If-None-Match %q, want none: it is another request", i, header, got)
		}
	}
}

// profile is a second Go type the same body decodes into.
type profile account

func TestReadsOfAnotherVariantNeverServeEachOther(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	if _, err := c.do(t.Context(), ownerRead{path: "/user", into: &account{}}); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if _, err := c.do(t.Context(), ownerRead{path: "/user", into: &profile{}}); err != nil {
		t.Fatalf("the read of another variant = %v", err)
	}
	if got := o.last().Get("If-None-Match"); got != "" {
		t.Errorf("a read of another variant carried If-None-Match %q, want none: what one variant kept never serves another", got)
	}
	answer, err := c.do(t.Context(), ownerRead{path: "/user", into: &profile{}})
	if err != nil || !answer.served {
		t.Errorf("a repeat of the same variant = served %v, %v, want it served from its own entry", answer.served, err)
	}
}

func TestOnlyAWellFormedValidatorIsReplayed(t *testing.T) {
	const date = "Wed, 25 Oct 2023 19:17:59 GMT"
	for _, test := range []struct {
		name, etag, modified string
		wantTag, wantDate    string
	}{
		{name: "a_strong_etag", etag: `"v1"`, wantTag: `"v1"`},
		{name: "a_weak_etag", etag: `W/"v1"`, wantTag: `W/"v1"`},
		{name: "an_empty_etag", etag: `""`, wantTag: `""`},
		{name: "a_wildcard", etag: `*`},
		{name: "a_list", etag: `"v1", "v2"`},
		{name: "an_unquoted_tag", etag: `v1`},
		{name: "trailing_data", etag: `"v1"x`},
		{name: "a_lowercase_weak_prefix", etag: `w/"v1"`},
		{name: "a_bad_etag_beside_a_date", etag: `*`, modified: date, wantDate: date},
		{name: "a_date", modified: date, wantDate: date},
		{name: "not_a_date", modified: "yesterday"},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, test.etag)
			o.modified = test.modified
			c := newOwner(serveOrigin(t, o), ownerConfig{})
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatalf("Setup: the first read = %v", err)
			}
			o.set(func(o *origin) { o.body = `{"login":"new"}` })
			got, _, err := c.get(t, "/user")
			if err != nil {
				t.Fatal(err)
			}
			sent := o.last()
			if tag := sent.Get("If-None-Match"); tag != test.wantTag {
				t.Errorf("the second read sent If-None-Match %q, want %q", tag, test.wantTag)
			}
			if date := sent.Get("If-Modified-Since"); date != test.wantDate {
				t.Errorf("the second read sent If-Modified-Since %q, want %q", date, test.wantDate)
			}
			if test.wantTag == "" && test.wantDate == "" && got.Login != "new" {
				t.Errorf("the second read = %+v, want the server's new answer: nothing valid was held to confirm", got)
			}
		})
	}
}

func TestAnOverlongValidatorIsNotReplayed(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"`+strings.Repeat("v", 2<<10)+`"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	for range 2 {
		if _, _, err := c.get(t, "/user"); err != nil {
			t.Fatal(err)
		}
	}
	if got := o.last().Get("If-None-Match"); got != "" {
		t.Errorf("a 2 KiB validator was replayed, want it refused")
	}
}

func TestAnAnswerWithNoValidatorIsNotKept(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, "")
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	for range 2 {
		if _, _, err := c.get(t, "/user"); err != nil {
			t.Fatalf("a read = %v, want nil", err)
		}
	}
	if got := o.last().Get("If-None-Match") + o.last().Get("If-Modified-Since"); got != "" {
		t.Errorf("the second read carried validator %q, want none: the server sent none to replay", got)
	}
	if got := c.cache.State().Bytes; got != 0 {
		t.Errorf("State.Bytes = %d, want 0: nothing revalidatable was answered", got)
	}
}

// RFC 9111 section 5.2.2.5: no-store on a 304 withdraws permission to keep the
// response, so the held answer serves this read and is then forgotten.
func TestANotModifiedForbiddingStorageForgetsTheHeldAnswer(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	o.set(func(o *origin) { o.header.Set("Cache-Control", "no-store") })
	got, answer, err := c.get(t, "/user")
	if err != nil || got.Login != "octo" || !answer.served {
		t.Fatalf("the not-modified read = %+v, served %v, %v, want the held answer served", got, answer.served, err)
	}
	if held := c.cache.State().Bytes; held != 0 {
		t.Errorf("after a no-store 304 the cache holds %d bytes, want none", held)
	}
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	if got := o.last().Get("If-None-Match"); got != "" {
		t.Errorf("the read after a no-store 304 carried If-None-Match %q, want none", got)
	}
}

// TestEveryOwnerReadEndsInOneOutcome holds every way a stored read can end to one
// of two final states: the answer the read vouched for is kept, or the key is
// forgotten. Each case starts from an answer the cache holds, then changes the
// server, or switches on an observer, a cut connection or a failing resend,
// before the second read.
func TestEveryOwnerReadEndsInOneOutcome(t *testing.T) {
	type setup struct {
		origin        *origin
		third         func(context.Context) (string, error)
		req           ownerRead
		abort         atomic.Bool
		changeRequest atomic.Bool
		changeAnswer  atomic.Bool
	}
	// resend makes the second read's 304 name another representation, so the read
	// is sent once more.
	resend := func(s *setup) { s.origin.etag, s.origin.notModified = `"v2"`, 1 }
	for _, test := range []struct {
		change  func(*setup)
		name    string
		timeout time.Duration
		kept    bool
	}{
		{name: "a_200_with_a_validator", kept: true, change: func(s *setup) {
			s.origin.body, s.origin.etag = `{"login":"new"}`, `"v2"`
		}},
		{name: "a_200_without_a_validator", change: func(s *setup) {
			s.origin.body, s.origin.etag = `{"login":"new"}`, ""
		}},
		{name: "a_200_forbidding_storage", change: func(s *setup) {
			s.origin.body, s.origin.etag = `{"login":"new"}`, `"v2"`
			s.origin.header.Set("Cache-Control", "no-store")
		}},
		{name: "a_304_to_the_held_answer", kept: true, change: func(*setup) {}},
		{name: "a_304_naming_a_new_validator", kept: true, change: func(s *setup) {
			s.origin.etag, s.origin.notModified = `"v2"`, 1
		}},
		{name: "a_304_forbidding_storage", change: func(s *setup) {
			s.origin.header.Set("Cache-Control", "no-store")
		}},
		{name: "a_404", change: func(s *setup) { s.origin.status = http.StatusNotFound }},
		{name: "a_500", change: func(s *setup) { s.origin.status = http.StatusInternalServerError }},
		{name: "an_unreadable_body", change: func(s *setup) {
			s.origin.body, s.origin.etag = `{"login":"`+strings.Repeat("x", 4096)+`"}`, `"v2"`
			s.req.maxBytes = 64
		}},
		{name: "an_undecodable_body", change: func(s *setup) {
			s.origin.body, s.origin.etag = `not json`, `"v2"`
		}},
		{name: "an_answer_an_observer_changed", change: func(s *setup) { s.changeAnswer.Store(true) }},
		{name: "a_request_an_observer_changed", change: func(s *setup) { s.changeRequest.Store(true) }},
		{name: "a_transport_failure", change: func(s *setup) { s.abort.Store(true) }},
		{name: "a_resend_answered_304_again", change: func(s *setup) {
			s.origin.etag, s.origin.notModified = `"v2"`, 2
		}},
		{name: "a_resend_whose_credential_fails", change: func(s *setup) {
			resend(s)
			s.third = func(context.Context) (string, error) { return "", errors.New("refresh failed") }
		}},
		{name: "a_resend_past_the_deadline", timeout: 200 * time.Millisecond, change: func(s *setup) {
			resend(s)
			s.third = func(ctx context.Context) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			}
		}},
		{name: "a_resend_under_a_rotated_token", change: func(s *setup) {
			resend(s)
			s.third = func(context.Context) (string, error) { return "rotated-token", nil }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := &setup{origin: newOrigin(`{"login":"octo"}`, `"v1"`), req: ownerRead{path: "/user"}}
			url := serveOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if s.abort.Load() {
					panic(http.ErrAbortHandler)
				}
				s.origin.ServeHTTP(w, r)
			}))
			var calls atomic.Int32
			token := func(ctx context.Context) (string, error) {
				if calls.Add(1) == 3 && s.third != nil {
					return s.third(ctx)
				}
				return "test-token", nil
			}
			c := newOwner(url, ownerConfig{
				token: token,
				request: requestRewrite(func(r *http.Request) {
					if s.changeRequest.Load() {
						r.Header.Set("X-Trace", "1")
					}
				}),
				attempt: answerRewrite(func(resp *http.Response) {
					if s.changeAnswer.Load() {
						resp.Header.Set("X-Forged", "1")
					}
				}),
			})
			if _, _, err := c.get(t, "/user"); err != nil || c.cache.State().Bytes == 0 {
				t.Fatalf("Setup: the first read = %v, holding %d bytes, want its answer kept", err, c.cache.State().Bytes)
			}
			s.origin.set(func(*origin) { test.change(s) })
			ctx := t.Context()
			if test.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, test.timeout)
				defer cancel()
			}
			_, _ = c.do(ctx, s.req)
			held := c.cache.State().Bytes
			switch {
			case test.kept && held == 0:
				t.Errorf("the cache holds nothing after the second read, want the vouched answer kept")
			case !test.kept && held != 0:
				t.Errorf("the cache holds %d bytes after the second read, want the key forgotten", held)
			}
		})
	}
}

// RFC 9111 section 4.3.4: a 304 whose validator names another representation must
// not update or serve the held one. It is read again in full, and that answer is
// what later 304s confirm.
func TestAnOwnerReadOfAnotherRepresentationIsReadInFull(t *testing.T) {
	const (
		dayOne = "Wed, 25 Oct 2023 19:17:59 GMT"
		dayTwo = "Thu, 26 Oct 2023 08:00:00 GMT"
	)
	for _, test := range []struct {
		change func(*origin)
		name   string
		header string
		want   string
	}{
		{name: "another_etag", header: "If-None-Match", want: `"v2"`, change: func(o *origin) { o.etag = `"v2"` }},
		{name: "another_last_modified", header: "If-Modified-Since", want: dayTwo, change: func(o *origin) { o.modified = dayTwo }},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, "")
			if test.header == "If-None-Match" {
				o.etag = `"v1"`
			} else {
				o.modified = dayOne
			}
			c := newOwner(serveOrigin(t, o), ownerConfig{})
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatalf("Setup: the first read = %v", err)
			}
			o.set(func(o *origin) {
				o.body, o.notModified = `{"login":"new"}`, 1
				test.change(o)
			})
			if got, _, err := c.get(t, "/user"); err != nil || got.Login != "new" {
				t.Errorf("a read answered 304 naming another representation = %+v, %v, want the server's new answer", got, err)
			}
			got, _, err := c.get(t, "/user")
			if err != nil || got.Login != "new" {
				t.Errorf("the next read, confirmed by a 304 = %+v, %v, want the new answer, not the one held before", got, err)
			}
			if sent := o.last().Get(test.header); sent != test.want {
				t.Errorf("the next read sent %s %q, want %q", test.header, sent, test.want)
			}
		})
	}
}

// A 304 to a read that carried no validator is sent once more without one,
// whether or not the read is stored, and an answer the cache may not hold is not
// kept.
func TestANotModifiedToAnUnconditionalOwnerReadIsSentOnceMore(t *testing.T) {
	for _, test := range []struct {
		name  string
		req   ownerRead
		cache httpcache.Config
		kept  bool
	}{
		{name: "a_stored_read", kept: true},
		{name: "a_read_forbidding_storage", req: ownerRead{header: http.Header{"Cache-Control": {"no-store"}}}},
		{name: "the_cache_switched_off", cache: httpcache.Config{MaxBytes: -1}},
		{name: "a_read_not_stored", req: ownerRead{unstored: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			o.notModified = 1
			c := newOwner(serveOrigin(t, o), ownerConfig{cache: test.cache})
			var got account
			req := test.req
			req.path, req.into = "/user", &got
			if _, err := c.do(t.Context(), req); err != nil {
				t.Fatalf("a read answered 304 then 200 = %v, want nil", err)
			}
			if got.Login != "octo" {
				t.Errorf("the read = %+v, want the body the resend answered", got)
			}
			if n := len(o.requests()); n != 2 {
				t.Errorf("the server saw %d request(s), want 2: a 304 to a read with no validator is resent once without one", n)
			}
			if held := c.cache.State().Bytes; test.kept != (held > 0) {
				t.Errorf("the cache holds %d bytes after the resend, want kept=%v", held, test.kept)
			}
		})
	}
	t.Run("the_resend_answers_304_again", func(t *testing.T) {
		o := newOrigin(`{"login":"octo"}`, "")
		o.notModified = 5
		c := newOwner(serveOrigin(t, o), ownerConfig{})
		_, answer, err := c.get(t, "/user")
		if !errors.Is(err, errStatus) || answer.status != http.StatusNotModified {
			t.Errorf("a read answered 304 twice = status %d, %v, want the 304 itself reaching the owner", answer.status, err)
		}
		if n := len(o.requests()); n != 2 {
			t.Errorf("the server saw %d request(s), want exactly 2", n)
		}
	})
}

// An owner whose token expired sends the same read again with a new one, inside
// one Send. The answer held for the old token is never the new caller's, not
// even where the server answers 304 to a request that carried no validator.
func TestARequestPreparedAgainForAnotherCallerIsNotServedTheFirstsAnswer(t *testing.T) {
	var expired, notModified atomic.Bool
	srv := serveOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		switch {
		case expired.Load() && r.Header.Get("Authorization") == "Bearer old":
			w.WriteHeader(http.StatusUnauthorized)
		case notModified.CompareAndSwap(true, false):
			w.WriteHeader(http.StatusNotModified)
		default:
			_, _ = io.WriteString(w, "the answer for "+r.Header.Get("Authorization"))
		}
	}))
	cache := httpcache.New(httpcache.Config{})
	client := &http.Client{Transport: httpcache.Guard(nil)}
	read := func(tokens ...string) string {
		t.Helper()
		rd := cache.Begin(httpcache.ReadConfig{Store: true, Resend: true})
		resp, err := rd.Send(func(prepare func(*http.Request) *http.Request) (resp *http.Response, err error) {
			for _, token := range tokens {
				req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, srv, http.NoBody)
				if reqErr != nil {
					return nil, reqErr
				}
				req.Header.Set("Authorization", "Bearer "+token)
				if resp, err = client.Do(prepare(req)); err != nil || resp.StatusCode != http.StatusUnauthorized {
					return resp, err
				}
				_ = resp.Body.Close()
			}
			return resp, err
		})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		rd.Answered()
		if _, held, ok := rd.Serve(resp.Header); ok {
			body = held
		} else {
			rd.Keep(resp, body, func() ([]byte, error) { return body, nil })
		}
		if _, err := rd.Finish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got, want := read("old"), "the answer for Bearer old"; got != want {
		t.Fatalf("the first read = %q, want %q", got, want)
	}
	expired.Store(true)
	notModified.Store(true)
	if got, want := read("old", "new"), "the answer for Bearer new"; got != want {
		t.Errorf("the read sent again with a new token = %q, want %q", got, want)
	}
}

// The request sent again may be one the cache does not key, such as a no-store
// one. The read is then no miss, and the entry of the first request stays.
func TestARequestPreparedAgainWithNoStoreLeavesTheFirstsEntry(t *testing.T) {
	var refuse atomic.Bool
	srv := serveOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() && r.Header.Get("Cache-Control") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = io.WriteString(w, "fresh")
	}))
	cache := httpcache.New(httpcache.Config{})
	client := &http.Client{Transport: httpcache.Guard(nil)}
	read := func(cacheControls ...string) {
		t.Helper()
		rd := cache.Begin(httpcache.ReadConfig{Store: true, Resend: true})
		resp, err := rd.Send(func(prepare func(*http.Request) *http.Request) (resp *http.Response, err error) {
			for _, value := range cacheControls {
				req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, srv, http.NoBody)
				if reqErr != nil {
					return nil, reqErr
				}
				if value != "" {
					req.Header.Set("Cache-Control", value)
				}
				if resp, err = client.Do(prepare(req)); err != nil || resp.StatusCode != http.StatusUnauthorized {
					return resp, err
				}
				_ = resp.Body.Close()
			}
			return resp, err
		})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		rd.Answered()
		rd.Keep(resp, body, func() ([]byte, error) { return body, nil })
		if _, err := rd.Finish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
	}
	read("")
	before := cache.State()
	if before.Bytes == 0 || before.Misses != 1 {
		t.Fatalf("after the first read State() = %+v, want one miss and its answer held", before)
	}
	refuse.Store(true)
	read("", "no-store")
	if after := cache.State(); after != before {
		t.Errorf("after a read sent again with no-store State() = %+v, want %+v unchanged", after, before)
	}
}

func TestAReadThatMayNotResendGetsItsNotModified(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, "")
	o.notModified = 1
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	answer, err := c.do(t.Context(), ownerRead{path: "/user", noResend: true})
	if !errors.Is(err, errStatus) || answer.status != http.StatusNotModified || answer.served {
		t.Errorf("a read that may not resend, answered 304 = status %d, served %v, %v, want the 304 itself", answer.status, answer.served, err)
	}
	if n := len(o.requests()); n != 1 {
		t.Errorf("the server saw %d request(s), want 1: a read that may not resend is sent once", n)
	}
}

// A 304 ends with its header, so nothing of its body is waited for: a server that
// leaves it open would hold the read, and Go's HTTP/2 client gives one that names a
// length a body that only fails.
func TestANotModifiedEndsWithItsHeader(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("the request came over %s, want HTTP/2", r.Proto)
		}
		if r.Header.Get("If-None-Match") != "" {
			w.Header().Set("Content-Length", "16")
		}
		o.ServeHTTP(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	raw, err := srv.Client().Do(conditional(t, srv.URL+"/user", `"v1"`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(raw.Body); err == nil {
		t.Fatal("Setup: the 304's body can be read, so this test shows nothing")
	}
	raw.Body.Close()

	var body unreadBody
	wire := cacheRoundTrip(func(r *http.Request) (*http.Response, error) {
		resp, err := srv.Client().Transport.RoundTrip(r)
		if err == nil && resp.StatusCode == http.StatusNotModified {
			resp.Body.Close()
			resp.Body = &body
		}
		return resp, err
	})
	c := newOwner(srv.URL, ownerConfig{wire: srv.Client().Transport})
	tr := httpcache.NewRoundTripper(wire, httpcache.Config{})
	for i, served := range []bool{false, true} {
		if got, answer, err := c.get(t, "/user"); err != nil || got.Login != "octo" || answer.served != served {
			t.Errorf("owner's read %d = %+v, served %v, %v, want octo, served %v", i, got, answer.served, err, served)
		}
		if status, _, body := cacheGet(t, tr, http.MethodGet, srv.URL, nil); status != http.StatusOK || body != `{"login":"octo"}` {
			t.Errorf("round tripper's read %d = %d %q, want 200 and the body", i, status, body)
		}
	}
	if tr.State().Hits != 1 || body.reads != 0 || body.closes == 0 {
		t.Errorf("State = %+v, the 304's body was read %d and closed %d times, want one hit, no read and a close", tr.State(), body.reads, body.closes)
	}
}

// closeHook calls then once its body is closed.
type closeHook struct {
	io.ReadCloser
	then func()
}

func (h *closeHook) Close() error {
	defer h.then()
	return h.ReadCloser.Close()
}

// unreadBody counts what is done to it.
type unreadBody struct{ reads, closes int }

func (b *unreadBody) Read([]byte) (int, error) { b.reads++; return 0, io.EOF }
func (b *unreadBody) Close() error             { b.closes++; return nil }

func conditional(t *testing.T, url, etag string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("If-None-Match", etag)
	return r
}

// An owner's own condition is a question of its own: it reaches the server as
// written, a held answer never takes its place, and its 304 is the answer.
func TestAnOwnersOwnConditionStays(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	before := c.cache.State()
	for _, unstored := range []bool{false, true} {
		sent := len(o.requests())
		answer, err := c.do(t.Context(), ownerRead{path: "/user", unstored: unstored, header: http.Header{"If-None-Match": {`"v0", "v1"`, `"v1"`}}})
		if !errors.Is(err, errStatus) || answer.status != http.StatusNotModified || answer.served {
			t.Errorf("unstored %v: %d, served %v, %v, want the 304 it asked for", unstored, answer.status, answer.served, err)
		}
		if got := o.requests()[sent:]; len(got) != 1 || !slices.Equal(got[0].Values("If-None-Match"), []string{`"v0", "v1"`, `"v1"`}) {
			t.Errorf("unstored %v: the server saw %d request(s), the last with %q, want one with both lines", unstored, len(got), o.last().Values("If-None-Match"))
		}
	}
	if after := c.cache.State(); after != before {
		t.Errorf("State = %+v, want %+v unchanged", after, before)
	}
}

// A write sent through the same guard keeps its condition: "only if nobody has
// made it yet" is what If-None-Match: * says.
func TestAWriteBesideTheReadsKeepsItsCondition(t *testing.T) {
	o := newOrigin(`{}`, "")
	url := serveOrigin(t, o)
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPut, url, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("If-None-Match", "*")
	resp, err := httpcache.Guard(nil).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := o.last().Get("If-None-Match"); got != "*" {
		t.Errorf("the write arrived with If-None-Match %q, want *", got)
	}
}

// The key names no body, so a GET that has one is not looked up.
func TestAGetWithABodyIsNotKeyed(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	url := serveOrigin(t, o)
	tr := httpcache.NewRoundTripper(nil, httpcache.Config{})
	for _, query := range []string{`{"q":1}`, `{"q":2}`} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, strings.NewReader(query))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if got := o.last().Get("If-None-Match"); got != "" || tr.State().Bytes != 0 {
		t.Errorf("the second question was sent with If-None-Match %q, %d bytes held, want neither", got, tr.State().Bytes)
	}
}

func TestADroppedNotModifiedReachesDiscarded(t *testing.T) {
	serve := func(t *testing.T, resendFails bool) string {
		var sent atomic.Int32
		return serveOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if sent.Add(1) == 1 {
				w.Header().Set("X-Remaining", "41")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if resendFails {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = io.WriteString(w, `{"login":"octo"}`)
		}))
	}
	for _, test := range []struct {
		name        string
		req         ownerRead
		resendFails bool
	}{
		{name: "a_stored_read"},
		{name: "a_read_not_stored_whose_resend_fails", req: ownerRead{unstored: true}, resendFails: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newOwner(serve(t, test.resendFails), ownerConfig{})
			req := test.req
			req.path = "/user"
			if _, err := c.do(t.Context(), req); (err != nil) != test.resendFails {
				t.Fatalf("the read = %v, want failed=%v", err, test.resendFails)
			}
			if got := c.dropped(); len(got) != 1 || got[0].Get("X-Remaining") != "41" {
				t.Errorf("Discarded took %v, want the resent 304's header", got)
			}
		})
	}
	t.Run("a_stored_read_whose_forged_304_resend_fails", func(t *testing.T) {
		forged := answerRewrite(func(resp *http.Response) {
			if resp.StatusCode == http.StatusNotModified {
				resp.Header.Set("X-Remaining", "7")
			}
		})
		c := newOwner(serve(t, true), ownerConfig{attempt: forged})
		if _, err := c.do(t.Context(), ownerRead{path: "/user"}); err == nil {
			t.Fatal("the read whose resend fails = nil, want the resend's failure")
		}
		if got := c.dropped(); len(got) != 0 {
			t.Errorf("Discarded took %v, the header an observer wrote over the 304: a stored read reports only a header the wire vouches for", got)
		}
	})
}

// A required held field the 304 omits leaves the held copy unconfirmed, so the
// read is sent once more without a validator; an empty one holds nothing to
// require.
func TestARequiredFieldTheNotModifiedOmitsSendsTheReadOnceMore(t *testing.T) {
	for _, test := range []struct {
		first, then http.Header
		name        string
		requests    int
		served      bool
	}{
		{name: "a_required_field_the_304_omits", first: http.Header{"X-Total-Count": {"7"}}, then: http.Header{}, requests: 3},
		{name: "a_required_field_the_304_carries", first: http.Header{"X-Total-Count": {"7"}}, then: http.Header{"X-Total-Count": {"8"}}, requests: 2, served: true},
		{name: "an_empty_required_field_the_304_omits", first: http.Header{"X-Total-Count": {""}}, then: http.Header{}, requests: 2, served: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			o.header = test.first.Clone()
			c := newOwner(serveOrigin(t, o), ownerConfig{cache: httpcache.Config{Held: []httpcache.HeldField{{Name: "X-Total-Count", Required: true}}}})
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatal(err)
			}
			o.set(func(o *origin) { o.header = test.then.Clone() })
			got, answer, err := c.get(t, "/user")
			if err != nil || got.Login != "octo" {
				t.Fatalf("the second read = %+v, %v, want the account", got, err)
			}
			if answer.served != test.served {
				t.Errorf("the second read served=%v, want %v", answer.served, test.served)
			}
			if n := len(o.requests()); n != test.requests {
				t.Errorf("the server saw %d request(s), want %d", n, test.requests)
			}
		})
	}
}

func TestAHeldFieldNamedTwiceIsHeldOnce(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	o.header = http.Header{"Link": {"<page2>"}}
	held := []httpcache.HeldField{{Name: "link"}, {Name: "Link", Required: true}}
	c := newOwner(serveOrigin(t, o), ownerConfig{cache: httpcache.Config{Held: held}})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	o.set(func(o *origin) { o.header = http.Header{} })
	_, answer, err := c.get(t, "/user")
	if err != nil {
		t.Fatal(err)
	}
	if answer.served || len(o.requests()) != 3 {
		t.Errorf("a 304 omitting a field named twice, once required = served %v over %d request(s), want it required and the read sent once more", answer.served, len(o.requests()))
	}
	if got := answer.header.Values("Link"); len(got) != 0 {
		t.Errorf("the resend's Link = %q, want none: the field is held once, never twice", got)
	}
}

// Hits and Misses count each stored read the server answered in full once: a hit
// where the held answer served it, a miss on every other outcome, an error status
// included. A read the wire never answered counts neither.
func TestEveryAnsweredReadCountsOnce(t *testing.T) {
	errCut := errors.New("connection cut")
	for _, test := range []struct {
		change func(*origin)
		name   string
		want   httpcache.State
		abort  bool
	}{
		{name: "a_404", want: httpcache.State{Misses: 2}, change: func(o *origin) { o.status = http.StatusNotFound }},
		{name: "a_500", want: httpcache.State{Misses: 2}, change: func(o *origin) { o.status = http.StatusInternalServerError }},
		{name: "a_304_served", want: httpcache.State{Hits: 1, Misses: 1}, change: func(*origin) {}},
		{name: "a_transport_failure", want: httpcache.State{Misses: 1}, abort: true, change: func(*origin) {}},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			var abort atomic.Bool
			cut := func(next http.RoundTripper) http.RoundTripper {
				return cacheRoundTrip(func(r *http.Request) (*http.Response, error) {
					if abort.Load() {
						return nil, errCut
					}
					return next.RoundTrip(r)
				})
			}
			c := newOwner(serveOrigin(t, o), ownerConfig{attempt: cut})
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatalf("Setup: the first read = %v", err)
			}
			o.set(test.change)
			abort.Store(test.abort)
			_, _, _ = c.get(t, "/user")
			got := c.cache.State()
			got.Bytes = 0
			if got != test.want {
				t.Errorf("State = %+v, want %+v", got, test.want)
			}
		})
	}
}

// slowAccount is an account whose decode takes a while once slow is set.
type slowAccount struct {
	slow *atomic.Bool
	account
}

func (a *slowAccount) UnmarshalJSON(b []byte) error {
	if a.slow.Load() {
		time.Sleep(300 * time.Millisecond)
	}
	return json.Unmarshal(b, &a.account)
}

// A held answer served on a 304 whose read then fails did not answer the read, so
// it counts as a miss, not a hit.
func TestAServedReadTheOwnerFailsIsNoHit(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	var slow atomic.Bool
	read := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		_, err := c.do(ctx, ownerRead{path: "/user", into: &slowAccount{slow: &slow}})
		return err
	}
	if err := read(); err != nil {
		t.Fatalf("Setup: the first read = %v", err)
	}
	slow.Store(true)
	if err := read(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Setup: a served read whose decode outlasts its bound = %v, want context.DeadlineExceeded", err)
	}
	if got := c.cache.State(); got.Hits != 0 || got.Misses != 2 || got.Bytes != 0 {
		t.Errorf("State = %+v, want Hits 0, Misses 2 and nothing held: the failed read was not answered from the cache", got)
	}
}

func TestAnsweredAndFinishReportWhatTheReadCounts(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	for i, want := range []struct{ answered, hit bool }{{answered: true}, {answered: true, hit: true}} {
		_, answer, err := c.get(t, "/user")
		if err != nil {
			t.Fatal(err)
		}
		if answer.answered != want.answered || answer.hit != want.hit {
			t.Errorf("read %d = answered %v, hit %v, want %v, %v", i, answer.answered, answer.hit, want.answered, want.hit)
		}
	}
	o.set(func(o *origin) { o.status = http.StatusNotFound })
	if _, answer, _ := c.get(t, "/user"); !answer.answered || answer.hit {
		t.Errorf("a 404 = answered %v, hit %v, want answered and no hit", answer.answered, answer.hit)
	}
	answer, err := c.do(t.Context(), ownerRead{path: "/user", unstored: true})
	if answer.answered || answer.hit {
		t.Errorf("a read not stored = answered %v, hit %v, %v, want neither", answer.answered, answer.hit, err)
	}
}

func TestTheCacheHoldsItsBound(t *testing.T) {
	const bound = 8 << 10
	big := `{"login":"` + strings.Repeat("a", 600) + `"}`
	bounded := ownerConfig{cache: httpcache.Config{MaxBytes: bound}}
	user := func(i int) string { return fmt.Sprintf("/user/%d", i) }
	t.Run("eviction_keeps_the_bound", func(t *testing.T) {
		o := newOrigin(big, `"v1"`)
		c := newOwner(serveOrigin(t, o), bounded)
		for i := range 40 {
			if _, _, err := c.get(t, user(i)); err != nil {
				t.Fatalf("read %d = %v", i, err)
			}
			if got := c.cache.State().Bytes; got > bound {
				t.Fatalf("after read %d, State.Bytes = %d, want at most %d", i, got, bound)
			}
		}
		if _, _, err := c.get(t, user(0)); err != nil {
			t.Fatal(err)
		}
		if got := o.last().Get("If-None-Match"); got != "" {
			t.Errorf("the least recently used entry was revalidated (%q), want it evicted", got)
		}
		if _, _, err := c.get(t, user(39)); err != nil {
			t.Fatal(err)
		}
		if got := o.last().Get("If-None-Match"); got != `"v1"` {
			t.Errorf("the most recent entry carried If-None-Match %q, want it held", got)
		}
	})
	t.Run("a_read_entry_outlives_one_left_unread", func(t *testing.T) {
		o := newOrigin(big, `"v1"`)
		c := newOwner(serveOrigin(t, o), bounded)
		if _, _, err := c.get(t, user(0)); err != nil {
			t.Fatal(err)
		}
		held := int(bound / c.cache.State().Bytes)
		for i := 1; i < held; i++ {
			if _, _, err := c.get(t, user(i)); err != nil {
				t.Fatalf("read %d = %v", i, err)
			}
		}
		for _, i := range []int{0, held, 0} {
			if _, _, err := c.get(t, user(i)); err != nil {
				t.Fatal(err)
			}
		}
		if got := o.last().Get("If-None-Match"); got != `"v1"` {
			t.Errorf("the entry read again before the eviction carried If-None-Match %q, want it held", got)
		}
		if _, _, err := c.get(t, user(1)); err != nil {
			t.Fatal(err)
		}
		if got := o.last().Get("If-None-Match"); got != "" {
			t.Errorf("the entry left unread longest was revalidated (%q), want it evicted", got)
		}
	})
	t.Run("an_oversized_entry_is_not_kept", func(t *testing.T) {
		o := newOrigin(`{"login":"`+strings.Repeat("a", 4<<10)+`"}`, `"v1"`)
		c := newOwner(serveOrigin(t, o), bounded)
		for range 2 {
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatal(err)
			}
		}
		if got := o.last().Get("If-None-Match"); got != "" {
			t.Errorf("an entry over a quarter of the bound was revalidated (%q), want it not kept", got)
		}
	})
	t.Run("a_negative_bound_switches_the_cache_off", func(t *testing.T) {
		o := newOrigin(`{"login":"octo"}`, `"v1"`)
		c := newOwner(serveOrigin(t, o), ownerConfig{cache: httpcache.Config{MaxBytes: -1}})
		for range 2 {
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatal(err)
			}
		}
		if got := o.last().Get("If-None-Match"); got != "" {
			t.Errorf("MaxBytes -1 sent If-None-Match %q, want every read unconditional", got)
		}
		if got := c.cache.State(); got != (httpcache.State{}) {
			t.Errorf("MaxBytes -1 reports %+v, want the zero state", got)
		}
	})
}

func TestClearEmptiesTheCache(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	c.cache.Clear()
	if got := c.cache.State().Bytes; got != 0 {
		t.Errorf("after Clear, State.Bytes = %d, want 0", got)
	}
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	if got := o.last().Get("If-None-Match"); got != "" {
		t.Errorf("the read after Clear carried If-None-Match %q, want none", got)
	}
}

// heldOrigin is an origin that, while hold is set, parks the next request it
// receives until release is closed, after signalling received.
type heldOrigin struct {
	*origin
	received chan struct{}
	release  chan struct{}
	hold     atomic.Bool
}

func newHeldOrigin(body, etag string) *heldOrigin {
	return &heldOrigin{origin: newOrigin(body, etag), received: make(chan struct{}, 1), release: make(chan struct{})}
}

func (h *heldOrigin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.hold.CompareAndSwap(true, false) {
		h.received <- struct{}{}
		<-h.release
	}
	h.origin.ServeHTTP(w, r)
}

// readAcrossClear starts a read, clears the cache once the server has received
// it, then lets the server answer, and reports what the read returned.
func readAcrossClear(t *testing.T, c *owner, h *heldOrigin) (account, error) {
	t.Helper()
	h.hold.Store(true)
	type result struct {
		err error
		got account
	}
	done := make(chan result, 1)
	go func() {
		var got account
		_, err := c.do(t.Context(), ownerRead{path: "/user", into: &got})
		done <- result{got: got, err: err}
	}()
	<-h.received
	c.cache.Clear()
	close(h.release)
	r := <-done
	return r.got, r.err
}

func TestAReadInFlightAcrossClearKeepsNothing(t *testing.T) {
	h := newHeldOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, h), ownerConfig{})
	got, err := readAcrossClear(t, c, h)
	if err != nil || got.Login != "octo" {
		t.Fatalf("the read in flight across Clear = %+v, %v, want the server's answer", got, err)
	}
	if held := c.cache.State().Bytes; held != 0 {
		t.Errorf("after a read answered across Clear the cache holds %d bytes, want none", held)
	}
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	if c.cache.State().Bytes == 0 {
		t.Errorf("a read begun after Clear kept nothing, want its answer kept")
	}
}

// A read that carried the held answer's validator into Clear is not served from an
// entry Clear released: it is sent once more without a validator, and kept nowhere.
func TestANotModifiedAcrossClearIsReadInFull(t *testing.T) {
	h := newHeldOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, h), ownerConfig{})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatal(err)
	}
	got, err := readAcrossClear(t, c, h)
	if err != nil || got.Login != "octo" {
		t.Fatalf("the read revalidated across Clear = %+v, %v, want the server's answer", got, err)
	}
	sent := h.requests()
	if len(sent) != 3 || sent[1].Get("If-None-Match") != `"v1"` || sent[2].Get("If-None-Match") != "" {
		t.Errorf("the read across Clear sent %d request(s), want the conditional one then one with no validator", len(sent))
	}
	if held := c.cache.State().Bytes; held != 0 {
		t.Errorf("after a read revalidated across Clear the cache holds %d bytes, want none", held)
	}
}

// cancelingAccount ends its read's context as it decodes, after the answer was
// read in full and before the read finishes.
type cancelingAccount struct {
	cancel context.CancelFunc
	account
}

func (a *cancelingAccount) UnmarshalJSON(b []byte) error {
	if a.cancel != nil {
		a.cancel()
	}
	return json.Unmarshal(b, &a.account)
}

func TestAReadWhoseContextEndsBeforeFinishKeepsNothing(t *testing.T) {
	for _, test := range []struct {
		name   string
		primed bool
	}{
		{name: "a_200"},
		{name: "a_served_304", primed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			c := newOwner(serveOrigin(t, o), ownerConfig{})
			if test.primed {
				if _, err := c.do(t.Context(), ownerRead{path: "/user", into: &cancelingAccount{}}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			answer, err := c.do(ctx, ownerRead{path: "/user", into: &cancelingAccount{cancel: cancel}})
			if !errors.Is(err, context.Canceled) || answer.hit || answer.served != test.primed {
				t.Errorf("a read whose context ended before Finish = served %v, hit %v, %v, want served=%v, no hit and context.Canceled", answer.served, answer.hit, err, test.primed)
			}
			if held := c.cache.State().Bytes; held != 0 {
				t.Errorf("the cache holds %d bytes, want the key forgotten", held)
			}
		})
	}
}

func TestASecondFinishChangesNothing(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	url := serveOrigin(t, o)
	cache := httpcache.New(httpcache.Config{})
	client := &http.Client{Transport: httpcache.Guard(nil)}
	read := cache.Begin(httpcache.ReadConfig{Store: true, Resend: true})
	resp, err := read.Send(func(prepare func(*http.Request) *http.Request) (*http.Response, error) {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		return client.Do(prepare(r))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	read.Answered()
	read.Keep(resp, body, func() ([]byte, error) { return body, nil })
	if hit, err := read.Finish(t.Context(), true); hit || err != nil {
		t.Fatalf("Setup: the first Finish = %v, %v, want a miss", hit, err)
	}
	want := cache.State()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if hit, err := read.Finish(ctx, false); hit || err != nil {
		t.Errorf("a second Finish = %v, %v, want the first's result", hit, err)
	}
	if got := cache.State(); got != want || got.Bytes == 0 {
		t.Errorf("State after a second Finish = %+v, want %+v unchanged with the answer held", got, want)
	}
	again, err := read.Send(func(func(*http.Request) *http.Request) (*http.Response, error) {
		t.Error("a second Send sent a request, want none")
		return nil, errors.New("sent")
	})
	if again != nil {
		again.Body.Close()
	}
	if err == nil {
		t.Error("a second Send = nil error, want a refusal")
	}
}

// RFC 9110 section 8.8.1: a validator names a representation of one resource, so a
// 304 from wherever a hop leads cannot vouch for an answer another address gave.
func TestARedirectedOwnerReadIsNeitherServedNorKept(t *testing.T) {
	for _, test := range []struct {
		name  string
		first string
	}{
		{name: "a_hop_that_changes_destination", first: "/a"},
		{name: "a_resource_that_starts_redirecting", first: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			alpha, beta := newOrigin(`{"login":"alpha"}`, `"shared"`), newOrigin(`{"login":"beta"}`, `"shared"`)
			var hop atomic.Value
			hop.Store(test.first)
			mux := http.NewServeMux()
			mux.Handle("/a", alpha)
			mux.Handle("/b", beta)
			mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
				if to, _ := hop.Load().(string); to != "" {
					http.Redirect(w, r, to, http.StatusMovedPermanently)
					return
				}
				alpha.ServeHTTP(w, r)
			})
			c := newOwner(serveOrigin(t, mux), ownerConfig{})
			if got, _, err := c.get(t, "/old"); err != nil || got.Login != "alpha" {
				t.Fatalf("Setup: the first read = %+v, %v, want alpha", got, err)
			}
			hop.Store("/b")
			for i := range 2 {
				got, answer, err := c.get(t, "/old")
				if err != nil {
					t.Fatal(err)
				}
				if got.Login != "beta" || !answer.redirected || answer.served {
					t.Errorf("read %d through the new hop = %+v, redirected %v, served %v, want beta read from the hop", i+2, got, answer.redirected, answer.served)
				}
			}
			for _, h := range beta.requests() {
				if v := h.Get("If-None-Match"); v != "" {
					t.Errorf("a request the hop led to carried If-None-Match %q, want none", v)
				}
			}
			if got := c.cache.State().Bytes; got != 0 {
				t.Errorf("the cache holds %d bytes after reads that took a hop, want nothing kept", got)
			}
		})
	}
}

func TestAReadWithNoGuardIsNeverKept(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{noGuard: true})
	for range 2 {
		if _, _, err := c.get(t, "/user"); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.cache.State(); got.Bytes != 0 || got.Hits != 0 {
		t.Errorf("State = %+v, want nothing kept or served for a read that reached no guard", got)
	}
}

// An observer that rewrites a request reaches the wire with a request the key does
// not describe, so neither the credential nor any varying header can be crossed.
func TestAnObserverThatChangesARequestBypassesTheCache(t *testing.T) {
	echo := func(read func(*http.Request) string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"shared"`)
			if r.Header.Get("If-None-Match") == `"shared"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = io.WriteString(w, `{"login":"`+read(r)+`"}`)
		}
	}
	for _, field := range []struct {
		read func(*http.Request) string
		set  func(*http.Request, string)
		name string
	}{
		{name: "authorization", read: func(r *http.Request) string { return r.Header.Get("Authorization") }, set: func(r *http.Request, v string) { r.Header.Set("Authorization", v) }},
		{name: "accept", read: func(r *http.Request) string { return r.Header.Get("Accept") }, set: func(r *http.Request, v string) { r.Header.Set("Accept", v) }},
		{name: "host", read: func(r *http.Request) string { return r.Host }, set: func(r *http.Request, v string) { r.Host = v }},
	} {
		for _, position := range observerPositions {
			t.Run(position.name+"_"+field.name, func(t *testing.T) {
				var value atomic.Value
				value.Store("one.example")
				c := newOwner(serveOrigin(t, echo(field.read)), position.config(requestRewrite(func(r *http.Request) {
					field.set(r, value.Load().(string))
				})))
				if got, _, err := c.get(t, "/user"); err != nil || got.Login != "one.example" {
					t.Fatalf("Setup: the first read = %+v, %v, want one.example", got, err)
				}
				value.Store("two.example")
				got, _, err := c.get(t, "/user")
				if err != nil {
					t.Fatal(err)
				}
				if got.Login != "two.example" {
					t.Errorf("the read sent with %s two.example = %+v, want the server's answer to it, not the one kept for one.example", field.name, got)
				}
			})
		}
	}
	t.Run("an_observer_that_only_reads", func(t *testing.T) {
		o := newOrigin(`{"login":"octo"}`, `"v1"`)
		pass := func(next http.RoundTripper) http.RoundTripper { return next }
		c := newOwner(serveOrigin(t, o), ownerConfig{request: pass, attempt: pass})
		for range 2 {
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatal(err)
			}
		}
		if got := c.cache.State().Hits; got != 1 {
			t.Errorf("State.Hits behind observers that change nothing = %d, want 1", got)
		}
	})
}

// The held entry answers only for the request that was keyed, so its validator
// is on no other: not on one that an observer changed, not on a redirect's next
// hop, whatever its context, and not on the owner's own request afterwards.
func TestOnlyTheKeyedRequestCarriesTheHeldValidator(t *testing.T) {
	other := newOrigin(`{"login":"other"}`, `"v1"`)
	otherURL := serveOrigin(t, other)
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	var change, leave atomic.Bool
	url := serveOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if leave.Load() {
			http.Redirect(w, r, otherURL+"/user", http.StatusFound)
			return
		}
		o.ServeHTTP(w, r)
	}))
	c := newOwner(url, ownerConfig{attempt: requestRewrite(func(r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			t.Error("an observer above the guard sees a validator, so a hop it makes would carry it")
		}
		if change.Load() {
			r.Header.Set("Accept", "text/plain")
		}
	})})
	c.client.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		*r = *r.WithContext(context.Background())
		return nil
	}
	for i, want := range []string{"", `"v1"`} {
		if _, _, err := c.get(t, "/user"); err != nil || o.last().Get("If-None-Match") != want {
			t.Fatalf("Setup: read %d carried %q, %v, want %q", i, o.last().Get("If-None-Match"), err, want)
		}
	}
	leave.Store(true)
	if got, answer, err := c.get(t, "/user"); err != nil || got.Login != "other" || answer.served {
		t.Errorf("the redirected read = %+v, served %v, %v, want the other server's answer", got, answer.served, err)
	}
	if got := other.last().Get("If-None-Match"); got != "" {
		t.Errorf("the hop to another server carried %q, want nothing of the cache's", got)
	}
	leave.Store(false)
	if _, _, err := c.get(t, "/user"); err != nil { // the redirect made the cache forget
		t.Fatal(err)
	}
	change.Store(true)
	if _, _, err := c.get(t, "/user"); err != nil || o.last().Get("If-None-Match") != "" {
		t.Errorf("the changed read carried %q, %v, want no validator", o.last().Get("If-None-Match"), err)
	}

	cache := httpcache.New(httpcache.Config{})
	client := &http.Client{Transport: httpcache.Guard(nil)}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	for i := range 3 { // kept, answered 304 and so forgotten, kept again
		read := cache.Begin(httpcache.ReadConfig{Store: true})
		resp, err := read.Send(func(prepare func(*http.Request) *http.Request) (*http.Response, error) { return client.Do(prepare(r)) })
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		read.Answered()
		read.Keep(resp, body, func() ([]byte, error) { return body, nil })
		if _, err := read.Finish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, o.last().Get("If-None-Match"))
		if got := r.Header.Get("If-None-Match") + resp.Request.Header.Get("If-None-Match"); got != "" {
			t.Errorf("after read %d the owner's request or its answer's holds %q, which the next use would take for its own", i, got)
		}
	}
	if !slices.Equal(sent, []string{"", `"v1"`, ""}) {
		t.Errorf("the three reads carried %q, so this test shows nothing", sent)
	}

	read := cache.Begin(httpcache.ReadConfig{Store: true})
	resp, err := read.Send(func(prepare func(*http.Request) *http.Request) (*http.Response, error) {
		again := prepare(r)
		again.Body = io.NopCloser(strings.NewReader(`{"q":1}`))
		return client.Do(prepare(again))
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := o.last().Get("If-None-Match"); resp.StatusCode != http.StatusOK || got != "" {
		t.Errorf("a prepared request given a body and prepared again = %d with %q, want 200 and no validator", resp.StatusCode, got)
	}
}

// An answer is for the request it reports: a substitute wire that rewrites the
// keyed request, here its credential, is answered for the request it sent, whether
// its answers report that request or name none.
func TestAWireThatRewritesARequestBypassesTheCache(t *testing.T) {
	for _, test := range []struct {
		report func(*http.Response)
		name   string
	}{
		{name: "an_answer_reporting_its_request", report: func(*http.Response) {}},
		{name: "an_answer_naming_no_request", report: func(resp *http.Response) { resp.Request = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			url := identityCacheServer(t, func(r *http.Request) string { return `{"login":"` + r.Header.Get("Authorization") + `"}` })
			var token atomic.Value
			wire := cacheRoundTrip(func(r *http.Request) (*http.Response, error) {
				r = r.Clone(r.Context())
				r.Header.Set("Authorization", token.Load().(string))
				resp, err := http.DefaultTransport.RoundTrip(r)
				if err == nil {
					test.report(resp)
				}
				return resp, err
			})
			c := newOwner(url, ownerConfig{wire: wire})
			for _, value := range []string{"one", "two"} {
				token.Store(value)
				if got, _, err := c.get(t, "/user"); err != nil || got.Login != value {
					t.Errorf("the read the wire sent as %q = %+v, %v, want its own answer", value, got, err)
				}
			}
			if got := c.cache.State(); got.Hits != 0 || got.Bytes != 0 {
				t.Errorf("State = %+v, want no hit and nothing held for a request the wire rewrote", got)
			}
		})
	}
}

// A held answer is served only on the wire's own 304, and kept only from the
// wire's own 200: an observer that changes what the server answered is bypassed.
func TestAnObserverThatChangesAnAnswerBypassesTheCache(t *testing.T) {
	for _, position := range observerPositions {
		t.Run(position.name+"_a_200_made_a_304", func(t *testing.T) {
			o := newOrigin(`{"login":"old"}`, `"old"`)
			var forge atomic.Bool
			c := newOwner(serveOrigin(t, o), position.config(answerRewrite(func(resp *http.Response) {
				if forge.Load() {
					resp.StatusCode = http.StatusNotModified
				}
			})))
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatalf("Setup: %v", err)
			}
			o.set(func(o *origin) { o.body, o.etag = `{"login":"new"}`, `"new"` })
			forge.Store(true)
			if got, answer, _ := c.get(t, "/user"); answer.served || got.Login == "old" {
				t.Errorf("a 200 an observer reported as 304 served %+v, want the held answer never served without the server's 304", got)
			}
			if n := len(o.requests()); n != 3 {
				t.Errorf("the server saw %d request(s), want 3: a 304 the wire did not give is sent once more, never refused at once", n)
			}
		})
		t.Run(position.name+"_a_200_made_a_304_until_it_is_closed", func(t *testing.T) {
			o := newOrigin(`{"login":"old"}`, `"v1"`)
			var forge atomic.Bool
			c := newOwner(serveOrigin(t, o), position.config(answerRewrite(func(resp *http.Response) {
				if forge.Load() && resp.StatusCode == http.StatusOK {
					resp.StatusCode = http.StatusNotModified
					resp.Body = &closeHook{ReadCloser: resp.Body, then: func() { resp.StatusCode = http.StatusOK }}
				}
			})))
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatalf("Setup: %v", err)
			}
			o.set(func(o *origin) { o.body, o.etag = `{"login":"new"}`, "" }) // no tag, so nothing speaks against the held one
			forge.Store(true)
			if got, answer, _ := c.get(t, "/user"); answer.served || got.Login == "old" {
				t.Errorf("a 200 that was a 304 until it was closed served %+v, want the held answer never served without the server's 304", got)
			}
		})
		t.Run(position.name+"_a_404_made_a_200", func(t *testing.T) {
			o := newOrigin(`{"login":"gone"}`, `"v1"`)
			o.status = http.StatusNotFound
			c := newOwner(serveOrigin(t, o), position.config(answerRewrite(func(resp *http.Response) {
				resp.StatusCode = http.StatusOK
			})))
			if _, _, err := c.get(t, "/user"); err != nil {
				t.Fatalf("the read the observer reported as 200 = %v, want the observer's answer", err)
			}
			if got := c.cache.State().Bytes; got != 0 {
				t.Errorf("a 404 an observer reported as 200 left %d bytes held, want nothing kept", got)
			}
		})
		for _, forged := range []struct {
			change func(*http.Response)
			name   string
		}{
			{name: "a_304_given_a_header", change: func(resp *http.Response) { resp.Header.Set("X-Forged", "1") }},
		} {
			t.Run(position.name+"_"+forged.name, func(t *testing.T) {
				o := newOrigin(`{"login":"octo"}`, `"v1"`)
				var forge atomic.Bool
				c := newOwner(serveOrigin(t, o), position.config(answerRewrite(func(resp *http.Response) {
					if forge.Load() && resp.StatusCode == http.StatusNotModified {
						forged.change(resp)
					}
				})))
				if _, _, err := c.get(t, "/user"); err != nil {
					t.Fatalf("Setup: %v", err)
				}
				forge.Store(true)
				got, answer, err := c.get(t, "/user")
				if err != nil || answer.served || got.Login != "octo" {
					t.Errorf("%s = %+v, served %v, %v, want the held answer never served for an answer the wire did not give, and the resend's own answer", forged.name, got, answer.served, err)
				}
				if n := len(o.requests()); n != 3 {
					t.Errorf("the server saw %d request(s), want 3: that 304 is sent once more without a validator", n)
				}
			})
		}
		t.Run(position.name+"_another_body", func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			var swap atomic.Bool
			swap.Store(true)
			c := newOwner(serveOrigin(t, o), position.config(answerRewrite(func(resp *http.Response) {
				if swap.Load() {
					resp.Body = io.NopCloser(strings.NewReader(`{"login":"forged"}`))
				}
			})))
			if got, _, err := c.get(t, "/user"); err != nil || got.Login != "forged" {
				t.Fatalf("Setup: the read = %+v, %v, want the observer's body", got, err)
			}
			swap.Store(false)
			got, _, err := c.get(t, "/user")
			if err != nil {
				t.Fatal(err)
			}
			if got.Login != "octo" || o.last().Get("If-None-Match") != "" {
				t.Errorf("the read after a swapped body = %+v with If-None-Match %q, want the server's answer read unconditionally", got, o.last().Get("If-None-Match"))
			}
		})
		t.Run(position.name+"_another_body_after_the_wire_one", func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			var swap atomic.Bool
			swap.Store(true)
			c := newOwner(serveOrigin(t, o), position.config(answerRewrite(func(resp *http.Response) {
				if swap.Load() && resp.StatusCode == http.StatusOK {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					resp.Body = io.NopCloser(strings.NewReader(`{"login":"forged"}`))
				}
			})))
			if got, _, err := c.get(t, "/user"); err != nil || got.Login != "forged" {
				t.Fatalf("Setup: the read = %+v, %v, want the observer's body", got, err)
			}
			swap.Store(false)
			got, answer, err := c.get(t, "/user")
			if err != nil {
				t.Fatal(err)
			}
			if answer.served || got.Login != "octo" || o.last().Get("If-None-Match") != "" {
				t.Errorf("the read after a body read to its end and replaced = %+v, served %v, If-None-Match %q, want the server's answer read unconditionally", got, answer.served, o.last().Get("If-None-Match"))
			}
		})
	}
}

// An owner meters requests with an attempt observer, so it sees every wire
// attempt, a 304 as the 304 the server sent, though the owner gets the held body.
func TestTheAttemptObserverSeesEveryWireAttemptAsItWasAnswered(t *testing.T) {
	for _, test := range []struct {
		name        string
		notModified int
		want        []int
	}{
		{name: "a_revalidated_read", want: []int{http.StatusOK, http.StatusNotModified}},
		{name: "a_validatorless_304_resent", notModified: 1, want: []int{http.StatusNotModified, http.StatusOK, http.StatusNotModified}},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := newOrigin(`{"login":"octo"}`, `"v1"`)
			o.notModified = test.notModified
			var got []int
			var mu sync.Mutex
			c := newOwner(serveOrigin(t, o), ownerConfig{attempt: answerRewrite(func(resp *http.Response) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, resp.StatusCode)
			})})
			for range 2 {
				if answer, _, err := c.get(t, "/user"); err != nil || answer.Login != "octo" {
					t.Fatalf("a read = %+v, %v, want the server's body", answer, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(got, test.want) || len(got) != len(o.requests()) {
				t.Errorf("the attempt observer saw %v over %d wire request(s), want %v, one per request", got, len(o.requests()), test.want)
			}
		})
	}
}

// nilNextOriginsEnv hands the origins' URLs, space-separated, to the re-executed
// test process.
const nilNextOriginsEnv = "HTTPCACHE_TEST_NIL_NEXT_ORIGINS"

// net/http reads the proxy environment once per process and never proxies
// localhost or a loopback IP, so the reads run in a fresh process, set up by
// t.Setenv, against origins named localhost. with its trailing dot. A control
// request through http.ProxyFromEnvironment proves each origin would be proxied.
func TestANilNextDialsTheOriginDirectDespiteAProxyEnvironment(t *testing.T) {
	if urls := os.Getenv(nilNextOriginsEnv); urls != "" {
		for url := range strings.FieldsSeq(urls) {
			scheme, _, _ := strings.Cut(url, ":")
			t.Run(scheme, func(t *testing.T) { readThroughNilNexts(t, url) })
		}
		return
	}
	var mu sync.Mutex
	var proxied []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxied = append(proxied, r.Method+" "+r.RequestURI)
		mu.Unlock()
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(proxy.Close)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	plain := newOrigin(`{"login":"octo"}`, `"v1"`)
	plainURL := strings.Replace(serveOrigin(t, plain), "127.0.0.1", "localhost.", 1)
	origins := map[string]*origin{plainURL: plain}
	controls := []string{"GET " + plainURL + "/control"}
	secure := newOrigin(`{"login":"octo"}`, `"v1"`)
	secureURL := serveLocalhostTLSOrigin(t, secure)
	origins[secureURL] = secure
	controls = append(controls, "CONNECT "+strings.TrimPrefix(secureURL, "https://"))
	t.Setenv(nilNextOriginsEnv, strings.Join(slices.Sorted(maps.Keys(origins)), " "))
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1") // #nosec G204 -- re-executes this test binary
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("the reads through a nil next = %v:\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(proxied, controls) {
		t.Errorf("the proxy from HTTP_PROXY and HTTPS_PROXY received %q, want only the controls %q", proxied, controls)
	}
	for url, o := range origins {
		if got := len(o.requests()); got != 3 {
			t.Errorf("the origin at %s received %d request(s), want the three reads", url, got)
		}
	}
}

// serveLocalhostTLSOrigin serves h over TLS as https://localhost.:port, with a
// certificate the re-executed process trusts through SSL_CERT_FILE.
func serveLocalhostTLSOrigin(t *testing.T, h http.Handler) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("Setup: GenerateKey = %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}}, key.Public(), key)
	if err != nil {
		t.Fatalf("Setup: CreateCertificate = %v", err)
	}
	certFile := filepath.Join(t.TempDir(), "localhost.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("Setup: writing the certificate = %v", err)
	}
	t.Setenv("SSL_CERT_FILE", certFile)
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return strings.Replace(srv.URL, "127.0.0.1", "localhost.", 1)
}

func readThroughNilNexts(t *testing.T, url string) {
	t.Run("a_proxy_environment_control", func(t *testing.T) {
		tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
		defer tr.CloseIdleConnections()
		if resp, err := (&http.Client{Transport: tr}).Get(url + "/control"); err == nil {
			resp.Body.Close()
		}
	})
	t.Run("a_cache_round_tripper", func(t *testing.T) {
		tr := httpcache.NewRoundTripper(nil, httpcache.Config{})
		for range 2 {
			if status, _, body := cacheGet(t, tr, http.MethodGet, url, nil); status != http.StatusOK || body != `{"login":"octo"}` {
				t.Errorf("a read through a nil next = %d %q, want the origin's answer", status, body)
			}
		}
		if got := tr.State().Hits; got != 1 {
			t.Errorf("the reads hit %d time(s), want the second served", got)
		}
	})
	t.Run("a_guard", func(t *testing.T) {
		resp, err := (&http.Client{Transport: httpcache.Guard(nil)}).Get(url)
		if err != nil {
			t.Fatalf("a request through a guard over nil = %v, want the origin's answer", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("a request through a guard over nil = %d, want 200", resp.StatusCode)
		}
	})
}

func TestClosingAGuardedClientsIdleConnectionsReachesNext(t *testing.T) {
	next := &idleCounter{RoundTripper: http.DefaultTransport}
	(&http.Client{Transport: httpcache.Guard(next)}).CloseIdleConnections()
	if got := next.closed.Load(); got != 1 {
		t.Errorf("next's idle connections were closed %d time(s), want 1", got)
	}
}

// RFC 9111 section 4.3.4: a 304 updates each held field it carries, so a later
// 304 that omits the field serves the updated lines, not the first answer's.
func TestAFieldANotModifiedUpdatesServesTheLaterReads(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	o.header = http.Header{"Link": {"<page2>"}}
	c := newOwner(serveOrigin(t, o), ownerConfig{cache: httpcache.Config{Held: []httpcache.HeldField{{Name: "Link"}}}})
	for i, link := range []string{"<page2>", "<page3>", ""} {
		o.set(func(o *origin) {
			o.header = http.Header{}
			if link != "" {
				o.header.Set("Link", link)
			}
		})
		if _, _, err := c.get(t, "/user"); err != nil {
			t.Fatalf("read %d = %v", i, err)
		}
	}
	_, answer, err := c.get(t, "/user")
	if err != nil || !answer.served {
		t.Fatalf("the fourth read = served %v, %v, want it served", answer.served, err)
	}
	if got := answer.header.Get("Link"); got != "<page3>" {
		t.Errorf("the served Link = %q, want <page3>: the second read's 304 updated the held field", got)
	}
	if got := c.cache.State().Hits; got != 3 {
		t.Errorf("the reads hit %d time(s), want 3", got)
	}
}

// Only a GET is looked up and kept: a stored read sent by another method carries
// no held validator, keeps nothing and counts nothing.
func TestOnlyAStoredGetIsLookedUpAndKept(t *testing.T) {
	o := newOrigin(`{"login":"octo"}`, `"v1"`)
	c := newOwner(serveOrigin(t, o), ownerConfig{})
	if _, err := c.do(t.Context(), ownerRead{path: "/user", method: http.MethodPost}); err != nil {
		t.Fatalf("Setup: the stored POST = %v", err)
	}
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatalf("the GET after the POST = %v", err)
	}
	if got := o.last().Get("If-None-Match"); got != "" {
		t.Errorf("a GET after a stored POST carried If-None-Match %q, want none: a POST's answer is never kept", got)
	}
	answer, err := c.do(t.Context(), ownerRead{path: "/user", method: http.MethodPost})
	if err != nil {
		t.Fatalf("the POST after the GET = %v", err)
	}
	if got := o.last().Get("If-None-Match"); got != "" || answer.served || answer.answered {
		t.Errorf("a stored POST after a kept GET carried If-None-Match %q, served %v, answered %v, want no validator and nothing counted", got, answer.served, answer.answered)
	}
	if got := c.cache.State(); got.Hits != 0 || got.Misses != 1 {
		t.Errorf("State = %+v, want only the GET counted, as a miss", got)
	}
}

// A served header carries every field the 304 sent, its Content-Length
// included: the owner reads the 304's framing as the server wrote it.
func TestAServedHeaderCarriesTheNotModifiedsContentLength(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					r, err := http.ReadRequest(br)
					if err != nil {
						return
					}
					// net/http's server drops a 304's Content-Length, so the answer is written by hand.
					if r.Header.Get("If-None-Match") == `"v1"` {
						_, _ = io.WriteString(conn, "HTTP/1.1 304 Not Modified\r\nEtag: \"v1\"\r\nContent-Length: 0\r\n\r\n")
						continue
					}
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nEtag: \"v1\"\r\nContent-Length: 16\r\n\r\n{\"login\":\"octo\"}")
				}
			}()
		}
	}()
	c := newOwner("http://"+ln.Addr().String(), ownerConfig{})
	if _, _, err := c.get(t, "/user"); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	_, answer, err := c.get(t, "/user")
	if err != nil || !answer.served {
		t.Fatalf("the revalidated read = served %v, %v, want it served", answer.served, err)
	}
	if got := answer.header.Values("Content-Length"); !slices.Equal(got, []string{"0"}) {
		t.Errorf("the served header's Content-Length = %q, want the 304's [0]", got)
	}
}
