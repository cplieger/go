package httpwiretest_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire/httpwiretest"
)

// memoCases runs every row of the memos.
func memoCases(t *testing.T) []httpwiretest.Case {
	t.Helper()
	get := func(row, target, p string) httpwiretest.Case {
		return httpwiretest.Case{Row: row, Request: memoRequest(t, http.MethodGet, target, p, "")}
	}
	return []httpwiretest.Case{
		get("memos.list", "/api/memos", memoReader), get("memos.picture", "/api/memos/picture", memoReader),
		get("memos.file", "/api/memos/file", memoReader), get("memos.open", "/api/memos/open", ""), memoAdd(t, memoWriter, "new"),
	}
}

func TestContractNamesARowNoCaseRuns(t *testing.T) {
	all := memoCases
	noList := func(t *testing.T) []httpwiretest.Case { return memoCases(t)[1:] }
	for name, tc := range map[string]struct {
		cases   func(*testing.T) []httpwiretest.Case
		leftOut map[string]string
		want    []string // of the one failure, none for a pass
	}{
		"every row has a case":   {cases: all},
		"a row left out by name": {cases: noList, leftOut: map[string]string{"memos.list": "in TestPages"}},
		"a row with no case":     {cases: noList, want: []string{`row "memos.list" (GET /api/memos)`, "no case ran its handler"}},
		"a row that only refuses": {cases: func(t *testing.T) []httpwiretest.Case {
			return append(memoCases(t)[:4], refused(memoAdd(t, memoReader, "no")))
		}, want: []string{`row "memos.add"`, "no case ran its handler"}},
		"a name with no reason":    {cases: noList, leftOut: map[string]string{"memos.list": " "}, want: []string{`row "memos.list"`, "no reason"}},
		"a name no row has":        {cases: all, leftOut: map[string]string{"memos.gone": "in TestGone"}, want: []string{`"memos.gone"`, "no row of that name"}},
		"a name that a case tries": {cases: all, leftOut: map[string]string{"memos.list": "in TestPages"}, want: []string{`row "memos.list"`, "take it off the list"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := record(t, func(tb testing.TB) {
				httpwiretest.Contract(tb, newMemos(t, "").api, tc.cases(t), httpwiretest.WithEveryRow(tc.leftOut))
			})
			if len(r.failures) != min(1, len(tc.want)) || len(tc.want) > 0 && !r.failed(tc.want...) {
				t.Errorf("failures %q; want one with %q, or none", r.failures, tc.want)
			}
		})
	}
	t.Run("a joined list", func(t *testing.T) {
		r := record(t, func(tb testing.TB) {
			httpwiretest.Contract(tb, newMemos(t, "").api, memoCases(t)[2:],
				httpwiretest.WithEveryRow(map[string]string{"memos.list": "in TestPages"}), httpwiretest.WithEveryRow(map[string]string{"memos.picture": "in TestPicture"}))
		})
		if len(r.failures) != 0 {
			t.Errorf("failures %q; want none, both lists count", r.failures)
		}
	})
}
