package httpwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

type (
	// jobOffers is what can be done with a job.
	jobOffers struct {
		Start httpwire.Offer[startOffer]    `offer:"jobs.start"`
		Save  httpwire.Offer[httpwire.None] `offer:"settings.save"`
	}
	startOffer struct {
		httpwire.OfferEnds

		Modes []string `json:"modes"`
	}
	offeredJob struct {
		ID     string                     `json:"id"`
		Offers httpwire.Offers[jobOffers] `json:"offers,omitzero"`
	}
	askingQuery struct {
		httpwire.Page
		httpwire.AskOffers
	}
)

// offersAPI binds job.get to a job whose two rules answered start and save,
// and jobs.list to a list of it. jobs.start can also answer
// setup_incomplete, for an *incompleteError, and store_unavailable.
func offersAPI(t *testing.T, start httpwire.Offer[startOffer], save httpwire.Offer[httpwire.None]) (*httpwire.API, *logSink) {
	t.Helper()
	c := newCase(t)
	c.tb.Catalog = fixtureCatalog(t, ownerSpecs(), map[errcode.Code]httpwire.Spec{
		"upstream_down": {Status: http.StatusBadGateway, Remediation: "Wait."}, "host_gone": {Status: http.StatusGone, Remediation: "Pick another."},
	})
	c.tb.Owners = []*httpwire.Owner{{
		Name: "hosts", Sentinels: map[string]error{"ErrDown": errTableDown, "ErrGone": errTableGone},
		Codes: []httpwire.OwnerCode{{Err: errTableGone, Code: "host_gone"}, {Err: errTableDown, Code: "upstream_down"}},
	}}
	setup := typedOwner([]httpwire.OwnerCode{{Type: incompleteType, Code: "setup_incomplete", Answer: func(err error, _ time.Time) *httpwire.Error {
		return &httpwire.Error{Code: "setup_incomplete", Detail: incompleteDetail{Missing: err.(*incompleteError).Missing}}
	}}})
	row(c.tb, "jobs.start").Owners = append(row(c.tb, "jobs.start").Owners, setup)
	get, list := row(c.tb, "job.get"), row(c.tb, "jobs.list")
	get.Response, get.Owners = reflect.TypeFor[offeredJob](), append(get.Owners, storeOwner())
	list.Query, list.Response = reflect.TypeFor[askingQuery](), reflect.TypeFor[httpwire.List[offeredJob]]()
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	fill := func(ctx context.Context) (offeredJob, error) {
		offers, err := httpwire.OffersOf(ctx, jobOffers{Start: start, Save: save})
		return offeredJob{ID: "one", Offers: offers}, err
	}
	c.binds["job.get"] = httpwire.Bind("job.get", func(ctx context.Context, _ httpwire.Call[jobParams, noQ, noB, noH]) (offeredJob, error) {
		return fill(ctx)
	})
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, call httpwire.Call[noP, askingQuery, noB, noH]) (httpwire.List[offeredJob], error) {
		one := offeredJob{ID: "one"}
		if call.Query.Offers {
			var err error
			if one, err = fill(ctx); err != nil {
				return httpwire.List[offeredJob]{}, err
			}
		}
		return httpwire.List[offeredJob]{Items: []offeredJob{one}, Total: 1}, nil
	})
	return c.mustBuild(t), sink
}

// errTableDown is a failure the table maps and jobs.start does not list, and
// errTableGone a refusal of that kind.
var (
	errTableDown = errors.New("host down")
	errTableGone = errors.New("host gone")
)

var (
	canStart = httpwire.OfferOf(startOffer{Modes: []string{"fast"}}, nil)
	canSave  = httpwire.OfferOf(httpwire.None{}, nil)
)

// refusedStart is the start rule's refusal err.
func refusedStart(err error) httpwire.Offer[startOffer] { return httpwire.OfferOf(startOffer{}, err) }

// A thing lists each call its rules leave open, with what the call needs,
// and each one they refuse with the refusal the call itself would answer.
func TestOffersSayWhatTheCallsWouldAnswer(t *testing.T) {
	until := time.Date(2026, 12, 27, 14, 15, 0, 0, time.UTC)
	const save = `{"call":"settings.save"}`
	for name, tc := range map[string]struct {
		start httpwire.Offer[startOffer]
		want  string
		log   string
	}{
		"open":                             {canStart, `[{"call":"jobs.start","modes":["fast"]},` + save + `]`, ""},
		"refused with a reason":            {refusedStart(&httpwire.Error{Code: "job_running", Reason: "running", Message: "One runs."}), `[{"call":"jobs.start","blocked":"job_running","reason":"running"},` + save + `]`, ""},
		"refused through the call's owner": {refusedStart(fmt.Errorf("boot: %w", &incompleteError{Missing: []string{"admin"}})), `[{"call":"jobs.start","blocked":"setup_incomplete","detail":{"missing":["admin"]}},` + save + `]`, ""},
		"nothing to do":                    {refusedStart(fmt.Errorf("it runs for them: %w", httpwire.ErrNotOffered)), `[` + save + `]`, ""},
		"never made":                       {httpwire.Offer[startOffer]{}, `[` + save + `]`, "httpwire.offer.unset"},
		"open until a known time":          {httpwire.OfferOf(startOffer{Modes: []string{}, At: until, Code: "job_running"}, nil), `[{"call":"jobs.start","blocked_from":"2026-12-27T14:15:00Z","blocked":"job_running","modes":[]},` + save + `]`, ""},
		"ending with no code":              {httpwire.OfferOf(startOffer{At: until}, nil), `[` + save + `]`, "httpwire.offer.end_invalid"},
		"ending with a foreign code":       {httpwire.OfferOf(startOffer{At: until, Code: "job_missing"}, nil), `[` + save + `]`, "httpwire.offer.end_invalid"},
		"ending with a code of the binder": {httpwire.OfferOf(startOffer{At: until, Code: "invalid_body"}, nil), `[` + save + `]`, "httpwire.offer.end_invalid"},
		"refused with a code of another":   {refusedStart(&httpwire.Error{Code: "job_missing"}), `[` + save + `]`, "httpwire.offer.code_undeclared"},
		"refused with a detail of another": {refusedStart(&httpwire.Error{Code: "job_running", Detail: incompleteDetail{}}), `[` + save + `]`, "httpwire.offer.refusal_invalid"},
		"refused with a field of nothing":  {refusedStart(&httpwire.Error{Code: "job_running", Fields: []errcode.Field{{Path: "x", Code: "nope"}}}), `[` + save + `]`, "httpwire.offer.refusal_invalid"},
		"refused as the guard would":       {refusedStart(&httpwire.Error{Code: "rate_limited"}), `[` + save + `]`, "httpwire.offer.code_reserved"},
		"refused with a sign-in":           {refusedStart(&httpwire.Error{Code: "auth_required"}), `[` + save + `]`, "httpwire.offer.code_reserved"},
	} {
		t.Run(name, func(t *testing.T) {
			api, sink := offersAPI(t, tc.start, canSave)
			want := `{"id":"one","offers":` + tc.want + `}`
			if rec := serveSession(api, http.MethodGet, "/api/jobs/one", ""); rec.Code != http.StatusOK || !jsonSame(t, rec.Body.Bytes(), []byte(want)) {
				t.Errorf("answered %d %s, want 200 %s", rec.Code, rec.Body, want)
			}
			if logged := sink.has("ERROR", "row=jobs.start"); logged != (tc.log != "") || tc.log != "" && !sink.has("ERROR", tc.log, "row=jobs.start") {
				t.Errorf("logged %v, want %q", sink.all(), tc.log)
			}
		})
	}
}

// typedRule refuses nothing, in a nil *Error that is an error all the same.
func typedRule() (startOffer, *httpwire.Error) { return startOffer{}, nil }

// Where every call is left out the list is there and empty, which says that
// nothing can be done.
func TestOffersOfAThingWithNothingToDo(t *testing.T) {
	api, _ := offersAPI(t, refusedStart(httpwire.ErrNotOffered), httpwire.OfferOf(httpwire.None{}, httpwire.ErrNotOffered))
	if rec := serveSession(api, http.MethodGet, "/api/jobs/one", ""); !jsonSame(t, rec.Body.Bytes(), []byte(`{"id":"one","offers":[]}`)) {
		t.Errorf("answered %s, want an empty list", rec.Body)
	}
}

// What a rule could not find out is a failure of the read, never a button
// that is missing or a reason nobody can act on.
func TestOffersPassOnWhatIsNoRefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		start httpwire.Offer[startOffer]
		code  errcode.Code
	}{
		"an error of nobody's":                    {refusedStart(errors.New("no such column")), httpwire.CodeInternalError},
		"a store that cannot be read":             {refusedStart(errStoreClosed), "store_unavailable"},
		"a failure its call has no code for":      {refusedStart(&httpwire.Error{Code: "upstream_down"}), httpwire.CodeInternalError},
		"a failure of the table outside the call": {refusedStart(errTableDown), httpwire.CodeInternalError},
		"a refusal that is a nil *Error":          {httpwire.OfferOf(typedRule()), httpwire.CodeInternalError},
		"a failure beside a refusal of nobody's":  {refusedStart(fmt.Errorf("%w: %w", &httpwire.Error{Code: "host_gone"}, errTableDown)), httpwire.CodeInternalError},
		"a failure beside a refusal of the table": {refusedStart(errors.Join(errTableGone, errTableDown)), httpwire.CodeInternalError},
		"a failure beside a call not offered":     {refusedStart(errors.Join(httpwire.ErrNotOffered, errors.New("no such column"))), httpwire.CodeInternalError},
	} {
		api, _ := offersAPI(t, tc.start, canSave)
		if rec := serveSession(api, http.MethodGet, "/api/jobs/one", ""); envelopeOf(t, rec).Code != tc.code {
			t.Errorf("%s: answered %d %s, want %s", name, rec.Code, rec.Body, tc.code)
		}
	}
}

// A list has its offers when it is asked for them, and else none.
func TestAListHasItsOffersWhenAsked(t *testing.T) {
	api, _ := offersAPI(t, canStart, canSave)
	for query, want := range map[string]string{
		"":              `{"id":"one"}`,
		"?offers=false": `{"id":"one"}`,
		"?offers=true":  `{"id":"one","offers":[{"call":"jobs.start","modes":["fast"]},{"call":"settings.save"}]}`,
	} {
		var list httpwire.List[json.RawMessage]
		rec := serveSession(api, http.MethodGet, "/api/jobs"+query, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || !jsonSame(t, list.Items[0], []byte(want)) {
			t.Errorf("%q answered %d %s, want the item %s", query, rec.Code, rec.Body, want)
		}
	}
}

// Offers that a handler forgot are named in the log: the page would show no
// button and nobody would know why.
func TestOffersNobodyFilledAreLogged(t *testing.T) {
	for name, tc := range map[string]struct {
		target string
		logs   bool
	}{
		"a thing by itself": {"/api/jobs/one", true},
		"a list":            {"/api/jobs?offers=true", false},
	} {
		c := newCase(t)
		get, list := row(c.tb, "job.get"), row(c.tb, "jobs.list")
		get.Response, list.Query, list.Response = reflect.TypeFor[offeredJob](), reflect.TypeFor[askingQuery](), reflect.TypeFor[httpwire.List[offeredJob]]()
		sink := &logSink{}
		c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
		c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (offeredJob, error) {
			return offeredJob{ID: "one"}, nil
		})
		c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, askingQuery, noB, noH]) (httpwire.List[offeredJob], error) {
			return httpwire.List[offeredJob]{Items: []offeredJob{{ID: "one"}}, Total: 1}, nil
		})
		if rec := serveSession(c.mustBuild(t), http.MethodGet, tc.target, ""); rec.Code != http.StatusOK || sink.has("ERROR", "httpwire.answer.offers_unfilled", "jobOffers") != tc.logs {
			t.Errorf("%s: answered %d, logged %v, want a line: %v", name, rec.Code, sink.all(), tc.logs)
		}
	}
}

// A Go client reads an answer's offers as the struct the server wrote them
// from, and passes over a call of a later version.
func TestOffersReadBack(t *testing.T) {
	var got offeredJob
	body := `{"id":"one","offers":[{"call":"jobs.start","blocked":"setup_incomplete","reason":"new","detail":{"missing":["admin"]}},{"call":"jobs.fly"},{"call":"settings.save"}]}`
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	offers, err := got.Offers.Read()
	if err != nil {
		t.Fatal(err)
	}
	why, blocked := offers.Start.Blocked()
	if _, open := offers.Start.Held(); open || !blocked || why.Code != "setup_incomplete" || why.Reason != "new" || string(why.Detail) != `{"missing":["admin"]}` {
		t.Errorf("start reads back as %+v (open %v, blocked %v)", why, open, blocked)
	}
	if _, open := offers.Save.Held(); !open {
		t.Error("save reads back as not open")
	}
	b, err := json.Marshal(got)
	if err != nil || !jsonSame(t, b, []byte(body)) {
		t.Errorf("written again as %s (%v)", b, err)
	}

	body = `[{"call":"jobs.start","modes":["slow"],"blocked":"job_running","blocked_from":"2026-12-27T14:15:00Z"}]`
	var ends httpwire.Offers[jobOffers]
	if err := json.Unmarshal([]byte(body), &ends); err != nil {
		t.Fatal(err)
	}
	offers, err = ends.Read()
	held, open := offers.Start.Held()
	if err != nil || !open || held.Code != "job_running" || held.At.Hour() != 14 || held.Modes[0] != "slow" {
		t.Errorf("an offer that ends reads back as %+v (open %v, %v)", held, open, err)
	}
	if _, open := offers.Save.Held(); open {
		t.Error("a call the answer does not name reads back as open")
	}
}

// Offers nobody filled are no empty list, which would say that nothing can
// be done.
func TestOffersNobodyFilledDoNotEncode(t *testing.T) {
	if b, err := json.Marshal(struct {
		Offers httpwire.Offers[jobOffers] `json:"offers"`
	}{}); err == nil {
		t.Errorf("encoded as %s, want an error", b)
	}
	if _, err := httpwire.OffersOf(t.Context(), jobOffers{}); err == nil {
		t.Error("OffersOf outside a request answered none, want an error")
	}
}

type (
	unknownOffers struct {
		Fly httpwire.Offer[httpwire.None] `offer:"jobs.fly"`
	}
	twiceOffers struct {
		One httpwire.Offer[httpwire.None] `offer:"jobs.start"`
		Two httpwire.Offer[httpwire.None] `offer:"jobs.start"`
	}
	untaggedOffers struct{ Start httpwire.Offer[httpwire.None] }
	plainOffers    struct {
		Start bool `offer:"jobs.start"`
	}
	namedOffers struct {
		Start httpwire.Offer[reasonHeld] `offer:"jobs.start"`
	}
	textOffers struct {
		Start httpwire.Offer[time.Time] `offer:"jobs.start"`
	}
	reasonHeld struct {
		Reason string `json:"reason"`
	}
	holding[S any] struct {
		Offers httpwire.Offers[S] `json:"offers,omitzero"`
	}
	keeping struct {
		Offers httpwire.Offers[jobOffers] `json:"offers"`
	}
	inMap struct {
		Each map[string]offeredJob `json:"each"`
	}
	pagedQuery struct{ httpwire.Page }
	namedEnds  struct {
		Until httpwire.OfferEnds `json:"until"`
	}
	casedName       struct{ Call string }
	oneOffer[T any] struct {
		Start httpwire.Offer[T] `offer:"jobs.start"`
	}
	// followOffer offers a job to follow, which has offers of its own.
	followOffer struct {
		Next holding[jobOffers] `json:"next"`
	}
	pointerOffers struct {
		Start *httpwire.Offer[httpwire.None] `offer:"jobs.start"`
	}
	pointed struct {
		Offers *httpwire.Offers[jobOffers] `json:"offers,omitempty"`
	}
	ownReader struct {
		Mode string `json:"mode"`
	}
	family struct {
		Null httpwire.Null[offeredJob] `json:"null"`
		Next *family                   `json:"next,omitempty"`
		Each []*family                 `json:"each,omitempty"`
		Kind label                     `json:"kind"`
		Case familyCase                `json:"case"`
		Late offeredJob                `json:"late,omitzero"`
	}
	familyCase struct {
		Kind string      `json:"kind"`
		Job  *offeredJob `json:"job,omitempty"`
		Name *label      `json:"name,omitempty"`
	}
	familyJob struct {
		Job offeredJob `json:"job"`
	}
	familyName struct {
		Name label `json:"name"`
	}
	bare struct {
		Offers jobOffers `json:"offers"`
	}
	embedded       struct{ httpwire.Offers[jobOffers] }
	embeddedBeside struct {
		*reasonHeld
		httpwire.Offers[jobOffers]
	}
	offerBeside struct {
		*reasonHeld
		httpwire.Offer[httpwire.None]
	}
	// hidden is a struct of no exported name that its holder embeds under a
	// JSON name, which encoding/json writes like any other member.
	hidden struct {
		Offers httpwire.Offers[jobOffers] `json:"offers,omitzero"`
	}
	holdsHidden struct {
		hidden `json:"job"`
	}
	holdsHiddenAt struct {
		*hidden `json:"job"`
	}
	holdsNull struct {
		httpwire.Null[offeredJob]
	}
	// rawJobCase is familyCase with its job as raw JSON.
	rawJobCase struct {
		Kind string          `json:"kind"`
		Job  json.RawMessage `json:"job,omitempty"`
		Name *label          `json:"name,omitempty"`
	}
	holdsPromoted struct {
		*Promoted
		ID string `json:"id"`
	}
	Promoted struct {
		Offers httpwire.Offers[jobOffers] `json:"offers,omitzero"`
	}
	// stubborn says itself, on a pointer receiver, that it is never zero.
	stubborn struct {
		Job offeredJob `json:"job"`
	}
	holdsStubborn struct {
		Maybe stubborn `json:"maybe,omitzero"`
	}
	// ends and asks embed httpwire's types under an alias with no exported name.
	ends        = httpwire.OfferEnds
	asks        = httpwire.AskOffers
	endingStart struct {
		ends
		Mode string `json:"mode"`
	}
	aliasQuery struct {
		httpwire.Page
		asks
	}
	variant struct {
		Kind label  `json:"kind"`
		Name *label `json:"name,omitempty"`
	}
	variantCase struct {
		Name label `json:"name"`
	}
)

func (*ownReader) UnmarshalJSON([]byte) error { return errors.New("no") }

func (familyCase) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"job": reflect.TypeFor[familyJob](), "name": reflect.TypeFor[familyName]()}
}

func (*stubborn) IsZero() bool { return false }

func (rawJobCase) Cases() (tag string, cases map[string]reflect.Type) { return familyCase{}.Cases() }

func (variant) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[variantCase]()}
}

func TestDeriveRefusesOffersThatCannotHold(t *testing.T) {
	get := func(resp reflect.Type) func(*httpwire.Table) {
		return edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = resp })
	}
	list := func(resp, query reflect.Type) func(*httpwire.Table) {
		return edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Response, ep.Query = resp, query })
	}
	listed, asking, paged := reflect.TypeFor[httpwire.List[offeredJob]](), reflect.TypeFor[askingQuery](), reflect.TypeFor[pagedQuery]()
	runRefusals(t, map[string]refusal{
		"a call that is no row":          {get(reflect.TypeFor[holding[unknownOffers]]()), []string{`"job.get"`, `offers "jobs.fly", which is no row`}},
		"a call offered twice":           {get(reflect.TypeFor[holding[twiceOffers]]()), []string{"offers jobs.start twice"}},
		"a field with no tag":            {get(reflect.TypeFor[holding[untaggedOffers]]()), []string{"field Start", "no exported Offer with an offer tag"}},
		"a field that is no Offer":       {get(reflect.TypeFor[holding[plainOffers]]()), []string{"field Start", "no exported Offer with an offer tag"}},
		"no field":                       {get(reflect.TypeFor[holding[struct{}]]()), []string{"no named struct with a field for each call"}},
		"a member of the offer's own":    {get(reflect.TypeFor[holding[namedOffers]]()), []string{`member "reason" is the offer's own`}},
		"an offer that holds a text":     {get(reflect.TypeFor[holding[textOffers]]()), []string{"not written and read as a struct's members"}},
		"an end under a name":            {get(reflect.TypeFor[holding[oneOffer[namedEnds]]]()), []string{`member "until" is an OfferEnds`}},
		"a member that reads as another": {get(reflect.TypeFor[holding[oneOffer[casedName]]]()), []string{`member "Call" is the offer's own`}},
		"an offer that holds a union":    {get(reflect.TypeFor[holding[oneOffer[variant]]]()), []string{"whose Cases an offer does not tell"}},
		"offers in what an offer holds":  {get(reflect.TypeFor[holding[oneOffer[followOffer]]]()), []string{"which has offers of its own"}},
		"an offer held by a pointer":     {get(reflect.TypeFor[holding[pointerOffers]]()), []string{"field Start", "no exported Offer with an offer tag"}},
		"offers held by a pointer":       {get(reflect.TypeFor[pointed]()), []string{"is held by a pointer"}},
		"offers that are the answer":     {get(reflect.TypeFor[httpwire.Offers[jobOffers]]()), []string{"is a whole answer"}},
		"an offer with its own reader":   {get(reflect.TypeFor[holding[oneOffer[ownReader]]]()), []string{"not written and read as a struct's members"}},
		"a struct with no name": {get(reflect.TypeFor[holding[struct {
			Start httpwire.Offer[httpwire.None] `offer:"jobs.start"`
		}]]()), []string{"no named struct with a field for each call"}},
		"offers with no Offers around":       {get(reflect.TypeFor[bare]()), []string{"is or embeds an httpwire.Offer outside an httpwire.Offers"}},
		"offers that are embedded":           {get(reflect.TypeFor[embedded]()), []string{"embeds an httpwire.Offers"}},
		"offers embedded beside a pointer":   {get(reflect.TypeFor[embeddedBeside]()), []string{"embeds an httpwire.Offers"}},
		"an offer embedded beside a pointer": {get(reflect.TypeFor[offerBeside]()), []string{"or embeds an httpwire.Offer outside"}},
		"an event that holds them": {edit("live.stream", func(ep *httpwire.Endpoint) {
			ep.Events = []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[offeredJob]()}}
		}), []string{`event "changed" holds an httpwire.Offers`}},
		"a list nobody can ask":          {list(listed, paged), []string{`"jobs.list"`, "embed httpwire.AskOffers"}},
		"a list below a member":          {get(reflect.TypeFor[inMap]()), []string{"embed httpwire.AskOffers"}},
		"a question with no answer":      {list(reflect.TypeFor[httpwire.List[job]](), asking), []string{"embeds httpwire.AskOffers and its answer lists nothing"}},
		"a list that always writes them": {list(reflect.TypeFor[httpwire.List[keeping]](), asking), []string{"no omitzero"}},
		"a request that holds them":      {edit("jobs.start", func(ep *httpwire.Endpoint) { ep.Request = reflect.TypeFor[offeredJob]() }), []string{"which only an answer carries"}},
	})
	for name, f := range map[string]func(*httpwire.Table){
		"a thing": get(reflect.TypeFor[offeredJob]()), "one with no omitzero": get(reflect.TypeFor[keeping]()), "a list that is asked": list(listed, asking),
	} {
		tb := fixtureTable(t)
		f(tb)
		if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
			t.Errorf("%s: Derive = %v", name, err)
		}
	}
}

// The test kit finds a forgotten Offers wherever an answer leaves one out, and
// only there, since it reads the finished JSON: in the case a union takes and
// in its raw member, never in a null or in what an omit option leaves out.
func TestUnfilledOffersAreFoundWhereTheyAreLeftOut(t *testing.T) {
	name := label("a")
	listed := httpwire.List[offeredJob]{Items: []offeredJob{{ID: "one"}}, Total: 1}
	for desc, tc := range map[string]struct {
		body  any
		asked bool
		want  bool
	}{
		"a thing":                                {offeredJob{}, false, true},
		"a list nobody asked":                    {listed, false, false},
		"a list that was asked":                  {listed, true, true},
		"an empty list that was asked":           {httpwire.List[offeredJob]{Items: []offeredJob{}}, true, false},
		"a map that was asked":                   {inMap{Each: map[string]offeredJob{"a": {}}}, true, true},
		"a null":                                 {family{}, false, false},
		"a value that is none":                   {family{Null: httpwire.Null[offeredJob]{Valid: true}}, false, true},
		"the case of a union":                    {family{Case: familyCase{Kind: "job", Job: &offeredJob{}}}, false, true},
		"another case of the union":              {family{Case: familyCase{Kind: "name", Name: &name}}, false, false},
		"a case held as raw JSON":                {rawJobCase{Kind: "job", Job: json.RawMessage(`{"id":"one"}`)}, false, true},
		"a thing its holder leaves out":          {family{Late: offeredJob{}}, false, false},
		"a thing its holder may leave out":       {family{Late: offeredJob{ID: "one"}}, false, true},
		"a thing that says itself it is no zero": {holdsStubborn{}, false, true},
		"in a struct of no exported name":        {holdsHidden{}, false, true},
		"behind a pointer to such a struct":      {holdsHiddenAt{&hidden{}}, false, true},
		"behind one that is nil":                 {holdsHiddenAt{}, false, false},
		"in a null that is embedded":             {holdsNull{httpwire.Null[offeredJob]{Valid: true}}, false, true},
		"behind an embedded pointer that is nil": {holdsPromoted{ID: "one"}, false, false},
		"in no value of it":                      {holdsNull{}, false, false},
	} {
		b, err := json.Marshal(tc.body)
		if err != nil {
			t.Fatalf("%s: %v", desc, err)
		}
		if got := wirelink.Unfilled(reflect.TypeOf(tc.body), b, tc.asked); (got != "") != tc.want {
			t.Errorf("%s: %s lacks %q, want one missing: %v", desc, b, got, tc.want)
		}
	}
}

// While the app runs, only an Offers that every answer of the type has is
// looked for, so no answer can be judged wrongly.
func TestForgottenOffersOfAThing(t *testing.T) {
	var filled offeredJob
	if err := json.Unmarshal([]byte(`{"id":"one","offers":[]}`), &filled); err != nil {
		t.Fatal(err)
	}
	for desc, tc := range map[string]struct {
		body any
		want bool
	}{
		"a thing":                           {offeredJob{}, true},
		"one that is filled":                {filled, false},
		"a thing in a thing":                {followOffer{}, true},
		"in a struct of no exported name":   {holdsHidden{}, true},
		"behind a pointer to such a struct": {holdsHiddenAt{&hidden{}}, false},
		"a thing its holder may leave out":  {family{Late: offeredJob{ID: "one"}}, false},
		"in a union":                        {familyCase{Kind: "job", Job: &offeredJob{}}, false},
		"in a null":                         {holdsNull{httpwire.Null[offeredJob]{Valid: true}}, false},
		"in a list":                         {httpwire.List[offeredJob]{Items: []offeredJob{{}}}, false},
		"no body":                           {nil, false},
	} {
		if got := httpwire.ForgottenOffers(tc.body); got != tc.want {
			t.Errorf("%s: %v, want %v", desc, got, tc.want)
		}
	}
}

// What an open offer holds may embed OfferEnds, and a Query AskOffers, under
// an alias whose name is not exported.
func TestOffersUnderAnAlias(t *testing.T) {
	c := newCase(t)
	get, list := row(c.tb, "job.get"), row(c.tb, "jobs.list")
	get.Response, list.Query, list.Response = reflect.TypeFor[holding[oneOffer[endingStart]]](), reflect.TypeFor[aliasQuery](), reflect.TypeFor[httpwire.List[offeredJob]]()
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	until := time.Date(2026, 12, 27, 14, 15, 0, 0, time.UTC)
	c.binds["job.get"] = httpwire.Bind("job.get", func(ctx context.Context, _ httpwire.Call[jobParams, noQ, noB, noH]) (holding[oneOffer[endingStart]], error) {
		offers, err := httpwire.OffersOf(ctx, oneOffer[endingStart]{Start: httpwire.OfferOf(endingStart{At: until, Code: "job_running", Mode: "fast"}, nil)})
		return holding[oneOffer[endingStart]]{Offers: offers}, err
	})
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, aliasQuery, noB, noH]) (httpwire.List[offeredJob], error) {
		return httpwire.List[offeredJob]{Items: []offeredJob{{ID: "one"}}, Total: 1}, nil
	})
	api := c.mustBuild(t)
	want := `{"offers":[{"call":"jobs.start","blocked_from":"2026-12-27T14:15:00Z","blocked":"job_running","mode":"fast"}]}`
	if rec := serveSession(api, http.MethodGet, "/api/jobs/one", ""); rec.Code != http.StatusOK || !jsonSame(t, rec.Body.Bytes(), []byte(want)) {
		t.Errorf("answered %d %s, want 200 %s", rec.Code, rec.Body, want)
	}
	if rec := serveSession(api, http.MethodGet, "/api/jobs?offers=true", ""); rec.Code != http.StatusOK {
		t.Errorf("answered %d %s and logged %v", rec.Code, rec.Body, sink.all())
	}
}

// An error's detail is no answer that says what can be done.
func TestNewCatalogRefusesOffersInADetail(t *testing.T) {
	_, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"gone": {Status: http.StatusGone, Remediation: "Read it again.", Detail: reflect.TypeFor[offeredJob]()}})
	if err == nil || !strings.Contains(err.Error(), "holds an httpwire.Offers") {
		t.Errorf("NewCatalog = %v, want the detail refused", err)
	}
}

// The codes that can block a call are its handler's own refusals.
func TestOfferCodes(t *testing.T) {
	tb := fixtureTable(t)
	d, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	if got := httpwire.OfferCodes(d, row(d, "jobs.start")); !slices.Contains(got, "job_running") || slices.ContainsFunc(got, func(c errcode.Code) bool {
		return slices.Contains([]errcode.Code{"internal_error", "store_unavailable", "auth_required", "rate_limited", "invalid_body"}, c)
	}) {
		t.Errorf("jobs.start can be blocked with %v, want job_running and none of the guard's, the binder's or the server's", got)
	}
}

// OfferRows says what a document states of each call, and nothing of a type
// that only holds or embeds an Offers.
func TestOfferRows(t *testing.T) {
	rows, err := httpwire.OfferRows(reflect.TypeFor[httpwire.Offers[jobOffers]]())
	want := []httpwire.OfferRow{
		{Field: "Start", Call: "jobs.start", Holds: reflect.TypeFor[startOffer]()},
		{Field: "Save", Call: "settings.save", Holds: reflect.TypeFor[httpwire.None]()},
	}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Errorf("OfferRows = %+v, %v, want %+v", rows, err, want)
	}
	for _, typ := range []reflect.Type{nil, reflect.TypeFor[offeredJob](), reflect.TypeFor[struct{ httpwire.Offers[jobOffers] }](), reflect.TypeFor[string]()} {
		if rows, err := httpwire.OfferRows(typ); rows != nil || err != nil {
			t.Errorf("OfferRows(%v) = %v, %v, want none", typ, rows, err)
		}
	}
	if _, err := httpwire.OfferRows(reflect.TypeFor[httpwire.Offers[twiceOffers]]()); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("OfferRows of a call offered twice = %v, want why", err)
	}
}
