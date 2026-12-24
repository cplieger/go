package problems

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/process/problem"
)

func TestCall(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	changes, heard := api.NewChanges("1.0"), 0
	list, calls := New(problem.Config{
		Kinds:   []problem.ProblemKind{{Code: "key_refused", About: "Enter a new key.", Grave: true, Where: "sites"}},
		Changed: func(problem.Problem, bool) { heard++ },
		Log:     quiet,
	}, changes)
	guard := func(r *http.Request, _ string) (*api.Who, error) {
		return &api.Who{ID: "ann", Name: "ann", Context: r.Context()}, nil
	}
	h, err := api.New(api.Config{Title: "t", Version: "1.0", Log: quiet, Calls: calls, Changes: changes, Permissions: []api.Permission{Read}, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(want string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.For(guard).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/problems", http.NoBody))
		if got, _ := io.ReadAll(w.Body); w.Code != http.StatusOK || !strings.Contains(string(got), want) {
			t.Errorf("problems.list = %d %s, want %s", w.Code, got, want)
		}
	}
	ask(`"items":[],"total":0,"next":null,"kinds":[{"code":"key_refused","about":"Enter a new key.","grave":true,"where":"sites"}]`)
	list.Set("key_refused", "nyaa", map[string]string{"site": "Nyaa"})
	ask(`"items":[{"code":"key_refused","id":"nyaa","grave":true,"since":"`)
	list.Clear("key_refused", "nyaa")
	ask(`"items":[]`)
	if heard != 2 {
		t.Errorf("the app's own Changed was called %d times, want 2", heard)
	}
}
