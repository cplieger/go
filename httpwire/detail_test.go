package httpwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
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

func detailCatalog(t *testing.T) *httpwire.Catalog {
	t.Helper()
	c := httpwire.NewCatalog()
	for code, spec := range map[httpserver.ErrorCode]httpserver.CodeSpec{
		"arr_queued":  {Status: http.StatusConflict, Remediation: "Wait for the queued search to finish, then retry."},
		"arr_refused": {Status: http.StatusBadGateway, Remediation: "Check the Sonarr connection in Settings."},
		"arr_listed":  {Status: http.StatusConflict, Remediation: "Retry."},
		"arr_failing": {Status: http.StatusConflict, Remediation: "Retry."},
	} {
		if err := c.Add(code, spec); err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range []error{
		httpwire.SetDetail[queueDetail](c, "arr_queued"),
		httpwire.SetDetail[listDetail](c, "arr_listed"),
		httpwire.SetDetail[failDetail](c, "arr_failing"),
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
