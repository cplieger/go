package httpwire_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

type toast struct {
	ID string `json:"id"`
}

var errToastGone = errors.New("toast gone")

// toastAdapter is a toasthttp-shaped adapter: a read row, a write row its
// owner answers toast_gone on, its code, an app event and a per-account
// topic family.
func toastAdapter() *httpwire.Adapter {
	owner := &httpwire.Owner{
		Name: "toasts", Sentinels: map[string]error{"ErrToastGone": errToastGone},
		Codes: []httpwire.OwnerCode{{Err: errToastGone, Code: "toast_gone"}},
	}
	return &httpwire.Adapter{
		Name:  "toasthttp",
		Specs: map[errcode.Code]httpwire.Spec{"toast_gone": {Status: http.StatusNotFound, Remediation: "Read the toasts again."}},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "toasts.all", Method: http.MethodGet, Path: "/toasts/all", Summary: "List toasts", Description: "Lists the toasts.",
				Response: reflect.TypeFor[[]toast](), Access: session, Adapter: "toasthttp",
			},
			{
				Name: "toasts.mark_seen", Method: http.MethodPost, Path: "/toasts/mark-seen", Summary: "Mark seen", Description: "Marks the toasts seen.",
				Access: session, Codes: []errcode.Code{"toast_gone"}, Adapter: "toasthttp",
			},
		},
		Bindings: []httpwire.Binding{
			httpwire.Bind("toasts.all", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) ([]toast, error) {
				return []toast{{ID: "t1"}}, nil
			}),
			httpwire.Bind("toasts.mark_seen", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
				return httpwire.None{}, errToastGone
			}),
		},
		Owners: []*httpwire.Owner{owner},
		Topics: []httpwire.Topic{{Name: "toasts", PerReceiver: true}},
		Events: []httpwire.Event{{Name: "toast", Data: reflect.TypeFor[toast]()}},
		SessionTopics: func(p httpwire.Principal) []string {
			return []string{"toasts:" + p.Credential()}
		},
	}
}

// mountToasts lists a in tb, mounting both of its rows.
func mountToasts(tb *httpwire.Table, a *httpwire.Adapter) {
	tb.Adapters = append(tb.Adapters, httpwire.AdapterUse{Adapter: a, Mount: []string{"toasts.all", "toasts.mark_seen"}})
}

// Derive refuses each fault of an adapter's listing, naming the adapter.
func TestAdapterDerive(t *testing.T) {
	long := strings.Repeat("t", 129)
	other := func(name string, topics ...httpwire.Topic) httpwire.AdapterUse {
		return httpwire.AdapterUse{Adapter: &httpwire.Adapter{Name: name, Topics: topics}}
	}
	// reader is adapter name mounting its one GET row, named row.
	reader := func(name, row string) httpwire.AdapterUse {
		return httpwire.AdapterUse{Mount: []string{row}, Adapter: &httpwire.Adapter{
			Name: name,
			Endpoints: []httpwire.Endpoint{{
				Name: row, Method: http.MethodGet, Path: "/" + name, Summary: "Read", Description: "Reads it.",
				Response: reflect.TypeFor[toast](), Access: session, Adapter: name,
			}},
			Bindings: []httpwire.Binding{httpwire.Bind(row, func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (toast, error) {
				return toast{}, nil
			})},
		}}
	}
	for name, tc := range map[string]struct {
		edit func(tb *httpwire.Table, u *httpwire.AdapterUse)
		want string // "" derives
	}{
		"both rows mounted":  {edit: func(*httpwire.Table, *httpwire.AdapterUse) {}},
		"a nil Adapter":      {edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter = nil }, want: "Adapters[0] has no Adapter"},
		"a name off grammar": {edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Name = "Toast" }, want: `adapter "Toast": the name is not ^[a-z][a-z0-9_]{0,31}$`},
		"listed twice": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				tb.Adapters = append(tb.Adapters, httpwire.AdapterUse{Adapter: tb.Adapters[0].Adapter, Mount: tb.Adapters[0].Mount})
			},
			want: `adapter "toasthttp" is listed twice`,
		},
		"Mount naming no row": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Mount = append(u.Mount, "toasts.gone") },
			want: `adapter "toasthttp": Mount names "toasts.gone", which is not one of its rows`,
		},
		"Skip naming no row": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Skip = []string{"toasts.gone"} },
			want: `adapter "toasthttp": Skip names "toasts.gone", which is not one of its rows`,
		},
		"a row in Mount and Skip": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Skip = []string{"toasts.all"} },
			want: `adapter "toasthttp": row "toasts.all" is in both Mount and Skip`,
		},
		"Mount listing a row twice": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Mount = append(u.Mount, "toasts.all") },
			want: `adapter "toasthttp": Mount lists "toasts.all" twice`,
		},
		"Skip listing a row twice": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Mount, u.Skip = []string{"toasts.all"}, []string{"toasts.mark_seen", "toasts.mark_seen"}
			},
			want: `adapter "toasthttp": Skip lists "toasts.mark_seen" twice`,
		},
		"a row neither mounted nor skipped": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Mount = []string{"toasts.all"} },
			want: `adapter "toasthttp": row "toasts.mark_seen" is neither mounted nor skipped`,
		},
		"a binding naming no row": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Bindings = append(u.Adapter.Bindings, httpwire.BindStream("toasts.gone", http.NotFoundHandler()))
			},
			want: `adapter "toasthttp": binding "toasts.gone" names no row of the adapter`,
		},
		"a row with no binding": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Bindings = u.Adapter.Bindings[:1] },
			want: `adapter "toasthttp": row "toasts.mark_seen" has no binding`,
		},
		"a row bound twice": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Bindings = append(u.Adapter.Bindings, u.Adapter.Bindings[0])
			},
			want: `adapter "toasthttp": row "toasts.all" is bound twice`,
		},
		"an empty topic name": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Topics = []httpwire.Topic{{Name: ""}} },
			want: `adapter "toasthttp": Topics[0] is "", which is not a topic name: sse.ValidTopic refuses it or it holds ':'`,
		},
		"a topic name with a space": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Topics = []httpwire.Topic{{Name: "to asts"}}
			},
			want: `adapter "toasthttp": Topics[0] is "to asts", which is not a topic name`,
		},
		"a topic name with a colon": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Topics = []httpwire.Topic{{Name: "toasts:x"}}
			},
			want: `adapter "toasthttp": Topics[0] is "toasts:x", which is not a topic name`,
		},
		"a 129-byte topic name": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Topics = []httpwire.Topic{{Name: long}} },
			want: `adapter "toasthttp": Topics[0] is "` + long + `", which is not a topic name`,
		},
		"a topic declared twice in one adapter, whatever its flags": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Topics = []httpwire.Topic{{Name: "toasts"}, {Name: "toasts", PerReceiver: true}}
			},
			want: `adapter "toasthttp": topic "toasts" is declared twice`,
		},
		"a topic two adapters declare": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				tb.Adapters = []httpwire.AdapterUse{other("a", httpwire.Topic{Name: "toasts"}), other("b", httpwire.Topic{Name: "toasts", PerReceiver: true})}
			},
			want: `topic "toasts" is declared by adapters "a" and "b"`,
		},
		"SessionTopics with no Topics": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Topics = nil },
			want: `adapter "toasthttp": SessionTopics is set and Topics declares no topic, so every topic it answers would be dropped`,
		},
		"Topics with no SessionTopics": {edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.SessionTopics = nil }},
		"a code NewCatalog's sets give": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Specs["job_missing"] = httpwire.Spec{Status: http.StatusNotFound, Remediation: "Fix it."}
			},
			want: `code "job_missing" is given by NewCatalog's sets and adapter "toasthttp"`,
		},
		"a code two adapters give": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				b := other("b")
				b.Adapter.Specs = map[errcode.Code]httpwire.Spec{"toast_gone": {Status: http.StatusGone, Remediation: "Gone."}}
				tb.Adapters = append(tb.Adapters, b)
			},
			want: `code "toast_gone" is given by adapters "toasthttp" and "b"`,
		},
		"a code NewCatalog would refuse": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) {
				u.Adapter.Specs["toast_odd"] = httpwire.Spec{Status: http.StatusOK, Remediation: "Fine."}
			},
			want: `adapter "toasthttp": code "toast_odd": status 200 is not an error status`,
		},
		"an adapter row named like an app row": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				ep := *row(tb, "job.get")
				ep.Name, ep.Path = "toasts.all", "/mine/{id}"
				tb.Endpoints = append(tb.Endpoints, ep)
			},
			want: `row "toasts.all" (adapter "toasthttp"): the name is used twice`,
		},
		"two adapters mounting one row name": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				tb.Adapters = []httpwire.AdapterUse{reader("a", "x.get"), reader("b", "x.get")}
			},
			want: `row "x.get" (adapter "b"): the name is used twice, also by row "x.get" (adapter "a")`,
		},
		"two adapters mounting distinct row names": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) {
				tb.Adapters = []httpwire.AdapterUse{reader("a", "x.get"), reader("b", "y.get")}
			},
		},
		"a library row naming another adapter": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Endpoints[1].Adapter = "jobhttp" },
			want: `adapter "toasthttp": row "toasts.mark_seen" carries Adapter "jobhttp", not the adapter's name`,
		},
		"a library row naming no adapter": {
			edit: func(_ *httpwire.Table, u *httpwire.AdapterUse) { u.Adapter.Endpoints[0].Adapter = "" },
			want: `adapter "toasthttp": row "toasts.all" carries Adapter "", not the adapter's name`,
		},
		"a table row naming an adapter the table does not list": {
			edit: func(tb *httpwire.Table, _ *httpwire.AdapterUse) { row(tb, "job.get").Adapter = "x" },
			want: `row "job.get" carries adapter "x", which the table's Adapters do not list: mount the adapter's rows through an AdapterUse`,
		},
		"a copied row its AdapterUse skips": {
			edit: func(tb *httpwire.Table, u *httpwire.AdapterUse) {
				u.Mount, u.Skip = []string{"toasts.all"}, []string{"toasts.mark_seen"}
				tb.Endpoints = append(tb.Endpoints, u.Adapter.Endpoints[1])
			},
			want: `row "toasts.mark_seen" of adapter "toasthttp" is already among the table's rows: an adapter's rows come only from its AdapterUse`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			mountToasts(tb, toastAdapter())
			tc.edit(tb, &tb.Adapters[0])
			_, err := httpwire.Derive(described(tb), guardCodes)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Derive = %v, want the table", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Derive = %v, want a refusal holding %q", err, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		use  httpwire.AdapterUse
		want string
	}{
		"a derived table with adapter rows": {
			use:  httpwire.AdapterUse{Mount: []string{"toasts.all", "toasts.mark_seen"}},
			want: `row "toasts.all" of adapter "toasthttp" is already among the table's rows: an adapter's rows come only from its AdapterUse`,
		},
		"a derived table whose adapter skips every row": {
			use:  httpwire.AdapterUse{Skip: []string{"toasts.all", "toasts.mark_seen"}},
			want: `the catalog already holds code "toast_gone" of adapter "toasthttp": pass the table Derive was given, not its result`,
		},
	} {
		t.Run("Derive of "+name, func(t *testing.T) {
			tb := fixtureTable(t)
			u := tc.use
			u.Adapter = toastAdapter()
			tb.Adapters = []httpwire.AdapterUse{u}
			d, err := httpwire.Derive(described(tb), guardCodes)
			if err != nil {
				t.Fatalf("Derive: %v", err)
			}
			if _, err := httpwire.Derive(described(d), guardCodes); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Derive of the derived table = %v, want a refusal holding %q", err, tc.want)
			}
			if _, err := httpwire.Derive(described(d), guardCodes); err != nil && strings.Contains(err.Error(), "declared twice") {
				t.Errorf("Derive of the derived table folded it again: %v", err)
			}
		})
	}
}

// An adapter listed on a product table and an admin table serves each
// table's selection through its own bindings, its code lands in each
// derived catalog with its provenance, and its owner answers on the
// table's rows.
func TestAdapterServes(t *testing.T) {
	a := toastAdapter()
	product := newCase(t)
	mountToasts(product.tb, a)
	admin := newCase(t)
	admin.tb.Adapters = []httpwire.AdapterUse{{Adapter: a, Mount: []string{"toasts.mark_seen"}, Skip: []string{"toasts.all"}}}
	papi, aapi := product.mustBuild(t), admin.mustBuild(t)

	t.Run("a mounted row answers through the adapter's binding", func(t *testing.T) {
		rec := serve(papi, http.MethodGet, "/api/toasts/all", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"t1"`) {
			t.Errorf("GET /api/toasts/all = %d %s, want 200 with the adapter's toast", rec.Code, rec.Body)
		}
	})
	t.Run("a skipped row is not served", func(t *testing.T) {
		if rec := serve(aapi, http.MethodGet, "/api/toasts/all", ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET /api/toasts/all on the admin table = %d, want 404", rec.Code)
		}
	})
	t.Run("the adapter's owner answers its code on each table", func(t *testing.T) {
		for name, api := range map[string]*httpwire.API{"product": papi, "admin": aapi} {
			rec := serveSession(api, http.MethodPost, "/api/toasts/mark-seen", "")
			if env := envelopeOf(t, rec); rec.Code != http.StatusNotFound || env.Code != "toast_gone" {
				t.Errorf("%s: POST /api/toasts/mark-seen = %d %s, want 404 toast_gone", name, rec.Code, env.Code)
			}
		}
	})
	t.Run("the code's provenance is in each derived catalog only", func(t *testing.T) {
		for name, api := range map[string]*httpwire.API{"product": papi, "admin": aapi} {
			c := api.Table().Catalog
			if _, ok := c.Lookup("toast_gone"); !ok || c.Adapter("toast_gone") != "toasthttp" {
				t.Errorf("%s: toast_gone in the derived catalog %v, adapter %q, want it with toasthttp", name, ok, c.Adapter("toast_gone"))
			}
			if got := c.Adapter("job_missing"); got != "" {
				t.Errorf("%s: job_missing's adapter %q, want none", name, got)
			}
		}
		if _, ok := product.tb.Catalog.Lookup("toast_gone"); ok {
			t.Error("the base catalog holds the adapter's code")
		}
	})
	t.Run("each row names the adapter that brought it", func(t *testing.T) {
		for _, ep := range papi.Table().Endpoints {
			want := ""
			if strings.HasPrefix(ep.Name, "toasts.") {
				want = "toasthttp"
			}
			if ep.Adapter != want {
				t.Errorf("row %s: Adapter %q, want %q", ep.Name, ep.Adapter, want)
			}
		}
	})
	t.Run("an app binding naming an adapter row is refused", func(t *testing.T) {
		c := newCase(t)
		mountToasts(c.tb, toastAdapter())
		c.extra = []httpwire.Binding{toastAdapter().Bindings[0]}
		_, err := c.build()
		if want := `binding "toasts.all" names row "toasts.all", which adapter "toasthttp" binds`; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New = %v, want a refusal holding %q", err, want)
		}
	})
	t.Run("an adapter's rows copied in with no AdapterUse are refused", func(t *testing.T) {
		c := newCase(t)
		a := toastAdapter()
		c.tb.Endpoints = append(c.tb.Endpoints, a.Endpoints...)
		c.extra = a.Bindings
		_, err := c.build()
		for _, want := range []string{
			`row "toasts.all" carries adapter "toasthttp", which the table's Adapters do not list`,
			`row "toasts.mark_seen" carries adapter "toasthttp", which the table's Adapters do not list`,
		} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("New = %v, want a refusal holding %q", err, want)
			}
		}
	})
	t.Run("SessionTopics unions the adapters' grants for a session only", func(t *testing.T) {
		var calls atomic.Int64
		c := newCase(t)
		toasts := toastAdapter()
		toasts.SessionTopics = func(p httpwire.Principal) []string {
			calls.Add(1)
			return []string{"toasts:" + p.Credential(), "toasts:" + p.Credential()}
		}
		jobs := &httpwire.Adapter{Name: "jobhttp", Topics: []httpwire.Topic{{Name: "jobs"}}, SessionTopics: func(httpwire.Principal) []string {
			calls.Add(1)
			return []string{"jobs"}
		}}
		mountToasts(c.tb, toasts)
		c.tb.Adapters = append(c.tb.Adapters, httpwire.AdapterUse{Adapter: jobs})
		api := c.mustBuild(t)
		if got, want := api.SessionTopics(httpwire.SessionPrincipal("s1", hintA, nil)), []string{"toasts:s1", "jobs"}; !slices.Equal(got, want) {
			t.Errorf("SessionTopics(session) = %q, want %q", got, want)
		}
		calls.Store(0)
		if got := api.SessionTopics(httpwire.KeyPrincipal("k1", nil)); got != nil || calls.Load() != 0 {
			t.Errorf("SessionTopics(key) = %q after %d calls, want nil and none", got, calls.Load())
		}
	})
}

// eventsTable is a table of Session Stream rows named streams, with no
// change feed.
func eventsTable(t *testing.T, streams ...string) *httpwire.Table {
	t.Helper()
	tb := &httpwire.Table{Schemes: fixtureSchemes(), Prefix: "/api", Catalog: fixtureCatalog(t)}
	for _, name := range streams {
		tb.Endpoints = append(tb.Endpoints, httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: "/" + strings.ReplaceAll(name, ".", "/"), Summary: "Stream", Description: "Streams events.",
			Kind: httpwire.Stream, Access: session,
		})
	}
	return tb
}

// eventRows names each row of tb that sends the adapter's toast event.
func eventRows(tb *httpwire.Table) []string {
	var out []string
	for _, ep := range tb.Endpoints {
		if slices.ContainsFunc(ep.Events, func(e httpwire.Event) bool { return e.Name == "toast" }) {
			out = append(out, ep.Name)
		}
	}
	return out
}

// An adapter's Events fold into the Feed row, else the table's one Stream
// row; several Stream rows and no Feed row is refused, and a table with no
// Stream row leaves them out.
func TestAdapterEvents(t *testing.T) {
	toastStream := func(a *httpwire.Adapter) {
		a.Endpoints = append(a.Endpoints, httpwire.Endpoint{
			Name: "toasts.stream", Method: http.MethodGet, Path: "/toasts/stream", Summary: "Stream", Description: "Streams toasts.",
			Kind: httpwire.Stream, Access: session, Feed: true, Adapter: a.Name,
		})
		a.Bindings = append(a.Bindings, httpwire.BindStream("toasts.stream", http.NotFoundHandler()))
	}
	for name, tc := range map[string]struct {
		table func(t *testing.T) *httpwire.Table
		use   func(a *httpwire.Adapter) httpwire.AdapterUse
		rows  []string
		want  string
	}{
		"a product table's Feed row": {
			table: func(t *testing.T) *httpwire.Table {
				tb := fixtureTable(t)
				row(tb, "live.stream").Feed = true
				return tb
			},
			rows: []string{"live.stream"},
		},
		"a feedless admin table mounting plain rows": {
			table: func(t *testing.T) *httpwire.Table { return eventsTable(t) },
		},
		"the adapter's own Stream row as the Feed": {
			table: func(t *testing.T) *httpwire.Table {
				tb := eventsTable(t, "live.stream")
				tb.Sources = []httpwire.FeedSource{{Name: "toasts"}}
				return tb
			},
			use: func(a *httpwire.Adapter) httpwire.AdapterUse {
				toastStream(a)
				return httpwire.AdapterUse{Adapter: a, Mount: []string{"toasts.all", "toasts.mark_seen", "toasts.stream"}}
			},
			rows: []string{"toasts.stream"},
		},
		"a manade-shaped table's one Stream row": {
			table: func(t *testing.T) *httpwire.Table { return eventsTable(t, "events.stream") },
			rows:  []string{"events.stream"},
		},
		"two Stream rows and no Feed row": {
			table: func(t *testing.T) *httpwire.Table { return eventsTable(t, "events.stream", "live.stream") },
			want:  `adapter "toasthttp" declares Events, and the table has several Stream rows and no Feed row to send them`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := tc.table(t)
			a := toastAdapter()
			if tc.use != nil {
				tb.Adapters = []httpwire.AdapterUse{tc.use(a)}
			} else {
				mountToasts(tb, a)
			}
			d, err := httpwire.Derive(described(tb), guardCodes)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("Derive = %v, want a refusal holding %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Derive: %v", err)
			}
			if got := eventRows(d); !slices.Equal(got, tc.rows) {
				t.Errorf("the toast event is on rows %q, want %q", got, tc.rows)
			}
		})
	}
}

// Topic.Grants: a fixed family grants exactly its Name, a per-receiver one
// Name, ':' and a non-empty id within sse.ValidTopic's grammar, and an
// invalid Name grants nothing (sse/scope.go ValidTopic: 1 to 128 bytes of
// printable ASCII but '"' and '\').
func TestTopicGrants(t *testing.T) {
	fixed := httpwire.Topic{Name: "toasts"}
	per := httpwire.Topic{Name: "toasts", PerReceiver: true}
	for name, tc := range map[string]struct {
		family httpwire.Topic
		topic  string
		want   bool
	}{
		"fixed, its name":                      {fixed, "toasts", true},
		"fixed, a receiver's topic":            {fixed, "toasts:1", false},
		"per-receiver, an id":                  {per, "toasts:42", true},
		"per-receiver, an id holding a colon":  {per, "toasts:a:b", true},
		"per-receiver, no id":                  {per, "toasts", false},
		"per-receiver, the name and colon":     {per, "toasts:", false},
		"per-receiver, an id with a space":     {per, "toasts:a b", false},
		"per-receiver, an id with a quote":     {per, `toasts:"x"`, false},
		"per-receiver, 129 bytes":              {per, "toasts:" + strings.Repeat("x", 122), false},
		"per-receiver, a longer name's topic":  {httpwire.Topic{Name: "toast", PerReceiver: true}, "toasts:1", false},
		"fixed, a longer name":                 {httpwire.Topic{Name: "toast"}, "toasts", false},
		"a name with a space grants nothing":   {httpwire.Topic{Name: "to asts"}, "to asts", false},
		"a name with a colon grants nothing":   {httpwire.Topic{Name: "toasts:x"}, "toasts:x", false},
		"a per-receiver name with a colon too": {httpwire.Topic{Name: "toasts:x", PerReceiver: true}, "toasts:x:1", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.family.Grants(tc.topic); got != tc.want {
				t.Errorf("%+v.Grants(%q) = %v, want %v", tc.family, tc.topic, got, tc.want)
			}
		})
	}
}

// API.SessionTopics keeps each answer one of its adapter's families grants,
// once, and drops the others, logging the adapter and the failed family
// but never the answer.
func TestAdapterSessionTopics(t *testing.T) {
	c := newCase(t)
	a := toastAdapter()
	a.SessionTopics = func(httpwire.Principal) []string {
		return []string{"toasts:42", "toasts:42", "toasts:acct 7", "jobs"}
	}
	mountToasts(c.tb, a)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	api := c.mustBuild(t)
	if got, want := api.SessionTopics(httpwire.SessionPrincipal("s1", hintA, nil)), []string{"toasts:42"}; !slices.Equal(got, want) {
		t.Errorf("SessionTopics = %q, want %q", got, want)
	}
	var dropped []string
	for _, l := range sink.all() {
		if strings.Contains(l, "SessionTopics") {
			dropped = append(dropped, l)
		}
	}
	if len(dropped) != 2 {
		t.Fatalf("%d drop lines, want 2: %q", len(dropped), dropped)
	}
	if !sink.has("ERROR", "adapter=toasthttp", "family=toasts") {
		t.Errorf("no Error line naming the adapter and the family: %q", dropped)
	}
	if !slices.ContainsFunc(dropped, func(l string) bool {
		return strings.HasPrefix(l, "ERROR ") && strings.Contains(l, "adapter=toasthttp") && !strings.Contains(l, "family=")
	}) {
		t.Errorf("no Error line for the undeclared family without a family: %q", dropped)
	}
	for _, l := range dropped {
		if strings.Contains(l, "acct") || strings.Contains(l, "jobs") {
			t.Errorf("a drop line holds the answer: %q", l)
		}
	}
}
