package httpwire_test

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// The refusal drive scripts every collaborator through request headers:
// Guard-Answer is the code the guard's Admit refuses with, Person-Answer
// the one its Person answers, Hold-Answer the hold's, Handler-Answer what
// a handler returns (a code, a sentinel's name, "stray" or "block"),
// Credential the admitted principal's credential, Key-Id set when it is a
// key, and Hint-Answer "anon" for an anonymous principal.
const (
	hGuard   = "Guard-Answer"
	hPerson  = "Person-Answer"
	hHold    = "Hold-Answer"
	hHandler = "Handler-Answer"
	hCred    = "Credential"
	hKey     = "Key-Id"
	hHint    = "Hint-Answer"
	hNoExp   = "No-Expect"
)

// driveHint is the drive guard's session hint.
const driveHint = "aGludGhpbnRoaW50aGludA"

// drivePrincipal is the principal the drive guard admits r as on a row
// that is not Public.
func drivePrincipal(r *http.Request) httpwire.Principal {
	cred := cmp.Or(r.Header.Get(hCred), "s:fixture")
	switch {
	case r.Header.Get(hHint) == "anon":
		return httpwire.Anonymous()
	case r.Header.Get(hKey) != "":
		return httpwire.KeyPrincipal(cred, nil)
	}
	return httpwire.SessionPrincipal(cred, driveHint, nil)
}

// reasonOf is the reason a scripted refusal carries, from its row's set.
var reasonOf = map[errcode.Code]string{"job_running": "running", "auth_bad_request": "name"}

// driveFixture serves fixtureTable with every collaborator scripted.
type driveFixture struct {
	api     *httpwire.API
	catalog *httpwire.Catalog
	store   *memStore
	log     *logSink
	release chan struct{}
	version string // the document's Wire-Version
}

func (f *driveFixture) refuse(w http.ResponseWriter, r *http.Request, code errcode.Code) {
	f.catalog.WriteError(w, r, &httpwire.Error{Code: code, Reason: reasonOf[code], RetryAfter: retryOf(code)})
}

func retryOf(code errcode.Code) time.Duration {
	if code == "held_limit" || code == "rate_limited" {
		return 5 * time.Second
	}
	return 0
}

type driveGuard struct{ f *driveFixture }

func (driveGuard) MayRead(ctx context.Context, p httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	return fixtureGuard{}.MayRead(ctx, p, reads)
}

func (driveGuard) PersonOf(p httpwire.Principal) string { return p.Credential() }

func (driveGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	if code := r.Header.Get(hGuard); code != "" {
		e := &httpwire.Error{Code: errcode.Code(code), Reason: reasonOf[errcode.Code(code)], RetryAfter: retryOf(errcode.Code(code))}
		return httpwire.Refuse(httpwire.Anonymous(), e, `Cookie realm="fixture"`)
	}
	if a.Class == httpwire.Public {
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	}
	return httpwire.Admitted(r.Context(), drivePrincipal(r), "session")
}

func (driveGuard) Codes(a httpwire.Access) []errcode.Code { return driveCodes(a) }

// driveCodes are the drive guard's codes: the fixture guard's, and one that it
// answers after it counted the attempt.
func driveCodes(a httpwire.Access) []errcode.Code {
	if a.Class == httpwire.Public {
		return nil
	}
	return append(guardCodes(a), "attempts_spent")
}

func driveCatalog(t testing.TB) *httpwire.Catalog {
	t.Helper()
	return fixtureCatalog(t, attemptsSpent())
}

// attemptsSpent is a code that is answered before any slot is read and whose
// answer path had an effect.
func attemptsSpent() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{"attempts_spent": {Status: http.StatusForbidden, Remediation: "Wait a day, then sign in again.", PreLookup: true}}
}

func (driveGuard) Person(ctx context.Context, _ string) error {
	if code, _ := ctx.Value(personAnswer{}).(string); code != "" {
		return &httpwire.Error{Code: errcode.Code(code)}
	}
	return nil
}

type personAnswer struct{}

// handlerError is what a JSON handler returns for its Handler-Answer.
func (f *driveFixture) handlerError(r string) error {
	switch r {
	case "":
		return nil
	case "block":
		<-f.release
		return nil
	case "stray":
		return errStray
	case "ErrJobMissing":
		return errJobMissing
	case "ErrRunMissing":
		return errRunMissing
	}
	return &httpwire.Error{Code: errcode.Code(r), Reason: reasonOf[errcode.Code(r)]}
}

type handlerAnswer struct{}

func answerOf(ctx context.Context) string { s, _ := ctx.Value(handlerAnswer{}).(string); return s }

func newDrive(t *testing.T) *driveFixture { t.Helper(); return newDriveWith(t, nil) }

// newDriveWith is newDrive with edit applied to the table first.
func newDriveWith(t *testing.T, edit func(tb *httpwire.Table)) *driveFixture {
	t.Helper()
	f := &driveFixture{release: make(chan struct{}), version: "1.0"}
	c := newCase(t)
	c.tb.Catalog = driveCatalog(t)
	if edit != nil {
		edit(c.tb)
	}
	f.catalog = c.tb.Catalog
	archivePublic := row(c.tb, "archive.export").Access.Class == httpwire.Public
	big := strings.Repeat("x", 2<<10)
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, call httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
		if _, _, err := call.OpenCursor(nil); err != nil {
			return httpwire.List[job]{}, err
		}
		return httpwire.List[job]{}, f.handlerError(answerOf(ctx))
	})
	c.binds["job.get"] = httpwire.Bind("job.get", func(ctx context.Context, _ httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{ID: "one"}, f.handlerError(answerOf(ctx))
	})
	c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(ctx context.Context, c httpwire.Call[noP, noQ, startRequest, noH]) (job, error) {
		if c.Body.Kind == "big" {
			_, _, tooLarge := httpwire.KeepAnswer(ctx, job{ID: big}, nil)
			return job{}, tooLarge
		}
		return keepJSON(ctx, f.store, job{ID: "new"}, keepRefusal(ctx, f.store, f.handlerError(answerOf(ctx))))
	})
	c.binds["settings.save"] = httpwire.Bind("settings.save", func(ctx context.Context, _ httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
		return httpwire.None{}, f.handlerError(answerOf(ctx))
	})
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerOf(r.Context()) == "panic" {
			panic("archive failed")
		}
		if !archivePublic {
			if err := httpwire.RequirePerson(r.Context(), "accounts_archive"); err != nil {
				e, _ := err.(*httpwire.Error)
				f.catalog.WriteError(w, r, e)
				return
			}
		}
		if scripted(w, r, answerOf(r.Context())) {
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	}))
	c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch code := answerOf(r.Context()); code {
		case "":
		case "panic":
			panic("stream failed")
		default:
			if !scripted(w, r, code) {
				f.refuse(w, r, errcode.Code(code))
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	c.binds["auth.sso"] = bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerOf(r.Context()) == "sign-out" {
			httpwire.SetAccountHint(r.Context(), "")
		}
		http.Redirect(w, r, "/signed-in", http.StatusFound)
	}))
	c.binds["events.wait"] = httpwire.Bind("events.wait", func(ctx context.Context, _ httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
		return httpwire.Answer(http.StatusNoContent, nudge{}), f.handlerError(answerOf(ctx))
	})
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{Burst: 1, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	c.opts["guard"] = httpwire.WithGuard(driveGuard{f})
	c.opts["keyRate"] = httpwire.WithKeyRate(limiter)
	c.opts["hold"] = httpwire.WithHold(func(r *http.Request) (func(), *httpwire.Error) {
		if code := errcode.Code(r.Header.Get(hHold)); code != "" {
			return nil, &httpwire.Error{Code: code, Reason: reasonOf[code], RetryAfter: retryOf(code)}
		}
		return nil, nil
	})
	c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{
		Below:   func(v string) bool { return v == "0" },
		Message: "install a newer client",
	})
	f.store = newMemStore()
	c.opts["idempotency"] = httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: f.store, MaxAnswer: 1 << 10})
	f.log = &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(f.log))
	api := c.mustBuild(t)
	httpwire.SetKeyedCaps(api, 1, 10_000)
	f.api = api
	return f
}

// ServeHTTP hands the scripted Person-Answer and Handler-Answer to the
// guard and the handlers through the request's context. A request naming
// no Wire-Version names the document's, so a Keyed write reaches its row,
// and a session's write naming no Account-Expect names the guard's hint
// unless it sends No-Expect.
func (f *driveFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Values("Wire-Version") == nil {
		r.Header.Set("Wire-Version", f.version)
	}
	ctx := context.WithValue(r.Context(), personAnswer{}, r.Header.Get(hPerson))
	ctx = context.WithValue(ctx, handlerAnswer{}, r.Header.Get(hHandler))
	expectSession(r)
	f.api.ServeHTTP(w, r.WithContext(ctx))
}

// rowTarget is a request a row's pattern routes, with the body its decode
// accepts.
type rowTarget struct {
	method, path, body string
	header             []string
}

var driveTargets = map[string]rowTarget{
	"jobs.list":      {http.MethodGet, "/api/jobs", "", nil},
	"job.get":        {http.MethodGet, "/api/jobs/a", "", nil},
	"jobs.start":     {http.MethodPost, "/api/jobs", `{"kind":"a"}`, []string{"Idempotency-Key", testKey("k")}},
	"settings.save":  {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}},
	"archive.export": {http.MethodPost, "/api/archive/export", "", nil},
	"events.wait":    {http.MethodGet, "/api/events/wait", "", nil},
	"live.stream":    {http.MethodGet, "/api/stream", "", nil},
	"auth.sso":       {http.MethodGet, "/api/sso", "", nil},
}

// notDriven are the codes of a row's union this drive cannot draw, each
// with why the union still holds it.
var notDriven = map[string]map[errcode.Code]string{
	"*": {
		"host_not_allowed":         "httpserver's host check answers it in front of the API",
		"loopback_only":            "httpserver's LoopbackOnly answers it in front of the API",
		"non_canonical_path":       "httpserver's CanonicalPaths answers it in front of the API",
		"auth_https_required":      gateAnswers,
		"forwarded_proto_required": gateAnswers,
		"cross_origin_refused":     gateAnswers,
	},
	"jobs.start": {
		"internal_error": "a Keyed row settles every fault after its handler ran as outcome_unknown; the code is every row's",
	},
	"auth.sso": {
		"internal_error": "a Public Redirect row's handler writes its own answer and no credential is read; the code is every row's",
	},
	"jobs.list": {
		"sealing_key_unavailable": "a List read answers it only when its sealer holds no key, which the drive's API's always holds; TestAKeylessSealerAnswersSealingKeyUnavailable and TestAKeyLostBeforeOpenCursorAnswersSealingKeyUnavailable draw it",
	},
}

const gateAnswers = "httpserver's gate answers it in front of the API"

// drove records the codes each row answered.
type drove struct {
	t     *testing.T
	f     *driveFixture
	union map[string][]errcode.Code
	seen  map[string]map[errcode.Code]bool
}

// send answers one request to row and checks the refusal is want, that
// want is in the row's union and that the envelope carries the catalog's
// status for it.
func (d *drove) send(row string, want errcode.Code, edit func(*rowTarget)) {
	d.t.Helper()
	tg := driveTargets[row]
	tg.header = slices.Clone(tg.header)
	if edit != nil {
		edit(&tg)
	}
	rec := answer(d.f, request(tg.method, tg.path, tg.body, tg.header...))
	d.check(row, want, rec)
}

func (d *drove) check(row string, want errcode.Code, rec *httptest.ResponseRecorder) {
	d.t.Helper()
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		d.t.Errorf("%s, want %s: answer %d is not the envelope (%v): %q", row, want, rec.Code, err, rec.Body)
		return
	}
	spec, ok := d.f.catalog.Lookup(env.Code)
	if env.Code != want || !ok || rec.Code != spec.Status {
		d.t.Errorf("%s answered %d %s, want %s at the catalog's status", row, rec.Code, env.Code, want)
	}
	if !slices.Contains(d.union[row], env.Code) {
		d.t.Errorf("%s answered %s, which is not in its union %v", row, env.Code, d.union[row])
	}
	if d.seen[row] == nil {
		d.seen[row] = map[errcode.Code]bool{}
	}
	d.seen[row][env.Code] = true
}

func header(kv ...string) func(*rowTarget) {
	return func(tg *rowTarget) { tg.header = append(tg.header, kv...) }
}

func TestEveryRefusalPathAnswersInsideTheRowsUnion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, rows := driveAll(t)
		for _, ep := range rows {
			skip := maps.Clone(notDriven["*"])
			maps.Copy(skip, notDriven[ep.Name])
			for _, code := range ep.Errors {
				_, skipped := skip[code]
				switch {
				case skipped && d.seen[ep.Name][code]:
					t.Errorf("%s answered %s, which the drive lists as not reachable", ep.Name, code)
				case !skipped && !d.seen[ep.Name][code]:
					t.Errorf("%s never answered %s of its union", ep.Name, code)
				}
			}
			for code := range skip {
				if !slices.Contains(ep.Errors, code) {
					t.Errorf("%s lists %s as not reachable, but its union lacks it", ep.Name, code)
				}
			}
		}
	})
}

// ownRows are tb's rows but those of its live lists, whose handlers are
// httpwire's and take no script.
func ownRows(tb *httpwire.Table) []httpwire.Endpoint {
	return slices.DeleteFunc(slices.Clone(tb.Endpoints), func(ep httpwire.Endpoint) bool { return strings.HasPrefix(ep.Name, "lists.") })
}

// driveAll sends every scripted refusal to every row of a fresh drive,
// answering what each row answered and the rows.
func driveAll(t *testing.T) (*drove, []httpwire.Endpoint) {
	t.Helper()
	f := newDrive(t)
	tb := f.api.Table()
	d := &drove{t: t, f: f, union: map[string][]errcode.Code{}, seen: map[string]map[errcode.Code]bool{}}
	rows := ownRows(tb)
	for _, ep := range rows {
		d.union[ep.Name] = ep.Errors
	}
	if len(rows) != len(driveTargets) {
		t.Fatalf("the drive has %d targets for %d rows", len(driveTargets), len(rows))
	}
	for _, ep := range rows {
		driveEveryRow(d, ep)
	}
	driveRowFeatures(d)
	return d, rows
}

// drawAll is every code the drive draws from any row.
func drawAll(t *testing.T) map[errcode.Code]bool {
	t.Helper()
	drawn := map[errcode.Code]bool{}
	synctest.Test(t, func(t *testing.T) {
		d, _ := driveAll(t)
		for _, codes := range d.seen {
			maps.Copy(drawn, codes)
		}
	})
	return drawn
}

// driveEveryRow draws the codes every row may answer, from the router, the
// floor, the guard and the binder's write checks; the wiring faults it
// plants before the handler (an ungated write, a guard code off its Codes)
// answer internal_not_run.
func driveEveryRow(d *drove, ep httpwire.Endpoint) {
	tg := driveTargets[ep.Name]
	write := tg.method != http.MethodGet
	d.send(ep.Name, "method_not_allowed", func(tg *rowTarget) { tg.method = http.MethodDelete })
	d.send(ep.Name, "not_found", func(tg *rowTarget) { tg.path += "/x/y" })
	d.send(ep.Name, "upgrade_required", header("Client-Version", "0"))
	if write {
		d.send(ep.Name, "wire_mismatch", header("Wire-Version", "other"))
	}
	if write {
		d.send(ep.Name, "internal_not_run", header("Ungated", "1"))
	}
	for _, code := range driveCodes(ep.Access) {
		d.send(ep.Name, code, header(hGuard, string(code)))
	}
	d.send(ep.Name, "internal_not_run", header(hGuard, "wire_mismatch"))
	if ep.Access.Class != httpwire.Public {
		d.send(ep.Name, "account_mismatch", header("Account-Expect", `"b3RoZXJvdGhlcm90aGVyb3"`))
	}
	if !ep.Keyed {
		d.send(ep.Name, "idempotency_key_unsupported", header("Idempotency-Key", testKey("k")))
	}
	if ep.Access.Class != httpwire.Public {
		d.send(ep.Name, "internal_not_run", header(hHint, "anon"))
	}
}

// driveRowFeatures draws the codes each row's own features bring.
func driveRowFeatures(d *drove) {
	d.send("jobs.list", "internal_error", header(hHandler, "stray"))
	d.send("settings.save", "internal_error", header(hHandler, "stray"))
	d.send("events.wait", "internal_error", header(hHandler, "stray"))
	d.send("archive.export", "internal_error", header(hHandler, "panic"))
	d.send("live.stream", "internal_error", header(hHandler, "panic"))
	d.send("live.stream", "held_limit", header(hGuard, "held_limit"))
	d.send("jobs.list", "bad_query", func(tg *rowTarget) { tg.path += "?state=" + strings.Repeat("s", 17) })
	d.send("jobs.list", "cursor_invalid", func(tg *rowTarget) { tg.path += "?cursor=AAAA" })
	d.send("job.get", "invalid_path", func(tg *rowTarget) { tg.path = "/api/jobs/" + strings.Repeat("i", 65) })
	d.send("job.get", "not_found", func(tg *rowTarget) { tg.path = "/api/jobs/%2E%2E" })
	d.send("job.get", "job_missing", header(hHandler, "ErrJobMissing"))
	d.send("job.get", "job_missing", header(hHandler, "ErrRunMissing"))
	d.send("job.get", "internal_error", header(hHandler, "stray"))

	d.send("settings.save", "unsupported_media_type", func(tg *rowTarget) { tg.header = append(tg.header, "Content-Type", "text/plain") })
	d.send("settings.save", "bad_body", func(tg *rowTarget) { tg.body = `{` })
	d.send("settings.save", "invalid_body", func(tg *rowTarget) { tg.body = `{"name":1}` })
	d.send("settings.save", "body_too_large", func(tg *rowTarget) { tg.body = `{"name":"` + strings.Repeat("n", 64<<10) + `"}` })
	d.send("settings.save", "if_match_required", func(tg *rowTarget) { tg.header = nil })
	d.send("settings.save", "if_match_invalid", func(tg *rowTarget) { tg.header = []string{"If-Match", `W/"7"`} })
	d.send("settings.save", "stale_version", header(hHandler, "stale_version"))
	d.send("settings.save", "person_required", header(hGuard, "person_required"))

	d.send("archive.export", "person_required", header(hPerson, "person_required"))
	d.send("archive.export", "auth_recent_auth_required", header(hPerson, "auth_recent_auth_required"))

	d.send("events.wait", "held_limit", header(hHold, "held_limit"))

	tg := driveTargets["archive.export"]
	r10 := request(tg.method, tg.path, tg.body, tg.header...)
	r10.Proto, r10.ProtoMinor = "HTTP/1.0", 0
	d.check("archive.export", "http11_required", answer(d.f, r10))

	driveKeyed(d)
}

// driveKeyed draws a Keyed write's codes; a credential has one Keyed
// request in flight at a time and the store keeps at most 1 KiB of an
// answer.
func driveKeyed(d *drove) {
	const row = "jobs.start"
	d.send(row, "unsupported_media_type", func(tg *rowTarget) {
		tg.header = append(tg.header, "Content-Type", "application/x-www-form-urlencoded")
	})
	d.send(row, "bad_body", func(tg *rowTarget) { tg.body = `{` })
	d.send(row, "invalid_body", func(tg *rowTarget) { tg.body = `{"kind":1}` })
	d.send(row, "body_too_large", func(tg *rowTarget) { tg.body = `{"kind":"` + strings.Repeat("k", 64<<10) + `"}` })
	d.send(row, "job_running", func(tg *rowTarget) {
		tg.header = []string{"Idempotency-Key", testKey("busy"), hHandler, "job_running", hCred, "s:busy"}
	})
	d.send(row, "idempotency_key_required", func(tg *rowTarget) { tg.header = nil })
	d.send(row, "idempotency_key_invalid", func(tg *rowTarget) { tg.header = []string{"Idempotency-Key", "k"} })

	answer(d.f, request(http.MethodPost, "/api/jobs", `{"kind":"a"}`, "Idempotency-Key", testKey("r"), hCred, "s:reused"))
	d.send(row, "idempotency_key_reused", func(tg *rowTarget) {
		tg.body, tg.header = `{"kind":"b"}`, []string{"Idempotency-Key", testKey("r"), hCred, "s:reused"}
	})

	seeded := func(key string, a httpwire.KeptAnswer) func(*rowTarget) {
		d.f.store.put(httpwire.IdempotencyKey{Row: row, Key: strings.Trim(testKey(key), `"`)}, a)
		return func(tg *rowTarget) { tg.header = []string{"Idempotency-Key", testKey(key), hCred, "s:seeded"} }
	}
	seeded("other", httpwire.KeptAnswer{Status: http.StatusAccepted, Expires: time.Now().Add(time.Hour), Credential: sessionSum("s:seeded")})
	d.send(row, "idempotency_credential_changed", func(tg *rowTarget) {
		tg.header = []string{"Idempotency-Key", testKey("other"), hCred, "s:another"}
	})

	down := strings.Trim(testKey("down"), `"`)
	d.f.store.setHook(func(ctx context.Context, key string) {
		if key == down {
			<-ctx.Done()
		}
	})
	d.send(row, "store_unavailable", func(tg *rowTarget) {
		tg.header = []string{"Idempotency-Key", testKey("down"), hCred, "s:down"}
	})
	d.f.store.setHook(nil)

	big := func(tg *rowTarget) {
		tg.body, tg.header = `{"kind":"big"}`, []string{"Idempotency-Key", testKey("b"), hCred, "s:big"}
	}
	d.send(row, "internal_not_run", big)
	d.send(row, "outcome_unknown", func(tg *rowTarget) {
		tg.header = []string{"Idempotency-Key", testKey("lib"), hHandler, "idempotency_in_flight", hCred, "s:lib"}
	})

	answer(d.f, request(http.MethodPost, "/api/jobs", `{"kind":"a"}`, "Idempotency-Key", testKey("k"), hKey, "key-1", hCred, "k:1"))
	d.send(row, "rate_limited", header(hKey, "key-1", hCred, "k:1"))

	claim := request(http.MethodPost, "/api/jobs", `{"kind":"a"}`, "Idempotency-Key", testKey("w"), hCred, "s:wait", hHandler, "block")
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- answer(d.f, claim) }()
	synctest.Wait()
	// s:wait is at its cap of one, so another credential meets the claim.
	d.send(row, "idempotency_in_flight", func(tg *rowTarget) {
		tg.header = []string{"Idempotency-Key", testKey("w"), hCred, "s:inflight", hHandler, "block"}
	})
	d.send(row, "idempotency_store_full", func(tg *rowTarget) { tg.header = []string{"Idempotency-Key", testKey("2"), hCred, "s:wait"} })
	close(d.f.release)
	if rec := <-done; rec.Code != http.StatusAccepted {
		d.t.Errorf("the blocked claimant answered %d %s, want its run's answer", rec.Code, rec.Body)
	}
}

func TestListRowRefusalsAreInItsUnion(t *testing.T) {
	s := newPageStore(t, 3)
	var union []errcode.Code
	for _, ep := range s.api.Table().Endpoints {
		if ep.Name == "items.list" {
			union = ep.Errors
		}
	}
	for target, want := range map[string]errcode.Code{
		withCursor("/api/items", "AAAA"):             "cursor_invalid",
		"/api/items?kind=" + strings.Repeat("k", 17): "bad_query",
	} {
		rec := s.get(target, "session a 1")
		env := envelopeOf(t, rec)
		if env.Code != want || !slices.Contains(union, env.Code) {
			t.Errorf("%s answered %s, want %s inside the union %v", target, env.Code, want, union)
		}
	}
}
