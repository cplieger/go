package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The TS half's test reads this file too, so both halves take the same
// texts and give one verdict.
func TestAPIVersionCorpus(t *testing.T) {
	b, err := os.ReadFile("web/testdata/versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Versions []struct {
			Text  string `json:"text"`
			Major int    `json:"major"`
			Minor int    `json:"minor"`
		} `json:"versions"`
		Serves []struct {
			Server string `json:"server"`
			Built  string `json:"built"`
			Serves bool   `json:"serves"`
		} `json:"serves"`
	}
	if err := json.Unmarshal(b, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Versions) == 0 || len(corpus.Serves) == 0 {
		t.Fatal("the corpus is empty")
	}
	for _, c := range corpus.Versions {
		want := httpwire.APIVersion{Major: c.Major, Minor: c.Minor}
		got, ok := httpwire.ParseAPIVersion(c.Text)
		if got != want || ok != (c.Major > 0) || ok && got.String() != c.Text {
			t.Errorf("ParseAPIVersion(%q) = %v, %v, want %v", c.Text, got, ok, want)
		}
	}
	for _, c := range corpus.Serves {
		server, ok := httpwire.ParseAPIVersion(c.Server)
		built, too := httpwire.ParseAPIVersion(c.Built)
		if !ok || !too || server.Serves(built) != c.Serves {
			t.Errorf("%s serves %s = %v, want %v", c.Server, c.Built, server.Serves(built), c.Serves)
		}
	}
}

func TestDeriveFillsAndHoldsTheVersion(t *testing.T) {
	tb := described(fixtureTable(t))
	d, err := httpwire.Derive(tb, guardCodes)
	if err != nil || d.Version != (httpwire.APIVersion{Major: 1}) {
		t.Fatalf("Derive = version %v, %v, want 1.0", d.Version, err)
	}
	for _, v := range []httpwire.APIVersion{{Minor: 3}, {Major: -1}, {Major: 1, Minor: -1}, {Major: 1_000_000}} {
		tb := described(fixtureTable(t))
		tb.Version = v
		if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), "the table's Version "+v.String()+" is outside 1.0 to 999999.999999") {
			t.Errorf("Derive with version %v = %v, want it refused", v, err)
		}
	}
}

// A program built for 3.4 writes to 3.4 and 3.5, whatever their texts say,
// and to no server that lacks something or means something else.
func TestAWriteRunsOnTheVersionsThatServeIt(t *testing.T) {
	otherTexts := httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`))
	for sent, runs := range map[string]bool{"": true, "3.4": true, "3.4 ": true, "3.0": true, "3.5": false, "2.9": false, "4.0": false, "e3b0c44298fc1c14": false} {
		t.Run(sent, func(t *testing.T) {
			c := newCase(t)
			if sent == "3.4 " {
				sent, c.opts["schema"] = "3.4", otherTexts
			}
			c.tb.Version = httpwire.APIVersion{Major: 3, Minor: 4}
			ran := false
			c.binds["settings.save"] = httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
				ran = true
				return httpwire.None{}, nil
			})
			var header []string
			if sent != "" {
				header = []string{"Wire-Version", sent}
			}
			rec := answer(c.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, append(header, "If-Match", fixtureIfMatch)...))
			if got := rec.Header().Get("Wire-Version"); got != "3.4" {
				t.Errorf("answered Wire-Version %q, want 3.4", got)
			}
			if refused := codeOf(t, rec) == "wire_mismatch"; ran != runs || refused == runs {
				t.Errorf("sent %q: answered %d %s, ran %v, want it run %v", sent, rec.Code, rec.Body, ran, runs)
			}
		})
	}
}

func versionTable() *httpwire.Table {
	tb := documentTable("/api")
	tb.Version = httpwire.APIVersion{Major: 3, Minor: 4}
	tb.Adapters = []httpwire.AdapterUse{descriptionUse(httpwire.VersionRow)}
	return described(tb)
}

func TestTheVersionRow(t *testing.T) {
	ask := func(t *testing.T, header []string, opts ...httpwire.Option) *httptest.ResponseRecorder {
		t.Helper()
		tb := versionTable()
		tb.ClientVersion = true
		floor := httpwire.WithClientFloor(httpwire.ClientFloor{
			Below: func(v string) bool { return v == "1.0.0" }, Required: func(*http.Request) bool { return true }, Message: "install 2.0.0",
		})
		api, err := httpwire.New(tb, documentBindings(), append(opts, floor, httpwire.WithSchema([]byte(`{}`)))...)
		if err != nil {
			t.Fatal(err)
		}
		return do(api, http.MethodGet, "/api/version", header...)
	}
	for name, header := range map[string][]string{"a client with no version": nil, "a client below the floor": {"Client-Version", "1.0.0"}} {
		rec := ask(t, header)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"api":"3.4"}` || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Wire-Version") != "3.4" {
			t.Errorf("%s got %d %s %v, want the version alone, kept by no cache", name, rec.Code, rec.Body, rec.Header())
		}
	}
	var got httpwire.VersionAnswer
	if rec := ask(t, nil, httpwire.WithAppVersion("v1.2.0")); json.Unmarshal(rec.Body.Bytes(), &got) != nil || got != (httpwire.VersionAnswer{API: "3.4", App: "v1.2.0"}) {
		t.Errorf("answered %s, want the app's version beside the API's", rec.Body)
	}
}

// The version row is never held back, so a client too old for the server can
// always learn what it has.
func TestNewRefusesAHeldVersionRow(t *testing.T) {
	tb := versionTable()
	descriptionRow(t, tb, httpwire.VersionRow).Held = true
	_, err := httpwire.New(tb, documentBindings(), httpwire.WithSchema([]byte(`{}`)), httpwire.WithHold(noHold))
	if err == nil || !strings.Contains(err.Error(), `row "document.version" serves the API version, which only a JSON GET row`) {
		t.Errorf("New = %v, want the row refused", err)
	}
}

func TestNewHoldsTheAppVersion(t *testing.T) {
	for _, v := range []string{"v1 2", "v1\n", "v1é", strings.Repeat("1", 129)} {
		if _, err := httpwire.New(versionTable(), documentBindings(), httpwire.WithSchema([]byte(`{}`)), httpwire.WithAppVersion(v)); err == nil || !strings.Contains(err.Error(), "WithAppVersion's text must be") {
			t.Errorf("New with app version %q = %v, want it refused", v, err)
		}
	}
	c := newCase(t)
	c.opts["app"] = httpwire.WithAppVersion("v1.2.0")
	if _, err := c.build(); err == nil || !strings.Contains(err.Error(), "WithAppVersion is set, but the table mounts no document.version as DescriptionAdapter binds it") {
		t.Errorf("New = %v, want the row asked for", err)
	}
}

// A kept answer outlives an update of the server, for the program it was
// written for alone.
func TestAKeptAnswerIsForItsProgramAlone(t *testing.T) {
	store := newMemStore()
	at := func(v httpwire.APIVersion) *keyedFixture {
		return newKeyed(t, httpwire.IdempotencyOptions{Store: store}, func(tb *httpwire.Table) { tb.Version = v })
	}
	key := testKey("update")
	first := at(httpwire.APIVersion{Major: 3, Minor: 4}).quickJob(key, "Wire-Version", "3.4")
	if first.Code != http.StatusOK {
		t.Fatalf("the first write got %d %s", first.Code, first.Body)
	}
	now := at(httpwire.APIVersion{Major: 4})
	again := now.quickJob(key, "Wire-Version", "3.4")
	if again.Code != first.Code || again.Body.String() != first.Body.String() || again.Header().Get("Wire-Version") != "3.4" {
		t.Errorf("answered %d %s as %q, want the kept %d %s as 3.4", again.Code, again.Body, again.Header().Get("Wire-Version"), first.Code, first.Body)
	}
	if rec := now.quickJob(key, "Wire-Version", "4.0"); codeOf(t, rec) != "idempotency_key_reused" || rec.Header().Get("Wire-Version") != "4.0" {
		t.Errorf("a program for 4.0 got %d %s, want idempotency_key_reused", rec.Code, rec.Body)
	}
	// The kept answer lacks what 3.5 added, so a program for 3.5 could not
	// read it.
	if rec := at(httpwire.APIVersion{Major: 3, Minor: 5}).quickJob(key, "Wire-Version", "3.5"); codeOf(t, rec) != "idempotency_key_reused" {
		t.Errorf("a program for 3.5 got %d %s, want idempotency_key_reused", rec.Code, rec.Body)
	}
	for range 2 {
		if rec := now.quickJob(testKey("new"), "Wire-Version", "3.4"); codeOf(t, rec) != "wire_mismatch" || rec.Header().Get("Wire-Version") != "4.0" {
			t.Errorf("a new write for 3.4 got %d %s, want wire_mismatch", rec.Code, rec.Body)
		}
	}
	// Its body is one 4.0 would refuse too, which the program cannot read.
	if rec := now.do(http.MethodPost, "/api/jobs/quick", `{"kind":`, testKey("odd"), "Wire-Version", "3.4"); codeOf(t, rec) != "wire_mismatch" {
		t.Errorf("a write for 3.4 with a broken body got %d %s, want wire_mismatch", rec.Code, rec.Body)
	}
	if rec := now.quickJob(testKey("ahead"), "Wire-Version", "4.1"); codeOf(t, rec) != "wire_mismatch" {
		t.Errorf("a program for 4.1 got %d %s, want wire_mismatch", rec.Code, rec.Body)
	}
	if n := now.runsOf("jobs.quick"); n != 0 {
		t.Errorf("the server at 4.0 ran %d writes built for 3.4, want none", n)
	}
	if rec := now.quickJob(testKey("new"), "Wire-Version", "4.0"); rec.Code != http.StatusOK {
		t.Errorf("the key of a refused write got %d %s from a program for 4.0, want it run: a refusal is never kept", rec.Code, rec.Body)
	}
}

// Each want is the first 16 hex digits of coreutils sha256sum over the
// case's bytes: the digest hashes the committed bytes as they are, so any
// edit to them, words and layout included, moves it.
func TestDocumentDigestHashesTheBytes(t *testing.T) {
	for name, c := range map[string]struct {
		doc, want, edit, wantEdit string
	}{
		"no bytes":       {doc: "", want: "e3b0c44298fc1c14"},
		"an object":      {doc: `{}`, want: "44136fa355b3678a"},
		"bytes not JSON": {doc: "not json", want: "7ccfa1fbf3940e6f"},
		"a description edit": {
			doc: `{"paths":{"/a":{"get":{"description":"one"}}}}`, want: "837c9bb8b725a2f6",
			edit: `{"paths":{"/a":{"get":{"description":"two"}}}}`, wantEdit: "390a31755565b7be",
		},
		"an info edit": {
			doc: `{"info":{"title":"a"},"paths":{}}`, want: "3629cd38897778a1",
			edit: `{"info":{"title":"b"},"paths":{}}`, wantEdit: "9ca1b77595465d93",
		},
		"a remediation edit": {
			doc:  `{"paths":{"/a":{"get":{"responses":{"404":{"x-error-codes":{"c":{"remediation":"r"}}}}}}}}`,
			want: "8ceb2b3324793830",
			edit: `{"paths":{"/a":{"get":{"responses":{"404":{"x-error-codes":{"c":{"remediation":"s"}}}}}}}}`, wantEdit: "963730a266010012",
		},
		"a whitespace edit": {
			doc: `{"paths":{"/a":{"get":{"description":"one"}}}}`, want: "837c9bb8b725a2f6",
			edit: `{ "paths":{"/a":{"get":{"description":"one"}}}}`, wantEdit: "3984aab2b51327a9",
		},
		"a member order edit": {
			doc: `{"b":1,"a":2}`, want: "a1d46c3cdb4e5795",
			edit: `{"a":2,"b":1}`, wantEdit: "d3626ac30a87e6f7",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := httpwire.DocumentDigest([]byte(c.doc)); got != c.want {
				t.Errorf("DocumentDigest(%q) = %q, want %q", c.doc, got, c.want)
			}
			if c.edit == "" {
				return
			}
			if got := httpwire.DocumentDigest([]byte(c.edit)); got != c.wantEdit {
				t.Errorf("DocumentDigest(%q) = %q, want %q", c.edit, got, c.wantEdit)
			}
		})
	}
}
