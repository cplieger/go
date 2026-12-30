package httpwiretest_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire/httpwiretest"
)

// refused is c as a case that nothing may run for.
func refused(c httpwiretest.Case) httpwiretest.Case {
	c.Refused = true
	return c
}

// refusedMemos are requests that a right app refuses before its handler.
func refusedMemos(t *testing.T) []httpwiretest.Case {
	t.Helper()
	noName := memoAdd(t, memoWriter, "")
	noBody := memoAdd(t, memoWriter, "nobody")
	noBody.Request.Body = http.NoBody
	return []httpwiretest.Case{
		refused(memoAdd(t, "", "nosession")), refused(memoAdd(t, memoReader, "reader")), refused(noName), refused(noBody),
		refused(httpwiretest.Case{Row: "memos.list", Request: memoRequest(t, http.MethodGet, "/api/memos?limit=zz", memoReader, "")}),
	}
}

func TestContractPassesARequestRefusedBeforeTheHandler(t *testing.T) {
	m := newMemos(t, "")
	r := record(t, func(tb testing.TB) {
		httpwiretest.Contract(tb, m.api, refusedMemos(t), httpwiretest.WithSecrets(m.log.String, memoPassword))
	})
	for _, s := range r.failures {
		t.Errorf("Contract failed a request that nothing ran for: %s", s)
	}
}

func TestContractFailsARefusedCase(t *testing.T) {
	t.Run("whose handler ran", func(t *testing.T) {
		m := newMemos(t, refusesLate)
		r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, m.api, refusedMemos(t)) })
		if len(r.failures) != 1 || !r.failed(`row "memos.add"`, "memo_forbidden", "the row's handler ran") {
			t.Errorf("failures %q; want one naming the row whose handler ran", r.failures)
		}
	})
	t.Run("that passed", func(t *testing.T) {
		m := newMemos(t, "")
		r := record(t, func(tb testing.TB) {
			c := memoAdd(t, memoWriter, "kept")
			httpwiretest.Contract(tb, m.api, []httpwiretest.Case{c})
			again := refused(memoAdd(t, memoWriter, "kept"))
			httpwiretest.Contract(tb, m.api, []httpwiretest.Case{again})
		})
		if len(r.failures) != 1 || !r.failed(`row "memos.add"`, "answered 200", "want a refusal") {
			t.Errorf("failures %q; want one saying that a kept answer is no refusal", r.failures)
		}
	})
	t.Run("whose server failed", func(t *testing.T) {
		m := newMemos(t, guardBreaks)
		r := record(t, func(tb testing.TB) {
			httpwiretest.Contract(tb, m.api, []httpwiretest.Case{refused(memoAdd(t, memoReader, "reader"))})
		})
		if len(r.failures) != 1 || !r.failed(`row "memos.add"`, "the server failed") {
			t.Errorf("failures %q; want one saying that the server failed", r.failures)
		}
	})
}

// A producer that writes a second refusal behind the first leaves a body no
// client reads as one envelope.
func TestContractFailsTwoRefusalsInOneAnswer(t *testing.T) {
	const one = `{"code":"probe_missing","message":"m","remediation":"r","request_id":"r1"}`
	f := newFixture(t, false)
	f.scripts["GET /api/probe"] = script{status: http.StatusNotFound, body: one + one}
	r := record(t, func(tb testing.TB) {
		httpwiretest.Contract(tb, f.api, []httpwiretest.Case{{Row: "probe.get", Request: request(t, http.MethodGet, "/api/probe", "")}})
	})
	if !r.failed(`row "probe.get"`, "not an error envelope") {
		t.Errorf("failures %q; want one saying that the body is no envelope", r.failures)
	}
}

func TestContractFindsASecret(t *testing.T) {
	for fault, want := range map[memoFault]string{
		"":               "",
		saysThePassword:  "the body shows the secret",
		namesThePassword: "the body shows the secret",
		keepsThePassword: "the body shows the secret",
		logsThePassword:  "the app logged the secret",
	} {
		t.Run(string(fault), func(t *testing.T) {
			m := newMemos(t, fault)
			r := record(t, func(tb testing.TB) {
				httpwiretest.Contract(tb, m.api, []httpwiretest.Case{memoAdd(t, memoWriter, "new"), memoAdd(t, memoWriter, "taken")},
					httpwiretest.WithSecrets(m.log.String, memoPassword))
			})
			if want == "" && len(r.failures) != 0 || want != "" && !r.failed(`row "memos.add"`, want, memoPassword) {
				t.Errorf("failures %q; want one saying %q", r.failures, want)
			}
		})
	}
}

func TestContractRefusesSecretsItCouldNotFind(t *testing.T) {
	log := func() string { return "" }
	for name, opt := range map[string]httpwiretest.Option{
		"no log":                     httpwiretest.WithSecrets(nil, memoPassword),
		"no secret":                  httpwiretest.WithSecrets(log),
		"a short one":                httpwiretest.WithSecrets(log, "abc"),
		"one that JSON writes other": httpwiretest.WithSecrets(log, "made-up<password>"),
	} {
		t.Run(name, func(t *testing.T) {
			r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, newMemos(t, "").api, nil, opt) })
			if !r.fatal || !r.failed("WithSecrets") {
				t.Errorf("failures %q, fatal %v; want a fatal naming WithSecrets", r.failures, r.fatal)
			}
		})
	}
}
