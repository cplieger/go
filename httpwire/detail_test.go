package httpwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// queueDetail is the detail an app declares for arr_queued.
type queueDetail struct {
	Queue    string `json:"queue"`
	Position int    `json:"position"`
}

type otherDetail struct {
	Queue string `json:"queue"`
}

// listDetail encodes as a JSON array, which no detail may be.
type listDetail struct{}

func (listDetail) MarshalJSON() ([]byte, error) { return []byte(`[1]`), nil }

type failDetail struct{}

func (failDetail) MarshalJSON() ([]byte, error) { return nil, errors.New("no encoding") }

// rawDetail encodes as its raw text, so a test writes any detail shape.
type rawDetail struct{ raw string }

func (d rawDetail) MarshalJSON() ([]byte, error) { return []byte(d.raw), nil }

// detailOfSize is a detail object of exactly n bytes, its strings at most
// 500 bytes; n is at least 9.
func detailOfSize(n int) string {
	var parts []string
	size := len("{}")
	for i := 0; size < n; i++ {
		name := fmt.Sprintf("m%d", i)
		over := len(name) + len(`"":""`)
		if i > 0 {
			over++
		}
		v := min(n-size-over, 500)
		parts = append(parts, quoted(name)+":"+quoted(strings.Repeat("x", v)))
		size += over + v
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// detailMembers is a detail object of n members.
func detailMembers(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`"m%d":0`, i)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// detailItems is a detail object holding one array of n items.
func detailItems(n int) string {
	return `{"a":[` + strings.Repeat("0,", n)[:max(2*n-1, 0)] + `]}`
}

// detailDepth is a detail object nested to depth d, the object itself 1.
func detailDepth(d int) string {
	return strings.Repeat(`{"a":`, d-1) + "{}" + strings.Repeat("}", d-1)
}

func detailCatalog(t testing.TB) *httpwire.Catalog {
	t.Helper()
	c := httpwire.NewCatalog()
	for code, spec := range map[httpserver.ErrorCode]httpserver.CodeSpec{
		"arr_queued":  {Status: http.StatusConflict, Remediation: "Wait for the queued search to finish, then retry."},
		"arr_refused": {Status: http.StatusBadGateway, Remediation: "Check the Sonarr connection in Settings."},
		"arr_listed":  {Status: http.StatusConflict, Remediation: "Retry."},
		"arr_failing": {Status: http.StatusConflict, Remediation: "Retry."},
		"arr_raw":     {Status: http.StatusConflict, Remediation: "Retry."},
	} {
		if err := c.Add(code, spec); err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range []error{
		httpwire.SetDetail[queueDetail](c, "arr_queued"),
		httpwire.SetDetail[listDetail](c, "arr_listed"),
		httpwire.SetDetail[failDetail](c, "arr_failing"),
		httpwire.SetDetail[rawDetail](c, "arr_raw"),
	} {
		if err != nil {
			t.Fatalf("SetDetail: %v", err)
		}
	}
	return c
}

func TestSetDetail(t *testing.T) {
	c := detailCatalog(t)
	t.Run("declared", func(t *testing.T) {
		if got, ok := c.Detail("arr_queued"); !ok || got != reflect.TypeFor[queueDetail]() {
			t.Errorf("Detail(arr_queued) = %v, %v; want queueDetail, true", got, ok)
		}
	})
	t.Run("undeclared", func(t *testing.T) {
		for _, code := range []httpserver.ErrorCode{"arr_refused", "not_found", "no_such_code"} {
			if got, ok := c.Detail(code); ok || got != nil {
				t.Errorf("Detail(%s) = %v, %v; want none", code, got, ok)
			}
		}
	})
	refusals := []struct {
		set  func() error
		name string
		code httpserver.ErrorCode
	}{
		{func() error { return httpwire.SetDetail[queueDetail](c, "no_such_code") }, "code_not_in_catalog", "no_such_code"},
		{func() error { return httpwire.SetDetail[queueDetail](c, "internal_error") }, "internal_error", "internal_error"},
		{func() error { return httpwire.SetDetail[otherDetail](c, "arr_queued") }, "declared_twice", "arr_queued"},
		{func() error { return httpwire.SetDetail[string](c, "arr_refused") }, "not_a_struct", "arr_refused"},
		{func() error { return httpwire.SetDetail[*queueDetail](c, "arr_refused") }, "pointer_to_struct", "arr_refused"},
		{func() error { return httpwire.SetDetail[any](c, "arr_refused") }, "interface", "arr_refused"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			before, had := c.Detail(tc.code)
			if err := tc.set(); err == nil {
				t.Error("SetDetail succeeded; want a refusal")
			}
			if got, ok := c.Detail(tc.code); got != before || ok != had {
				t.Errorf("Detail(%s) = %v, %v after the refusal; want %v, %v", tc.code, got, ok, before, had)
			}
		})
	}
}

// TestWriteErrorDetail swaps slog's default, so it is not parallel.
func TestWriteErrorDetail(t *testing.T) {
	c := detailCatalog(t)
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	members := func(t *testing.T, body []byte) map[string]json.RawMessage {
		t.Helper()
		var m map[string]json.RawMessage
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("body %s: %v", body, err)
		}
		return m
	}

	t.Run("typed", func(t *testing.T) {
		buf.Reset()
		rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: "arr_queued", Message: "A search is queued.", Detail: queueDetail{Queue: "sonarr", Position: 3}})
		if rec.Code != http.StatusConflict || env.Code != "arr_queued" {
			t.Errorf("= %d %s; want 409 arr_queued", rec.Code, env.Code)
		}
		if !jsonSame(t, env.Detail, []byte(`{"queue":"sonarr","position":3}`)) {
			t.Errorf("detail = %s; want the queueDetail as an object", env.Detail)
		}
		if buf.Len() != 0 {
			t.Errorf("logged %q; want nothing", buf.String())
		}
	})
	t.Run("none_on_typed_code", func(t *testing.T) {
		rec, _ := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: "arr_queued", Message: "A search is queued."})
		if _, ok := members(t, rec.Body.Bytes())["detail"]; ok || rec.Code != http.StatusConflict {
			t.Errorf("= %d %s; want 409 with no detail member", rec.Code, rec.Body)
		}
	})

	refused := []struct {
		detail any
		name   string
		code   httpserver.ErrorCode
	}{
		{otherDetail{Queue: "sonarr"}, "wrong_type", "arr_queued"},
		{&queueDetail{Queue: "sonarr"}, "pointer_to_type", "arr_queued"},
		{queueDetail{Queue: "sonarr"}, "code_without_type", "arr_refused"},
		{queueDetail{Queue: "sonarr"}, "internal_error", "internal_error"},
		{listDetail{}, "not_an_object", "arr_listed"},
		{failDetail{}, "does_not_encode", "arr_failing"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			buf.Reset()
			rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: tc.code, Message: "x", Detail: tc.detail})
			if rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || env.Message != "internal error" {
				t.Errorf("= %d %s %q; want 500 internal_error", rec.Code, env.Code, env.Message)
			}
			if _, ok := members(t, rec.Body.Bytes())["detail"]; ok {
				t.Errorf("body %s carries a detail", rec.Body)
			}
			if line := buf.String(); !strings.Contains(line, "level=ERROR") || !strings.Contains(line, string(tc.code)) {
				t.Errorf("log = %q; want an ERROR line naming %s", line, tc.code)
			}
		})
	}
}

// TestDetailCleaned holds a written detail's strings, member names
// included, to one line of at most 512 bytes, as upstream.message is: each
// unsafe rune becomes a space and an over-long string ends in "…" within
// the 512 (textsafe.SanitizeSingleLineCapped).
func TestDetailCleaned(t *testing.T) {
	c := detailCatalog(t)
	for _, tc := range []struct{ name, raw, want string }{
		{"line_break_and_bell", `{"msg":"a\nb\u0007"}`, `{"msg":"a b "}`},
		{"member_name", `{"m\u2028":"x","n\r":["y\u202e"]}`, `{"m ":"x","n ":["y "]}`},
		{"nested", `{"a":{"b":[{"c":"d\te"}]}}`, `{"a":{"b":[{"c":"d e"}]}}`},
		{"over_512_bytes", `{"msg":"` + strings.Repeat("a", 600) + `"}`, `{"msg":"` + strings.Repeat("a", 509) + `…"}`},
		{"numbers_and_literals_kept", `{"n":1.5e3,"t":true,"z":null}`, `{"n":1.5e3,"t":true,"z":null}`},
		{"queue_detail", "", `{"queue":"son arr","position":3}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var detail any = rawDetail{raw: tc.raw}
			code := httpserver.ErrorCode("arr_raw")
			if tc.raw == "" {
				detail, code = queueDetail{Queue: "son\narr", Position: 3}, "arr_queued"
			}
			rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: code, Message: "x", Detail: detail})
			if rec.Code != http.StatusConflict || !jsonSame(t, env.Detail, []byte(tc.want)) {
				t.Errorf("= %d detail %s; want 409 %s", rec.Code, env.Detail, tc.want)
			}
		})
	}
}

// TestDetailBounds answers internal_error, logged, for a detail over 4 KiB
// as encoded, 100 members of one object, 100 items of one array or depth 8,
// or one whose cleaned names collide; each bound itself is written.
// It swaps slog's default, so it is not parallel.
func TestDetailBounds(t *testing.T) {
	c := detailCatalog(t)
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for _, tc := range []struct {
		name, raw string
		ok        bool
	}{
		{"at_4096_bytes", detailOfSize(4096), true},
		{"over_4096_bytes", detailOfSize(4097), false},
		{"5000_bytes", detailOfSize(5000), false},
		{"spaced_counts_as_encoded", strings.ReplaceAll(detailOfSize(4096), ",", ", "), true},
		{"100_members", detailMembers(100), true},
		{"101_members", detailMembers(101), false},
		{"100_items", detailItems(100), true},
		{"101_items", detailItems(101), false},
		{"depth_8", detailDepth(8), true},
		{"depth_9", detailDepth(9), false},
		{"names_collide_once_cleaned", `{"a\n":1,"a\r":2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf.Reset()
			rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: "arr_raw", Message: "x", Detail: rawDetail{raw: tc.raw}})
			if tc.ok {
				if rec.Code != http.StatusConflict || !jsonSame(t, env.Detail, []byte(tc.raw)) {
					t.Errorf("= %d %s; want 409 with the detail as given", rec.Code, env.Code)
				}
				return
			}
			if rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || len(env.Detail) != 0 {
				t.Errorf("= %d %s detail %d bytes; want 500 internal_error and no detail", rec.Code, env.Code, len(env.Detail))
			}
			if line := buf.String(); !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "arr_raw") {
				t.Errorf("log = %q; want an ERROR line naming arr_raw", line)
			}
		})
	}
}
