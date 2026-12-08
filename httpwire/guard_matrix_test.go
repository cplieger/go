package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// hPrincipal names the credential a matrix request presents: none, a
// session, a stepped-up session, a key of one scope, a revoked key, or one
// whose account store is down.
const hPrincipal = "Principal"

var matrixPrincipals = []string{"", "session", "recent", "key:read", "key:operate", "key:admin", "revoked", "store-down"}

var scopeRank = map[string]int{"read": 1, "operate": 2, "admin": 3}

// verdict is what a guard answers a principal on a row of Access a: a
// refusal code with its challenge, or "" to admit.
type verdict struct {
	challenge string
	code      httpserver.ErrorCode
	retry     time.Duration
}

func verdictOf(a httpwire.Access, p string) verdict {
	key, isKey := "", len(p) > 4 && p[:4] == "key:"
	if isKey {
		key = p[4:]
	}
	switch {
	case p == "store-down":
		return verdict{code: "accounts_unavailable", retry: 5 * time.Second}
	case a.Class == httpwire.Public:
		return verdict{}
	case p == "":
		return verdict{code: "auth_required", challenge: `Bearer realm="fixture"`}
	case p == "revoked":
		return verdict{code: "auth_required", challenge: `Bearer realm="fixture", error="invalid_token"`}
	case isKey && (a.Class == httpwire.Session || !slices.Contains(a.Schemes, "key")):
		return verdict{code: "auth_required", challenge: `Bearer realm="fixture"`}
	case isKey && scopeRank[key] < scopeRank[a.Scope]:
		return verdict{code: "auth_forbidden", challenge: `Bearer realm="fixture", error="insufficient_scope", scope="` + a.Scope + `"`}
	case a.RecentAuth && p != "recent":
		return verdict{code: "auth_recent_auth_required"}
	}
	return verdict{}
}

// matrixGuard decides each request from the Access Admit is handed, so a
// row admitted under another row's Access answers otherwise, and records
// the Access each row was admitted under.
type matrixGuard struct {
	fixtureGuard
	mu   *sync.Mutex
	seen map[string]httpwire.Access
}

// Codes adds accounts_unavailable, which the guard answers on every row
// while its account store is down.
func (matrixGuard) Codes(a httpwire.Access) []httpserver.ErrorCode {
	return append(guardCodes(a), "accounts_unavailable")
}

func (g matrixGuard) Admit(r *http.Request, row string, a httpwire.Access, _ bool) httpwire.Admission {
	g.mu.Lock()
	g.seen[row] = a
	g.mu.Unlock()
	p := r.Header.Get(hPrincipal)
	v := verdictOf(a, p)
	switch {
	case v.code == "accounts_unavailable":
		return httpwire.Unknown()
	case v.code != "":
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: v.code}, v.challenge)
	case a.Class == httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case strings.HasPrefix(p, "key:"):
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal(p, nil), "key")
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(p, hintA, nil), "session")
}

// TestGuardMatrix serves every own row of the fixture table to each
// principal: Admit is handed each row's own Access, a refusal keeps the
// guard's challenge with the code in the row's union at the catalog's
// status, and an admitted request reaches its handler as the principal the
// guard admitted.
func TestGuardMatrix(t *testing.T) {
	c := newCase(t)
	g := matrixGuard{mu: &sync.Mutex{}, seen: map[string]httpwire.Access{}}
	c.opts["guard"] = httpwire.WithGuard(g)
	c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(ctx context.Context, _ httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{ID: "as " + httpwire.PrincipalOf(ctx).Credential()}, nil
	})
	api := c.mustBuild(t)
	derived := api.Table()

	for _, ep := range derived.Endpoints {
		for i, p := range matrixPrincipals {
			t.Run(ep.Name+" as "+strconv.Quote(p), func(t *testing.T) {
				tg := driveTargets[ep.Name]
				header := slices.Clone(tg.header)
				if ep.Keyed {
					header = []string{"Idempotency-Key", testKey("matrix-" + strconv.Itoa(i)), "Wire-Version", httpwire.WireVersion(apiDoc(t))}
				}
				header = append(header, hPrincipal, p)
				if p != "" && !strings.HasPrefix(p, "key:") && p != "revoked" && p != "store-down" && ep.Access.Class != httpwire.Public {
					header = append(header, "Account-Expect", fixtureExpect)
				} else {
					header = append(header, hNoExp, "1")
				}
				rec := answer(api, request(tg.method, tg.path, tg.body, header...))
				if rec.Header().Get("Wire-Version") == "" || rec.Header().Get("X-Request-Id") == "" {
					t.Errorf("answer %d lacks Wire-Version or X-Request-Id", rec.Code)
				}
				if got, ok := g.seen[ep.Name]; !ok || !reflect.DeepEqual(got, ep.Access) {
					t.Errorf("Admit was handed %+v (called %v), want the row's own %+v", got, ok, ep.Access)
				}
				want := verdictOf(ep.Access, p)
				if want.code == "" {
					checkMatrixAdmitted(t, &ep, p, rec)
					return
				}
				env := envelopeOf(t, rec)
				spec, _ := derived.Catalog.Lookup(want.code)
				if env.Code != want.code || rec.Code != spec.Status || !slices.Contains(ep.Errors, want.code) {
					t.Errorf("answer %d %s, want %d %s inside the row's union %v", rec.Code, env.Code, spec.Status, want.code, ep.Errors)
				}
				if got := rec.Header().Get("WWW-Authenticate"); got != want.challenge {
					t.Errorf("WWW-Authenticate = %q, want the guard's %q", got, want.challenge)
				}
				if want.retry > 0 && (rec.Header().Get("Retry-After") != "5" || env.RetryAfterMS != 5000) {
					t.Errorf("Retry-After %q, retry_after_ms %d; want 5 and 5000", rec.Header().Get("Retry-After"), env.RetryAfterMS)
				}
			})
		}
	}
}

func checkMatrixAdmitted(t *testing.T, ep *httpwire.Endpoint, p string, rec *httptest.ResponseRecorder) {
	t.Helper()
	res := rec.Result()
	defer res.Body.Close()
	// The fixture's Redirect handler answers 302; a JSON row with no
	// Response answers 204.
	primary := ep.Status
	switch {
	case primary != 0:
	case ep.Kind == httpwire.Redirect:
		primary = http.StatusFound
	case ep.Kind == httpwire.JSON && ep.Response == nil:
		primary = http.StatusNoContent
	default:
		primary = http.StatusOK
	}
	if res.StatusCode != primary {
		t.Errorf("answer %d %s, want the row's %d", res.StatusCode, rec.Body, primary)
	}
	if ep.Name != "jobs.get" {
		return
	}
	var buf [64]byte
	n, _ := res.Body.Read(buf[:])
	if want := `{"id":"as ` + p + `"}`; string(buf[:n]) != want && string(buf[:n]) != want+"\n" {
		t.Errorf("body %q, want the handler to read the admitted %q", buf[:n], p)
	}
}
