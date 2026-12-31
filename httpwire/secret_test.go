package httpwire_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	shortKey struct{ httpwire.Secret }
	mailbox  struct {
		Host label    `json:"host"`
		Pass shortKey `json:"pass,omitzero"`
	}
)

func (shortKey) Bytes() (lo, hi int) { return 0, 8 }

func TestASecretIsReadAndNeverShown(t *testing.T) {
	var got mailbox
	tb := &httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
		Name: "mail.set", Method: http.MethodPost, Path: "/mail/set", Summary: "Set the mail", Description: "Sets the mail.",
		Request: reflect.TypeFor[mailbox](), Access: public,
	}}}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("mail.set", func(_ context.Context, c httpwire.Call[noP, noQ, mailbox, noH]) (httpwire.None, error) {
			got = c.Body
			return httpwire.None{}, nil
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatal(err)
	}
	send := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, request(http.MethodPost, "/api/mail/set", body))
		return rec
	}
	if rec := send(`{"host":"a","pass":"tr0ub4"}`); rec.Code != http.StatusNoContent || got.Pass.Reveal() != "tr0ub4" {
		t.Errorf("%d %s, and the handler got %q", rec.Code, rec.Body, got.Pass.Reveal())
	}
	if s := fmt.Sprintf("%v %+v %#v %s", got, got, got, got.Pass); strings.Contains(s, "tr0ub4") {
		t.Errorf("printed: %s", s)
	}
	if rec := send(`{"host":"a"}`); rec.Code != http.StatusNoContent || !got.Pass.IsZero() {
		t.Errorf("left out: %d %s", rec.Code, rec.Body)
	}
	if rec := send(`{"host":"a","pass":"far too long"}`); codeOf(t, rec) != "invalid_body" || strings.Contains(rec.Body.String(), "far too") {
		t.Errorf("too long: %d %s, want invalid_body without the text", rec.Code, rec.Body)
	}
}

// The guard hears of each row whose request can hold a secret, so it can keep one off a
// connection that anybody reads.
func TestTheGuardKnowsWhichRowsTakeASecret(t *testing.T) {
	type (
		inside struct {
			Mail *mailbox `json:"mail,omitempty"`
		}
		plain struct {
			Host string `json:"host"`
		}
		header struct {
			Token httpwire.Secret `header:"X-Token"`
		}
	)
	row := func(name string, edit func(*httpwire.Endpoint)) httpwire.Endpoint {
		area, _, _ := strings.Cut(name, ".")
		ep := httpwire.Endpoint{Name: name, Method: http.MethodPost, Path: "/" + area + "/set", Summary: "Set it", Description: "Sets it.", Access: public}
		edit(&ep)
		return ep
	}
	derived, err := httpwire.Derive(described(&httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{
		row("mail.set", func(ep *httpwire.Endpoint) { ep.Request, ep.Check = reflect.TypeFor[mailbox](), true }),
		row("nested.set", func(ep *httpwire.Endpoint) { ep.Request = reflect.TypeFor[inside]() }),
		row("header.set", func(ep *httpwire.Endpoint) { ep.Headers = reflect.TypeFor[header]() }),
		row("plain.set", func(ep *httpwire.Endpoint) { ep.Request, ep.Check = reflect.TypeFor[plain](), true }),
		row("byhand.set", func(ep *httpwire.Endpoint) { ep.Access.TakesSecret = true }),
		row("nothing.set", func(*httpwire.Endpoint) {}),
	}}), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"mail.set": true, "mail.set.check": true, "nested.set": true, "header.set": true, "plain.set": false, "plain.set.check": false, "byhand.set": true, "nothing.set": false}
	for i := range derived.Endpoints {
		ep := &derived.Endpoints[i]
		if takes, is := want[ep.Name]; is && ep.Access.TakesSecret != takes {
			t.Errorf("%s takes a secret: %v, want %v", ep.Name, ep.Access.TakesSecret, takes)
		}
		delete(want, ep.Name)
	}
	if len(want) != 0 {
		t.Errorf("no row %v", want)
	}
}

func TestDeriveRefusesASecretInAnAnswer(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"in an answer": {func(tb *httpwire.Table) {
			tb.Endpoints = append(tb.Endpoints, httpwire.Endpoint{Name: "mail.get", Method: http.MethodGet, Path: "/mail", Summary: "Read", Description: "Read.", Response: reflect.TypeFor[mailbox](), Access: public})
		}, []string{`"mail.get"`, "is a Secret, which is read from a request and never answered"}},
	})
}

// A stored secret and one that is typed are never compared: one that was
// sent counts as changed, also when it is the same.
func TestAFindingThatRestsOnASecret(t *testing.T) {
	stored := mailbox{Host: "a", Pass: shortKey{httpwire.NewSecret("old")}}
	rule := func(f *httpwire.Findings, _ mailbox) { f.Refuse("host", "in_the_open", "host", "pass") }
	for name, tc := range map[string]struct {
		pass  string
		stand map[string]errcode.Code
	}{"left out": {"", nil}, "the same": {"old", map[string]errcode.Code{"host": "in_the_open"}}, "another": {"new", map[string]errcode.Code{"host": "in_the_open"}}} {
		sent := mailbox{Host: "a", Pass: shortKey{httpwire.NewSecret(tc.pass)}}
		if got := fields(t, httpwire.FindingsOf(t.Context(), &stored, sent, rule).Refusal()); !reflect.DeepEqual(got, tc.stand) {
			t.Errorf("%s: refused %v, want %v", name, got, tc.stand)
		}
	}
}
