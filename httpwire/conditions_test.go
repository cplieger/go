package httpwire_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
)

type (
	troubleCode  string
	namelessCode string
	appStatus    struct {
		httpwire.Conditions[troubleCode]
		Version string `json:"version"`
	}
	bareStatus struct {
		Conditions []health.Condition `json:"conditions"`
	}
	namelessStatus struct {
		httpwire.Conditions[namelessCode]
	}
	closedCode   string
	closedStatus struct {
		httpwire.Conditions[closedCode]
	}
	namedStatus struct {
		httpwire.Conditions[troubleCode] `json:"conditions"`
	}
	hiddenStatus struct {
		httpwire.Conditions[troubleCode]
		Mine string `json:"conditions"`
	}
	pointerStatus struct {
		*httpwire.Conditions[troubleCode]
	}
	extra struct {
		Jobs int `json:"jobs"`
	}
	besideAPointer struct {
		httpwire.Conditions[troubleCode]
		*extra
	}
	shortCode   string
	shortStatus struct {
		httpwire.Conditions[shortCode]
	}
	writtenCode   string
	writtenStatus struct {
		httpwire.Conditions[writtenCode]
	}
	heldStatus struct {
		Now httpwire.Conditions[troubleCode] `json:"now"`
	}
)

func (troubleCode) Values() []string    { return []string{"disk_low", "source_down"} }
func (troubleCode) Open() bool          { return true }
func (troubleCode) Bytes() (lo, hi int) { return 1, 64 }

func (closedCode) Values() []string { return []string{"disk_low"} }

func (shortCode) Values() []string    { return []string{"disk_low"} }
func (shortCode) Open() bool          { return true }
func (shortCode) Bytes() (lo, hi int) { return 1, 8 }

func (writtenCode) Values() []string             { return []string{"disk_low"} }
func (writtenCode) Open() bool                   { return true }
func (writtenCode) Bytes() (lo, hi int)          { return 1, 64 }
func (writtenCode) MarshalText() ([]byte, error) { return []byte("disk_low"), nil }

func statusTable(t *testing.T, response reflect.Type, edit func(*httpwire.Endpoint)) *httpwire.Table {
	t.Helper()
	ep := httpwire.Endpoint{Name: "status.get", Method: http.MethodGet, Path: "/status", Summary: "Read the status", Description: "Reads the status.", Access: public, Response: response}
	if edit != nil {
		edit(&ep)
	}
	return described(&httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{ep}})
}

func TestTheStatusOfAnApp(t *testing.T) {
	since := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	var facts health.Facts
	facts.SetNumber("free_bytes", 7)
	found := []health.Condition{
		{Code: "disk_low", Level: health.LevelWarning, Since: since, Facts: facts},
		{Code: "stranger", ID: "x", Level: health.LevelProblem, Since: since, Seen: since},
	}
	sink := &logSink{}
	api, err := httpwire.New(statusTable(t, reflect.TypeFor[appStatus](), nil), []httpwire.Binding{
		httpwire.Bind("status.get", func(ctx context.Context, _ httpwire.NoParts) (appStatus, error) {
			return appStatus{Conditions: httpwire.ConditionsOf[troubleCode](ctx, found), Version: "1"}, nil
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithLogger(slog.New(sink)))
	if err != nil {
		t.Fatal(err)
	}
	get := func() string {
		t.Helper()
		rec := answer(api, request(http.MethodGet, "/api/status", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	var got, want struct {
		Conditions []health.Condition `json:"conditions"`
		Version    string             `json:"version"`
	}
	want.Conditions, want.Version = found, "1"
	if err := json.Unmarshal([]byte(get()), &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v, want %+v, the stranger among them", got, err, want)
	}
	get()
	if n := strings.Count(strings.Join(sink.all(), "\n"), "condition=stranger"); n != 1 || strings.Contains(strings.Join(sink.all(), "\n"), "condition=disk_low") {
		t.Errorf("the log has the stranger %d times: %q, want one line for it alone", n, sink.all())
	}
	found = nil
	if body := get(); body != `{"conditions":[],"version":"1"}` {
		t.Errorf("when all is well: %s", body)
	}
}

func TestDeriveHoldsTheStatusToOneForm(t *testing.T) {
	for name, tc := range map[string]struct {
		response reflect.Type
		edit     func(*httpwire.Endpoint)
		want     string
	}{
		"as it is":                     {reflect.TypeFor[appStatus](), nil, ""},
		"conditions of its own":        {reflect.TypeFor[bareStatus](), nil, "embeds httpwire.Conditions"},
		"in a member":                  {reflect.TypeFor[heldStatus](), nil, "embeds httpwire.Conditions"},
		"under a JSON name of its own": {reflect.TypeFor[namedStatus](), nil, "embeds httpwire.Conditions"},
		"behind another member":        {reflect.TypeFor[hiddenStatus](), nil, "embeds httpwire.Conditions"},
		"by a pointer":                 {reflect.TypeFor[pointerStatus](), nil, "embeds httpwire.Conditions"},
		"beside another pointer":       {reflect.TypeFor[besideAPointer](), nil, ""},
		"codes that nobody lists":      {reflect.TypeFor[namelessStatus](), nil, "needs Values"},
		"too short for a later code":   {reflect.TypeFor[shortStatus](), nil, "Bytes of 1 to 64"},
		"one that writes itself":       {reflect.TypeFor[writtenStatus](), nil, "no writing method"},
		"a list that is closed":        {reflect.TypeFor[closedStatus](), nil, "an Open that answers true"},
		"at another address":           {reflect.TypeFor[appStatus](), func(ep *httpwire.Endpoint) { ep.Path = "/state" }, "GET /status"},
		"under another name, freely":   {reflect.TypeFor[bareStatus](), func(ep *httpwire.Endpoint) { ep.Name = "state.get" }, ""},
	} {
		_, err := httpwire.Derive(statusTable(t, tc.response, tc.edit), nil)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// At home a page shows a code it has no words for. A test of the app does not let one pass.
func TestATestRefusesACodeThatNobodyLists(t *testing.T) {
	const at = `"level":"problem","since":"2026-12-31T04:00:00Z","id":""}`
	body := `{"version":"1","conditions":[{"code":"disk_low",` + at + `,{"code":"stranger",` + at + `]}`
	got := httpwire.CheckAnswerAs(reflect.TypeFor[appStatus](), []byte(body))
	if len(got) != 1 || got[0].Path != "conditions[1].code" || got[0].Code != "enum" {
		t.Errorf("refused %+v, want the second code", got)
	}
	if got := httpwire.CheckAnswerAs(reflect.TypeFor[appStatus](), []byte(`{"version":"1","conditions":null}`)); len(got) != 1 || got[0].Path != "conditions" {
		t.Errorf("refused %+v, want the null", got)
	}
}
