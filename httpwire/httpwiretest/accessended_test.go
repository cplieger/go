package httpwiretest_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire/httpwiretest"
)

func TestAccessEndedPassesAGuardThatAsksEachTime(t *testing.T) {
	m := newMemos(t, "")
	r := record(t, func(tb testing.TB) {
		httpwiretest.AccessEnded(tb, m.api, signedInMemos(t), func() { m.ended = true })
	})
	for _, s := range r.failures {
		t.Errorf("AccessEnded failed a guard that looks each sign-in up: %s", s)
	}
}

// signedInMemos is memoCases without the row that asks for no sign-in.
func signedInMemos(t *testing.T) []httpwiretest.Case {
	cases := memoCases(t)
	return append(cases[:3], cases[4])
}

func TestAccessEndedFindsWhatAnEndedSignInStillOpens(t *testing.T) {
	for fault, want := range map[memoFault][][]string{
		trustsTheTag:    {{`"memos.picture"`, "its 304 answered 304"}},
		trustsTheCursor: {{`"memos.list"`, "the next page answered 200", "the handler ran"}},
		trustsTheKey:    {{`"memos.add"`, "the same request answered 200", "without the handler"}},
		trustsTheFile:   {{`"memos.file"`, "the same request answered 200", "the handler ran"}},
		trustsEveryone: {
			{`"memos.list"`, "the same request"},
			{`"memos.list"`, "the next page"},
			{`"memos.picture"`, "the same request"},
			{`"memos.picture"`, "its 304"},
			{`"memos.file"`, "the same request"},
			{`"memos.add"`, "the same request"},
		},
	} {
		t.Run(string(fault), func(t *testing.T) {
			m := newMemos(t, fault)
			r := record(t, func(tb testing.TB) {
				httpwiretest.AccessEnded(tb, m.api, signedInMemos(t), func() { m.ended = true })
			})
			if len(r.failures) != len(want) {
				t.Errorf("%d failures, want %d: %q", len(r.failures), len(want), r.failures)
			}
			for _, w := range want {
				if !r.failed(w...) {
					t.Errorf("failures %q; want one with %q", r.failures, w)
				}
			}
		})
	}
}

func TestAccessEndedFailsACaseThatShowsNothing(t *testing.T) {
	get := func(row, target, p string) httpwiretest.Case {
		return httpwiretest.Case{Row: row, Request: memoRequest(t, http.MethodGet, target, p, "")}
	}
	for name, tc := range map[string]struct {
		c    httpwiretest.Case
		want string
	}{
		"a Public row":               {get("memos.open", "/api/memos/open", ""), "is Public"},
		"a request refused before":   {get("memos.file", "/api/memos/file", ""), "give a request that passes"},
		"a list with no second page": {get("jobs.list", "/api/jobs?limit=50", alice), "names no next page"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMemos(t, "")
			api := m.api
			if tc.c.Row == "jobs.list" {
				api = newFixture(t, false).api
				tc.c.Request = request(t, http.MethodGet, "/api/jobs?limit=50", alice)
			}
			r := record(t, func(tb testing.TB) {
				httpwiretest.AccessEnded(tb, api, []httpwiretest.Case{tc.c}, func() { m.ended = true })
			})
			if !r.failed(`"`+tc.c.Row+`"`, tc.want) {
				t.Errorf("failures %q; want one naming the row with %q", r.failures, tc.want)
			}
		})
	}
	t.Run("nothing to end", func(t *testing.T) {
		r := record(t, func(tb testing.TB) { httpwiretest.AccessEnded(tb, newMemos(t, "").api, signedInMemos(t), nil) })
		if !r.fatal {
			t.Errorf("failures %q; want a fatal", r.failures)
		}
	})
}
