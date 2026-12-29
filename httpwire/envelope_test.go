package httpwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// The golden envelope fixtures live in the TS half's package, whose own test
// gives each file's body the same verdict through decodeEnvelope.
const (
	envelopeDir        = "web/testdata/envelope"
	envelopeModuleFile = "web/src/testing/envelope-fixtures.ts"
	envelopeRegen      = "regenerate with UPDATE_GOLDEN=1 go test . -run TestEnvelopeFixtures in httpwire, then run the TS half's envelope test"
)

type envelopeFixture struct {
	Body  string `json:"body"`
	Valid bool   `json:"valid"`
}

// writerCase is an answer written by a production writer, with the status and
// decoded envelope the wire rules give it.
type writerCase struct {
	write  func(w http.ResponseWriter, r *http.Request)
	want   httpwire.Envelope
	name   string
	status int
}

func catalogWrites(t *testing.T, e *httpwire.Error) func(http.ResponseWriter, *http.Request) {
	t.Helper()
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"arr_refused": {Status: http.StatusBadGateway, Remediation: "Check the Sonarr connection in Settings."},
		"not_found":   builtinSpec("not_found", "Check the row id in the list.", nil),
		"arr_queued":  {Status: http.StatusConflict, Remediation: "Wait for the queued search to finish, then retry.", Detail: reflect.TypeFor[queueDetail]()},
	})
	return func(w http.ResponseWriter, r *http.Request) { c.WriteError(w, r, e) }
}

func writerCases(t *testing.T) []writerCase {
	t.Helper()
	server := httpserver.CodeSpecs()
	library := newCatalog(t)
	words := func(code errcode.Code) string {
		s, _ := library.Lookup(code)
		return s.Remediation
	}
	const sonarr = "Check the Sonarr connection in Settings."
	return []writerCase{
		{
			name: "catalog-stale-version", status: 412,
			write: catalogWrites(t, &httpwire.Error{Code: "stale_version", Message: "Another tab saved this row first.", Reason: "row_changed"}),
			want:  httpwire.Envelope{Code: "stale_version", Message: "Another tab saved this row first.", Remediation: words("stale_version"), Reason: "row_changed", RequestID: "req-1"},
		},
		{
			name: "catalog-bad-body-fields", status: 400,
			write: catalogWrites(t, &httpwire.Error{Code: "bad_body", Message: "Fix the marked fields.", Fields: []errcode.Field{
				{Path: "retention.days", Code: errcode.FieldRange},
				{Path: "items[1].key", Code: errcode.FieldRequired},
			}}),
			want: httpwire.Envelope{Code: "bad_body", Message: "Fix the marked fields.", Remediation: words("bad_body"), RequestID: "req-1", Fields: []httpwire.EnvelopeField{
				{Path: "retention.days", Code: "range", Message: "The value is outside the field's range."},
				{Path: "items[1].key", Code: "required", Message: "The field is required."},
			}},
		},
		{
			name: "catalog-field-range", status: 400,
			write: catalogWrites(t, &httpwire.Error{Code: "bad_body", Message: "Fix the marked fields.", Fields: []errcode.Field{
				{Path: "tags", Code: errcode.FieldRange, Range: &errcode.Range{Min: new(int64(1)), Max: new(int64(8)), Of: errcode.RangeItems}},
			}}),
			want: httpwire.Envelope{Code: "bad_body", Message: "Fix the marked fields.", Remediation: words("bad_body"), RequestID: "req-1", Fields: []httpwire.EnvelopeField{
				{Path: "tags", Code: "range", Message: "The value is outside the field's range.", Range: &httpwire.EnvelopeRange{Min: new(int64(1)), Max: new(int64(8)), Of: errcode.RangeItems}},
			}},
		},
		{
			name: "catalog-retry-after", status: 429,
			write: catalogWrites(t, &httpwire.Error{Code: "rate_limited", Message: "Too many requests.", RetryAfter: 1500 * time.Millisecond}),
			want:  httpwire.Envelope{Code: "rate_limited", Message: "Too many requests.", Remediation: server["rate_limited"].Remediation, RequestID: "req-1", RetryAfterMS: 1500},
		},
		{
			name: "catalog-upstream", status: 502,
			write: catalogWrites(t, &httpwire.Error{Code: "arr_refused", Message: "Sonarr refused the search.", Upstream: &httpwire.Upstream{Service: "sonarr", Status: 401}}),
			want:  httpwire.Envelope{Code: "arr_refused", Message: "Sonarr refused the search.", Remediation: sonarr, RequestID: "req-1", Upstream: &httpwire.Upstream{Service: "sonarr", Status: 401}},
		},
		{
			name: "catalog-upstream-no-status", status: 502,
			write: catalogWrites(t, &httpwire.Error{Code: "arr_refused", Message: "Sonarr did not answer.", Upstream: &httpwire.Upstream{Service: "sonarr"}}),
			want:  httpwire.Envelope{Code: "arr_refused", Message: "Sonarr did not answer.", Remediation: sonarr, RequestID: "req-1", Upstream: &httpwire.Upstream{Service: "sonarr"}},
		},
		{
			name: "catalog-upstream-status-outside-range", status: 502,
			write: catalogWrites(t, &httpwire.Error{Code: "arr_refused", Message: "Sonarr answered oddly.", Upstream: &httpwire.Upstream{Service: "sonarr", Status: 42}}),
			want:  httpwire.Envelope{Code: "arr_refused", Message: "Sonarr answered oddly.", Remediation: sonarr, RequestID: "req-1", Upstream: &httpwire.Upstream{Service: "sonarr"}},
		},
		{
			name: "catalog-detail", status: 409,
			write: catalogWrites(t, &httpwire.Error{Code: "arr_queued", Message: "A search is queued.", Detail: queueDetail{Queue: "sonarr", Position: 3}}),
			want: httpwire.Envelope{
				Code: "arr_queued", Message: "A search is queued.", Remediation: "Wait for the queued search to finish, then retry.", RequestID: "req-1",
				Detail: json.RawMessage(`{"queue":"sonarr","position":3}`),
			},
		},
		{
			name: "catalog-detail-cleaned", status: 409,
			write: catalogWrites(t, &httpwire.Error{Code: "arr_queued", Message: "A search is queued.", Detail: queueDetail{Queue: "son\narr\u202e", Position: 3}}),
			want: httpwire.Envelope{
				Code: "arr_queued", Message: "A search is queued.", Remediation: "Wait for the queued search to finish, then retry.", RequestID: "req-1",
				Detail: json.RawMessage(`{"queue":"son arr ","position":3}`),
			},
		},
		{
			name: "catalog-internal-error", status: 500,
			write: catalogWrites(t, &httpwire.Error{Code: "internal_error", Message: "open /var/lib/app/store.db: permission denied"}),
			want:  httpwire.Envelope{Code: "internal_error", Message: "internal error", Remediation: internalWords, RequestID: "req-1"},
		},
		{
			name: "catalog-unlisted-code", status: 500,
			write: catalogWrites(t, &httpwire.Error{Code: "no_such_code", Message: "This never crosses."}),
			want:  httpwire.Envelope{Code: "internal_error", Message: "internal error", Remediation: internalWords, RequestID: "req-1"},
		},
		{
			name: "catalog-remediation-replaced", status: 404,
			write: catalogWrites(t, &httpwire.Error{Code: "not_found", Message: "No such row."}),
			want:  httpwire.Envelope{Code: "not_found", Message: "No such row.", Remediation: "Check the row id in the list.", RequestID: "req-1"},
		},
		{
			name: "server-default-not-found", status: 404,
			write: func(w http.ResponseWriter, r *http.Request) {
				httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "Nothing is served at this path.")
			},
			want: httpwire.Envelope{Code: "not_found", Message: "Nothing is served at this path.", Remediation: server["not_found"].Remediation, RequestID: "req-1"},
		},
		{
			name: "server-default-outside-specs", status: 400,
			write: func(w http.ResponseWriter, r *http.Request) {
				httpserver.WriteError(w, r, http.StatusBadRequest, "app_code", "Refused.")
			},
			want: httpwire.Envelope{Code: "app_code", Message: "Refused.", Remediation: "", RequestID: "req-1"},
		},
	}
}

// member is one raw JSON member of a hand-written envelope body.
type member struct{ key, raw string }

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// envelopeBody writes a valid minimal envelope, with each override replacing
// or adding a member and each member whose raw value is "" left out.
func envelopeBody(overrides ...member) string {
	ms := []member{{"code", `"not_found"`}, {"message", `"No such row."`}, {"remediation", `"Check the id."`}, {"request_id", `"req-1"`}}
	for _, o := range overrides {
		if i := slices.IndexFunc(ms, func(m member) bool { return m.key == o.key }); i >= 0 {
			ms[i] = o
		} else {
			ms = append(ms, o)
		}
	}
	parts := make([]string, 0, len(ms))
	for _, m := range ms {
		if m.raw != "" {
			parts = append(parts, quoted(m.key)+":"+m.raw)
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func fieldsOf(n int) string {
	f := make([]string, n)
	for i := range f {
		f[i] = `{"path":"items[` + strconv.Itoa(i) + `]","code":"required","message":"Name it."}`
	}
	return "[" + strings.Join(f, ",") + "]"
}

// fieldRange is a fields array of one range entry carrying raw as its range.
func fieldRange(raw string) string {
	return `[{"path":"n","code":"range","message":"x","range":` + raw + `}]`
}

// upstreamOf is an envelope whose upstream object holds members.
func upstreamOf(members ...string) string {
	return envelopeBody(member{"upstream", "{" + strings.Join(members, ",") + "}"})
}

// handCases are bodies no production writer produces, each with the verdict
// the decoding rules give it.
func handCases() map[string]envelopeFixture {
	at4KiB := strings.Repeat("é", 2048)
	at512 := strings.Repeat("é", 256)
	valid := map[string]string{
		"valid-minimal":                 envelopeBody(),
		"valid-empty-strings":           envelopeBody(member{"message", `""`}, member{"remediation", `""`}, member{"request_id", `""`}),
		"valid-unknown-member":          envelopeBody(member{"extra", `{"a":[1,null]}`}),
		"valid-string-at-cap":           envelopeBody(member{"message", quoted(at4KiB)}),
		"valid-reason-at-cap":           envelopeBody(member{"reason", quoted(strings.Repeat("a", 64))}),
		"valid-fields-at-cap":           envelopeBody(member{"fields", fieldsOf(100)}),
		"valid-fields-empty":            envelopeBody(member{"fields", `[]`}),
		"valid-retry-after-zero":        envelopeBody(member{"retry_after_ms", `0`}),
		"valid-retry-after-exponent":    envelopeBody(member{"retry_after_ms", `1.5e3`}),
		"valid-retry-after-padded":      envelopeBody(member{"retry_after_ms", "1." + strings.Repeat("0", 401)}),
		"valid-retry-after-minus-zero":  envelopeBody(member{"retry_after_ms", `-0`}),
		"valid-retry-after-zero-e400":   envelopeBody(member{"retry_after_ms", `0e400`}),
		"valid-retry-after-max-safe":    envelopeBody(member{"retry_after_ms", `9007199254740991`}),
		"valid-upstream-status-100":     upstreamOf(`"service":"github"`, `"status":100`),
		"valid-upstream-status-599":     upstreamOf(`"service":"github"`, `"status":599`),
		"valid-upstream-status-decimal": upstreamOf(`"service":"github"`, `"status":4.01e2`),
		"valid-upstream-no-status":      upstreamOf(`"service":"github"`),
		// An older server's upstream text is a member the envelope ignores.
		"valid-upstream-message-ignored": upstreamOf(`"service":"github"`, `"status":502`, `"message":`+quoted(at512+"a\n")),
		"valid-detail-object":            envelopeBody(member{"detail", `{"queue":"sonarr","position":3}`}),
		"valid-detail-empty-object":      envelopeBody(member{"detail", `{}`}),
		"valid-field-range-both":         envelopeBody(member{"fields", fieldRange(`{"min":1,"max":8,"of":"items"}`)}),
		"valid-field-range-min-only":     envelopeBody(member{"fields", fieldRange(`{"min":-9007199254740991,"of":"value"}`)}),
		"valid-field-range-equal":        envelopeBody(member{"fields", fieldRange(`{"min":4,"max":4,"of":"characters"}`)}),
		"valid-field-range-no-bounds":    envelopeBody(member{"fields", fieldRange(`{"of":"bytes"}`)}),
		"valid-detail-at-cap":            envelopeBody(member{"detail", detailOfSize(4096)}),
		"valid-detail-spaced-at-cap":     envelopeBody(member{"detail", strings.ReplaceAll(detailOfSize(4096), ",", " , ")}),
		"valid-detail-string-at-cap":     envelopeBody(member{"detail", `{"q":` + quoted(at512) + `}`}),
		"valid-detail-members-at-cap":    envelopeBody(member{"detail", detailMembers(100)}),
		"valid-detail-items-at-cap":      envelopeBody(member{"detail", detailItems(100)}),
		"valid-detail-depth-at-cap":      envelopeBody(member{"detail", detailDepth(8)}),
		"valid-detail-number-rounded":    envelopeBody(member{"detail", `{"n":1.00000000000000001}`}),
	}
	refused := map[string]string{
		"refused-not-json":                        `{"code":`,
		"refused-not-object":                      `[]`,
		"refused-null":                            `null`,
		"refused-legacy-error-key":                `{"error":"No such row.","code":"not_found","request_id":"req-1"}`,
		"refused-missing-code":                    envelopeBody(member{"code", ""}),
		"refused-missing-message":                 envelopeBody(member{"message", ""}),
		"refused-missing-remediation":             envelopeBody(member{"remediation", ""}),
		"refused-missing-request-id":              envelopeBody(member{"request_id", ""}),
		"refused-code-empty":                      envelopeBody(member{"code", `""`}),
		"refused-code-not-grammar":                envelopeBody(member{"code", `"Not_Found"`}),
		"refused-code-null":                       envelopeBody(member{"code", `null`}),
		"refused-message-not-string":              envelopeBody(member{"message", `5`}),
		"refused-message-null":                    envelopeBody(member{"message", `null`}),
		"refused-message-lone-surrogate":          envelopeBody(member{"message", `"a\ud800"`}),
		"refused-unknown-member-surrogate":        envelopeBody(member{"extra", `{"\udc00":1}`}),
		"refused-member-repeated":                 `{"code":"not_found","message":"No such row.","remediation":"Check the id.","request_id":"req-1","code":"conflict"}`,
		"refused-member-repeated-nested":          envelopeBody(member{"extra", `{"a":1,"\u0061":2}`}),
		"refused-byte-order-mark":                 "\ufeff" + envelopeBody(),
		"refused-retry-after-rounded":             envelopeBody(member{"retry_after_ms", `1.00000000000000001`}),
		"refused-retry-after-unsafe-exponent":     envelopeBody(member{"retry_after_ms", `9007199254740993e0`}),
		"refused-retry-after-exponent-past-int64": envelopeBody(member{"retry_after_ms", `0e99999999999999999999`}),
		"refused-string-over-cap":                 envelopeBody(member{"message", quoted(at4KiB + "a")}),
		"refused-request-id-over-cap":             envelopeBody(member{"request_id", quoted(strings.Repeat("r", 4097))}),
		"refused-reason-null":                     envelopeBody(member{"reason", `null`}),
		"refused-reason-over-cap":                 envelopeBody(member{"reason", quoted(strings.Repeat("a", 65))}),
		"refused-reason-not-grammar":              envelopeBody(member{"reason", `"row changed"`}),
		"refused-fields-over-cap":                 envelopeBody(member{"fields", fieldsOf(101)}),
		"refused-fields-not-array":                envelopeBody(member{"fields", `{}`}),
		"refused-fields-null":                     envelopeBody(member{"fields", `null`}),
		"refused-field-not-object":                envelopeBody(member{"fields", `["items"]`}),
		"refused-field-missing-message":           envelopeBody(member{"fields", `[{"path":"a","code":"required"}]`}),
		"refused-field-code-not-string":           envelopeBody(member{"fields", `[{"path":"a","code":1,"message":"x"}]`}),
		"refused-field-path-over-cap":             envelopeBody(member{"fields", `[{"path":` + quoted(at4KiB+"a") + `,"code":"required","message":"x"}]`}),
		"refused-retry-after-negative":            envelopeBody(member{"retry_after_ms", `-1`}),
		"refused-retry-after-fraction":            envelopeBody(member{"retry_after_ms", `1.5`}),
		"refused-retry-after-unsafe":              envelopeBody(member{"retry_after_ms", `9007199254740993`}),
		"refused-retry-after-string":              envelopeBody(member{"retry_after_ms", `"5"`}),
		"refused-retry-after-null":                envelopeBody(member{"retry_after_ms", `null`}),
		"refused-upstream-not-object":             envelopeBody(member{"upstream", `"sonarr"`}),
		"refused-upstream-null":                   envelopeBody(member{"upstream", `null`}),
		"refused-upstream-missing-service":        upstreamOf(`"status":401`),
		"refused-upstream-service-grammar":        upstreamOf(`"service":"Sonarr"`, `"status":401`),
		"refused-upstream-status-below-range":     upstreamOf(`"service":"sonarr"`, `"status":99`),
		"refused-upstream-status-above-range":     upstreamOf(`"service":"sonarr"`, `"status":600`),
		"refused-upstream-status-zero":            upstreamOf(`"service":"sonarr"`, `"status":0`),
		"refused-upstream-status-fraction":        upstreamOf(`"service":"sonarr"`, `"status":401.5`),
		"refused-upstream-status-null":            upstreamOf(`"service":"sonarr"`, `"status":null`),
		"refused-upstream-status-string":          upstreamOf(`"service":"sonarr"`, `"status":"401"`),
		"refused-detail-null":                     envelopeBody(member{"detail", `null`}),
		"refused-detail-array":                    envelopeBody(member{"detail", `[{"queue":"sonarr"}]`}),
		"refused-detail-string":                   envelopeBody(member{"detail", `"sonarr"`}),
		"refused-detail-number":                   envelopeBody(member{"detail", `3`}),
		"refused-detail-over-cap":                 envelopeBody(member{"detail", detailOfSize(4097)}),
		"refused-detail-multiline":                envelopeBody(member{"detail", `{"q":"a\nb"}`}),
		"refused-detail-control":                  envelopeBody(member{"detail", `{"q":"a\u0007"}`}),
		"refused-detail-bidi":                     envelopeBody(member{"detail", `{"q":"a\u202e"}`}),
		"refused-detail-name-multiline":           envelopeBody(member{"detail", `{"a\r":1}`}),
		"refused-detail-nested-multiline":         envelopeBody(member{"detail", `{"a":[{"b":"x\ty"}]}`}),
		"refused-detail-string-over-cap":          envelopeBody(member{"detail", `{"q":` + quoted(at512+"a") + `}`}),
		"refused-detail-members-over-cap":         envelopeBody(member{"detail", detailMembers(101)}),
		"refused-detail-items-over-cap":           envelopeBody(member{"detail", detailItems(101)}),
		"refused-detail-too-deep":                 envelopeBody(member{"detail", detailDepth(9)}),
		"refused-field-range-min-over-max":        envelopeBody(member{"fields", fieldRange(`{"min":9,"max":8,"of":"items"}`)}),
		"refused-field-range-unsafe-bound":        envelopeBody(member{"fields", fieldRange(`{"max":9007199254740992,"of":"value"}`)}),
		"refused-field-range-unknown-unit":        envelopeBody(member{"fields", fieldRange(`{"max":8,"of":"lines"}`)}),
		"refused-field-range-missing-unit":        envelopeBody(member{"fields", fieldRange(`{"max":8}`)}),
		"refused-field-range-fraction":            envelopeBody(member{"fields", fieldRange(`{"max":8.5,"of":"value"}`)}),
		"refused-field-range-bound-string":        envelopeBody(member{"fields", fieldRange(`{"max":"8","of":"value"}`)}),
		"refused-field-range-bound-null":          envelopeBody(member{"fields", fieldRange(`{"max":null,"of":"value"}`)}),
		"refused-field-range-null":                envelopeBody(member{"fields", fieldRange(`null`)}),
		"refused-field-range-not-object":          envelopeBody(member{"fields", fieldRange(`[1,8]`)}),
		"refused-field-range-on-required":         envelopeBody(member{"fields", `[{"path":"a","code":"required","message":"x","range":{"max":8,"of":"items"}}]`}),
	}
	out := make(map[string]envelopeFixture, len(valid)+len(refused))
	for name, body := range valid {
		out[name] = envelopeFixture{Body: body, Valid: true}
	}
	for name, body := range refused {
		out[name] = envelopeFixture{Body: body}
	}
	return out
}

func encodeFixture(t *testing.T, f envelopeFixture) []byte {
	t.Helper()
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// envelopeModule is the ENVELOPE_FIXTURES module @cplieger/httpwire/testing
// exports, since the package ships src/ and not testdata/. Each body is
// written in the quote prettier picks (single when it holds more double
// quotes than single ones), so prettier --check leaves the file as written.
func envelopeModule(t *testing.T, want map[string]envelopeFixture) []byte {
	t.Helper()
	var b strings.Builder
	b.WriteString("// Code generated by httpwire's TestEnvelopeFixtures from testdata/envelope; DO NOT EDIT.\n\n" +
		"/**\n * Error bodies, each with whether `decodeEnvelope` accepts it: the Go writers' answers,\n" +
		" * bodies it must accept that no writer sends, and bodies it must refuse. The Go\n" +
		" * `DecodeEnvelope` gives each the same verdict.\n */\n" +
		"export const ENVELOPE_FIXTURES: readonly {\n" +
		"  readonly name: string;\n  readonly body: string;\n  readonly valid: boolean;\n}[] = [\n")
	for _, name := range slices.Sorted(maps.Keys(want)) {
		f := want[name]
		fmt.Fprintf(&b, "  {\n    name: %s,\n    body: %s,\n    valid: %t,\n  },\n", tsString(t, name), tsString(t, f.Body), f.Valid)
	}
	b.WriteString("];\n")
	return []byte(b.String())
}

func tsString(t *testing.T, s string) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		t.Fatal(err)
	}
	quoted := strings.TrimSuffix(buf.String(), "\n")
	if strings.Count(s, `"`) <= strings.Count(s, `'`) {
		return quoted
	}
	inner := quoted[1 : len(quoted)-1]
	inner = strings.ReplaceAll(inner, `\"`, `"`)
	inner = strings.ReplaceAll(inner, `'`, `\'`)
	return "'" + inner + "'"
}

// TestUpstreamCarriesNoText holds the writer's upstream member to the
// other service's name and status: its bytes hold no other member.
func TestUpstreamCarriesNoText(t *testing.T) {
	rec := httptest.NewRecorder()
	newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "bad_query", Upstream: &httpwire.Upstream{Service: "sonarr", Status: 401}})
	var body struct {
		Upstream map[string]json.RawMessage `json:"upstream"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(body.Upstream)); !slices.Equal(got, []string{"service", "status"}) {
		t.Errorf("upstream members = %v, want service and status", got)
	}
}

func TestEnvelopeFixtures(t *testing.T) {
	want := handCases()
	cases := writerCases(t)
	for _, wc := range cases {
		rec := httptest.NewRecorder()
		wc.write(rec, requestWithID(t, "req-1"))
		if rec.Code != wc.status {
			t.Errorf("%s: status %d; want %d", wc.name, rec.Code, wc.status)
		}
		want[wc.name] = envelopeFixture{Body: rec.Body.String(), Valid: true}
	}

	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.RemoveAll(envelopeDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(envelopeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, f := range want {
			if err := os.WriteFile(filepath.Join(envelopeDir, name+".json"), encodeFixture(t, f), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(envelopeModuleFile, envelopeModule(t, want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(envelopeModuleFile); err != nil || !bytes.Equal(got, envelopeModule(t, want)) {
		t.Errorf("%s is missing or stale (%v); %s", envelopeModuleFile, err, envelopeRegen)
	}

	files, err := filepath.Glob(filepath.Join(envelopeDir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures under %s (%v); %s", envelopeDir, err, envelopeRegen)
	}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			f, ok := want[name]
			if !ok {
				t.Fatalf("%s has no case in this test; %s", path, envelopeRegen)
			}
			if !bytes.Equal(got, encodeFixture(t, f)) {
				t.Errorf("%s is stale; %s", path, envelopeRegen)
			}
			var committed envelopeFixture
			if err := json.Unmarshal(got, &committed); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			_, err = httpwire.DecodeEnvelope([]byte(committed.Body))
			if (err == nil) != committed.Valid {
				t.Errorf("DecodeEnvelope = %v; the fixture says valid %v", err, committed.Valid)
			}
		})
	}
	for name := range want {
		if _, err := os.Stat(filepath.Join(envelopeDir, name+".json")); errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s.json is missing; %s", name, envelopeRegen)
		}
	}

	for _, wc := range cases {
		t.Run("decoded_"+wc.name, func(t *testing.T) {
			got, err := httpwire.DecodeEnvelope([]byte(want[wc.name].Body))
			if err != nil {
				t.Fatal(err)
			}
			if !envelopeEqual(got, wc.want) {
				t.Errorf("decoded %+v; want %+v", got, wc.want)
			}
		})
	}
}

// MaxEnvelopeBytes and nesting bound DecodeEnvelope as they bound the
// TypeScript decodeEnvelope: the same number, read from envelope.ts, and
// Go jsontext's 10,000-deep limit, so a deep unknown member gets one answer.
func TestDecodeEnvelopeBounds(t *testing.T) {
	src, err := os.ReadFile("web/src/envelope.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`export const MAX_ENVELOPE_BYTES = (\d+);`).FindSubmatch(src)
	if m == nil || string(m[1]) != strconv.Itoa(httpwire.MaxEnvelopeBytes) {
		t.Fatalf("envelope.ts MAX_ENVELOPE_BYTES %q, want MaxEnvelopeBytes %d", m, httpwire.MaxEnvelopeBytes)
	}
	padded := func(n int) []byte {
		b := []byte(envelopeBody())
		return append(b, bytes.Repeat([]byte(" "), n-len(b))...)
	}
	nested := func(depth int) []byte {
		return []byte(envelopeBody(member{"x", strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1)}))
	}
	for name, tc := range map[string]struct {
		body []byte
		ok   bool
	}{
		"at the budget":          {padded(httpwire.MaxEnvelopeBytes), true},
		"a byte over the budget": {padded(httpwire.MaxEnvelopeBytes + 1), false},
		"nested 10,000 deep":     {nested(10000), true},
		"nested 10,001 deep":     {nested(10001), false},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := httpwire.DecodeEnvelope(tc.body); (err == nil) != tc.ok {
				t.Errorf("DecodeEnvelope = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

// WriteError keeps an envelope within MaxEnvelopeBytes, as both decoders
// refuse a longer one: it cuts the fields to fit.
func TestWriteErrorFitsTheEnvelopeBudget(t *testing.T) {
	fields := make([]errcode.Field, 100)
	for i := range fields {
		fields[i] = errcode.Field{Path: strings.Repeat("p", 4096), Code: errcode.FieldRequired}
	}
	rec := httptest.NewRecorder()
	newCatalog(t).WriteError(rec, requestWithID(t, "req-1"), &httpwire.Error{Code: "bad_body", Message: "x", Fields: fields})
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if rec.Body.Len() > httpwire.MaxEnvelopeBytes || err != nil || env.Code != "bad_body" || len(env.Fields) == 0 || len(env.Fields) == 100 {
		t.Errorf("%d bytes, %v, code %q, %d fields; want bad_body within the budget, its fields cut", rec.Body.Len(), err, env.Code, len(env.Fields))
	}
}

// internalWords are internal_error's words inside an API, which never ask
// for a plain retry.
const internalWords = "The request may have run: check its result before sending it again; if it fails again, report its request id."

// DecodeEnvelope's error names the member or byte offset and the rule it
// breaks, never the text it refused, which a server it does not trust may
// fill with a secret or a forged line.
func TestDecodeEnvelopeErrorsCarryNoReceivedText(t *testing.T) {
	const canary, digits = "sk_live_c4n4ry", "98765432109876543210"
	head := `"code":"x","message":"m","remediation":"r","request_id":"i"`
	for name, tc := range map[string]struct {
		body   string
		atByte bool // the error names a byte offset
	}{
		"a repeated member name":                  {body: `{` + head + `,"` + canary + `":1,"` + canary + `":2}`, atByte: true},
		"a syntax error":                          {body: `{"` + canary + `":1,` + canary + `}`, atByte: true},
		"a code outside the grammar":              {body: `{"code":"` + canary + `!","message":"m","remediation":"r","request_id":"i"}`},
		"a reason outside the grammar":            {body: `{` + head + `,"reason":"` + canary + `!"}`},
		"an upstream service outside the grammar": {body: `{` + head + `,"upstream":{"service":"` + canary + `!","status":502}}`},
		"a wait past its bound":                   {body: `{` + head + `,"retry_after_ms":` + digits + `}`},
		"a range bound past its bound":            {body: `{` + head + `,"fields":[{"path":"a","code":"range","message":"m","range":{"of":"value","min":` + digits + `}}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := httpwire.DecodeEnvelope([]byte(tc.body))
			if err == nil {
				t.Fatalf("DecodeEnvelope(%s) accepted it", tc.body)
			}
			if msg := err.Error(); strings.Contains(msg, canary) || strings.Contains(msg, digits) || tc.atByte && !strings.Contains(msg, " at byte ") {
				t.Errorf("DecodeEnvelope's error %q, want one naming no received text (and a byte offset: %v)", msg, tc.atByte)
			}
		})
	}
}
