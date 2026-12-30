package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

func TestNewAcceptsFixtureTable(t *testing.T) {
	api := newCase(t).mustBuild(t)
	want, err := httpwire.Derive(described(fixtureTable(t)), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	got := api.Table()
	for _, name := range []string{"jobs.list", "jobs.start", "events.wait", "auth.sso", "settings.save", "archive.export"} {
		if g, w := row(got, name).Errors, row(want, name).Errors; !slices.Equal(g, w) {
			t.Errorf("row %s Errors = %v, want Derive's %v", name, g, w)
		}
	}
	if got.MaxBody != 64<<10 {
		t.Errorf("MaxBody = %d, want the 64 KiB default", got.MaxBody)
	}
}

func TestTableAnswersACopy(t *testing.T) {
	api := newCase(t).mustBuild(t)
	first := api.Table()
	row(first, "jobs.start").Errors[0] = "changed"
	row(first, "jobs.start").Codes[0] = "changed"
	row(first, "job.get").Changes[0] = "changed"
	first.Endpoints[0].Name = "changed.name"
	again := api.Table()
	if c := row(again, "jobs.start").Errors[0]; c != "job_running" {
		t.Errorf("an edit of Table's Errors reached the API: %q", c)
	}
	if c := row(again, "jobs.start").Codes[0]; c != "job_running" {
		t.Errorf("an edit of Table's Codes reached the API: %q", c)
	}
	if c := row(again, "job.get").Changes[0]; c != "jobs" {
		t.Errorf("an edit of Table's Changes reached the API: %q", c)
	}
	if again.Endpoints[0].Name != "jobs.list" {
		t.Errorf("an edit of a row name reached the API: %q", again.Endpoints[0].Name)
	}
}

func TestNewPublicTableNeedsNoPrincipalOptions(t *testing.T) {
	c := newCase(t)
	c.tb.Endpoints = []httpwire.Endpoint{*row(c.tb, "auth.sso")}
	c.tb.ClientVersion = false
	c.tb.Schemes, c.tb.Lists = nil, httpwire.Access{}
	c.binds = map[string]httpwire.Binding{"auth.sso": c.binds["auth.sso"]}
	c.opts = map[string]httpwire.Option{"schema": httpwire.WithSchema(publicDoc(t))}
	if _, err := c.build(); err != nil {
		t.Fatalf("New of a Public table with only WithSchema: %v", err)
	}
}

func TestNewRefusesNilTable(t *testing.T) {
	if _, err := httpwire.New(nil, nil); err == nil {
		t.Fatal("New(nil) answered no error")
	}
}

type newRefusal struct {
	edit func(t *testing.T, c *apiCase)
	want []string
}

func runNewRefusals(t *testing.T, cases map[string]newRefusal) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			tc.edit(t, c)
			api, err := c.build()
			if err == nil {
				t.Fatalf("New accepted the table (api %v)", api != nil)
			}
			if api != nil {
				t.Error("New answered an API beside its error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not hold %q:\n%v", w, err)
				}
			}
		})
	}
}

func rawHandler() http.Handler { return http.NotFoundHandler() }

func TestNewRefusesBindings(t *testing.T) {
	runNewRefusals(t, map[string]newRefusal{
		"row with no binding": {func(_ *testing.T, c *apiCase) { delete(c.binds, "job.get") }, []string{`row "job.get" has no binding`}},
		"binding with no row": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.gone"] = bindHandler("jobs.gone", rawHandler())
		}, []string{`binding "jobs.gone" names no row`}},
		"zero Binding": {func(_ *testing.T, c *apiCase) { c.extra = append(c.extra, httpwire.Binding{}) }, []string{`binding "" names no row`}},
		"name bound twice": {func(_ *testing.T, c *apiCase) {
			c.extra = append(c.extra, bindHandler("auth.sso", rawHandler()))
		}, []string{`row "auth.sso" is bound twice`}},
		"nil handler": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.list"] = httpwire.Bind[noP, jobsQuery, noB, noH, httpwire.List[job]]("jobs.list", nil)
		}, []string{`binding "jobs.list" has a nil handler`}},
		"nil raw handler": {func(_ *testing.T, c *apiCase) {
			c.binds["auth.sso"] = bindHandler("auth.sso", nil)
		}, []string{`binding "auth.sso" has a nil handler`}},
		"nil stream handler": {func(_ *testing.T, c *apiCase) {
			c.binds["live.stream"] = httpwire.BindStream("live.stream", nil)
		}, []string{`binding "live.stream" has a nil handler`}},
		"raw binding on a JSON row": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.list"] = bindHandler("jobs.list", rawHandler())
		}, []string{`row "jobs.list" is a JSON row, bound with BindProducer; bind it with Bind`}},
		"stream binding on a JSON row": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.list"] = httpwire.BindStream("jobs.list", rawHandler())
		}, []string{`row "jobs.list" is a JSON row, bound with BindStream; bind it with Bind`}},
		"JSON binding on a Raw row": {func(_ *testing.T, c *apiCase) {
			c.binds["archive.export"] = httpwire.Bind("archive.export", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
				return httpwire.None{}, nil
			})
		}, []string{`row "archive.export" is a Raw row, bound with Bind; bind it with BindProducer`}},
		"stream binding on a Redirect row": {func(_ *testing.T, c *apiCase) {
			c.binds["auth.sso"] = httpwire.BindStream("auth.sso", rawHandler())
		}, []string{`row "auth.sso" is a Redirect row, bound with BindStream; bind it with BindProducer`}},
		"raw binding on a Stream row": {func(_ *testing.T, c *apiCase) {
			c.binds["live.stream"] = bindHandler("live.stream", rawHandler())
		}, []string{`row "live.stream" is a Stream row, bound with BindProducer; bind it with BindStream`}},
	})
}

func TestNewRefusesBindingTypes(t *testing.T) {
	runNewRefusals(t, map[string]newRefusal{
		"wrong P": {func(_ *testing.T, c *apiCase) {
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[otherBody, noQ, noB, noH]) (job, error) { return job{}, nil })
		}, []string{`row "job.get": the binding's P is httpwire_test.otherBody, but the row's Params is httpwire_test.jobParams`}},
		"P where the row has no Params": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[jobParams, jobsQuery, noB, noH]) (httpwire.List[job], error) {
				return httpwire.List[job]{}, nil
			})
		}, []string{`row "jobs.list": the binding's P is httpwire_test.jobParams, but the row's Params is none (httpwire.None)`}},
		"None where the row has Params": {func(_ *testing.T, c *apiCase) {
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (job, error) { return job{}, nil })
		}, []string{`row "job.get": the binding's P is httpwire.None, but the row's Params is httpwire_test.jobParams`}},
		"wrong Q": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, jobParams, noB, noH]) (httpwire.List[job], error) {
				return httpwire.List[job]{}, nil
			})
		}, []string{`row "jobs.list": the binding's Q is httpwire_test.jobParams, but the row's Query is httpwire_test.jobsQuery`}},
		"wrong B": {func(_ *testing.T, c *apiCase) {
			c.binds["jobs.start"] = httpwire.Bind("jobs.start", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (job, error) { return job{}, nil })
		}, []string{`row "jobs.start": the binding's B is httpwire_test.otherBody, but the row's Request is httpwire_test.startRequest`}},
		"wrong R": {func(_ *testing.T, c *apiCase) {
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (*job, error) { return nil, nil })
		}, []string{`row "job.get": the binding's R is *httpwire_test.job, but the row's Response is httpwire_test.job`}},
		"a body on a 204 row": {func(_ *testing.T, c *apiCase) {
			c.binds["settings.save"] = httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (job, error) { return job{}, nil })
		}, []string{`row "settings.save": the binding's R is httpwire_test.job, but the row's Response is none (httpwire.None)`}},
		"plain R on a row with Successes": {func(_ *testing.T, c *apiCase) {
			c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (nudge, error) { return nudge{}, nil })
		}, []string{`row "events.wait": the row declares Successes, so the binding's R is httpwire.Status[T] with T the row's body httpwire_test.nudge, not httpwire_test.nudge`}},
		"Status of another body on a one-status row": {func(_ *testing.T, c *apiCase) {
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (httpwire.Status[nudge], error) {
				return httpwire.Status[nudge]{}, nil
			})
		}, []string{`row "job.get": the binding's Status body is httpwire_test.nudge, but the row's Response is httpwire_test.job`}},
		"Status of another body": {func(_ *testing.T, c *apiCase) {
			c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[job], error) {
				return httpwire.Answer(http.StatusOK, job{}), nil
			})
		}, []string{`row "events.wait": the binding's Status body is httpwire_test.job, but the row's body is httpwire_test.nudge`}},
		"a type embedding Status is not a Status": {func(_ *testing.T, c *apiCase) {
			type wrapped struct{ httpwire.Status[nudge] }
			c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (wrapped, error) {
				return wrapped{}, nil
			})
		}, []string{`row "events.wait": the row declares Successes, so the binding's R is httpwire.Status[T]`}},
	})
}

func TestTwoBodyTypesRefused(t *testing.T) {
	c := newCase(t)
	row(c.tb, "events.wait").Successes = []httpwire.Success{
		{Status: http.StatusNoContent},
		{Status: http.StatusCreated, Response: reflect.TypeFor[otherBody]()},
	}
	_, err := c.build()
	if err == nil {
		t.Fatal("New accepted a row declaring two body types")
	}
	for _, w := range []string{`row "events.wait"`, "two body types", "httpwire_test.nudge", "httpwire_test.otherBody"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error does not hold %q:\n%v", w, err)
		}
	}
}

func TestNewRefusesMissingOptions(t *testing.T) {
	runNewRefusals(t, map[string]newRefusal{
		"no guard": {func(_ *testing.T, c *apiCase) { delete(c.opts, "guard") }, []string{
			`row "jobs.list" admits a Session class, which needs a guard: pass WithGuard to New, or the guard's Codes to Derive`,
		}},
		"no cursor owner": {func(_ *testing.T, c *apiCase) { delete(c.opts, "cursorOwner") }, []string{
			`row "jobs.list": a row whose class is not Public needs WithCursorOwner`,
		}},
		"no key rate": {func(_ *testing.T, c *apiCase) { delete(c.opts, "keyRate") }, []string{
			`row "jobs.start": a row whose class admits a key needs WithKeyRate`,
		}},
		"a key rate with no limiter": {func(_ *testing.T, c *apiCase) {
			c.opts["keyRate"] = httpwire.WithKeyRate(nil)
		}, []string{"WithKeyRate needs a limiter"}},
		"a key rate with a typed nil limiter": {func(_ *testing.T, c *apiCase) {
			c.opts["keyRate"] = httpwire.WithKeyRate((*httpserver.KeyedRateLimiter)(nil))
		}, []string{"WithKeyRate needs a limiter"}},
		"no client floor": {func(_ *testing.T, c *apiCase) { delete(c.opts, "floor") }, []string{
			"the table's ClientVersion needs WithClientFloor",
		}},
		"a client floor with no ClientVersion": {func(_ *testing.T, c *apiCase) { c.tb.ClientVersion = false }, []string{
			"WithClientFloor is set, but the table's ClientVersion is false",
		}},
		"a client floor with no Below": {func(_ *testing.T, c *apiCase) {
			c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{Message: "x"})
		}, []string{"WithClientFloor needs both Below and Message"}},
		"a client floor with an empty Message": {func(_ *testing.T, c *apiCase) {
			c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{Below: func(string) bool { return true }, Message: ""})
		}, []string{"WithClientFloor needs both Below and Message"}},
		"a client floor with a two-line Message": {func(_ *testing.T, c *apiCase) {
			c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{Below: func(string) bool { return true }, Message: "Run 2.0\ninstall it"})
		}, []string{"WithClientFloor: Message holds a line break or a control character"}},
		"a client floor with a Message past the envelope's bound": {func(_ *testing.T, c *apiCase) {
			c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{Below: func(string) bool { return true }, Message: strings.Repeat("x", 4097)})
		}, []string{"WithClientFloor: Message of 4097 bytes, over 4096"}},
		"a guard that cannot say who hears of a list": {func(_ *testing.T, c *apiCase) {
			c.opts["guard"] = httpwire.WithGuard(struct{ httpwire.Guard }{fixtureGuard{}})
		}, []string{`row "jobs.list": a read that names Changes and is not Public needs a guard that says who may hear of them (ListGuard)`}},
		"a binding of a row of the live lists": {func(_ *testing.T, c *apiCase) {
			c.extra = append(c.extra, httpwire.BindStream("lists.live", http.NotFoundHandler()))
		}, []string{`binding "lists.live": httpwire binds the rows of the live lists itself`}},
	})
}

// Only a row that is held needs WithHold; a Keyed row runs without one.
func TestWithHoldIsForHeldRows(t *testing.T) {
	for name, tc := range map[string]struct {
		held bool
		want string
	}{
		"a Held row":  {true, `row "events.wait": a Held row needs WithHold`},
		"a Keyed row": {false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			delete(c.opts, "hold")
			row(c.tb, "events.wait").Held = tc.held
			if !tc.held {
				c.tb.Endpoints = slices.DeleteFunc(c.tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Kind == httpwire.Stream })
				delete(c.binds, "live.stream")
				c.tb.Lists = httpwire.Access{}
				row(c.tb, "jobs.list").Changes, row(c.tb, "job.get").Changes = nil, nil
			}
			if !row(c.tb, "jobs.start").Keyed {
				t.Fatal("the fixture's jobs.start is not Keyed")
			}
			_, err := c.build()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("New refused the table: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error does not hold %q: %v", tc.want, err)
			}
		})
	}
}

func fixtureLimiter(t *testing.T) *httpserver.KeyedRateLimiter {
	t.Helper()
	l, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNewLastOptionWins(t *testing.T) {
	c := newCase(t)
	c.opts["zz-no-guard"] = httpwire.WithGuard(nil)
	_, err := c.build()
	if err == nil || !strings.Contains(err.Error(), "needs a guard: pass WithGuard") {
		t.Errorf("a later WithGuard(nil) did not clear the guard: %v", err)
	}
}

func TestNewRefusesTheDocument(t *testing.T) {
	runNewRefusals(t, map[string]newRefusal{
		"no schema": {func(_ *testing.T, c *apiCase) { delete(c.opts, "schema") }, []string{
			"New needs WithSchema: the table's committed OpenAPI document",
		}},
	})
}

// opOf answers the fixture document's operation at path and method.
func opOf(paths map[string]any, path, method string) map[string]any {
	return paths[path].(map[string]any)[method].(map[string]any)
}

func TestNewIncludesDeriveRefusals(t *testing.T) {
	runNewRefusals(t, map[string]newRefusal{
		"an empty Summary": {func(_ *testing.T, c *apiCase) { row(c.tb, "jobs.list").Summary = "" }, []string{`row "jobs.list": Summary is empty`}},
		"two rows on one pattern": {func(t *testing.T, c *apiCase) {
			dup := *row(c.tb, "job.get")
			dup.Name = "job.again.get"
			c.tb.Endpoints = append(c.tb.Endpoints, dup)
			c.binds["job.again.get"] = httpwire.Bind("job.again.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) { return job{}, nil })
		}, []string{`row "job.get" and row "job.again.get"`}},
	})
}

func TestNewListsEveryRefusalInOneError(t *testing.T) {
	c := newCase(t)
	delete(c.binds, "job.get")
	delete(c.opts, "guard")
	row(c.tb, "jobs.list").Summary = ""
	row(c.tb, "jobs.start").Codes = append(row(c.tb, "jobs.start").Codes, "invalid_path")
	_, err := c.build()
	if err == nil {
		t.Fatal("New accepted the table")
	}
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) || len(joined.Unwrap()) < 4 {
		t.Errorf("want one joined error of at least 4 refusals, got %v", err)
	}
	for _, w := range []string{
		`row "job.get" has no binding`, "needs a guard: pass WithGuard", `row "jobs.list": Summary is empty`,
		`row "jobs.start": the row's own code "invalid_path"`,
	} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error does not hold %q:\n%v", w, err)
		}
	}
}
