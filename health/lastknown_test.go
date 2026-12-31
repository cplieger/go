package health_test

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
)

func TestLastKnown(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	full := health.Condition{Code: "store_full", Since: since, Facts: health.Facts{"max_bytes": []byte("100")}}
	gone := health.Condition{Code: "store_gone", Since: since.Add(time.Minute)}
	failing := func(id string) health.Condition {
		return health.Condition{Code: "connection_failing", ID: id, Since: since}
	}
	type call struct {
		active  []health.Condition
		unknown []string
		want    []health.Condition
	}
	list := func(cs ...health.Condition) []health.Condition { return cs }
	cases := map[string][]call{
		"a condition nobody can judge stays until somebody can": {
			{active: list(full), want: list(full)},
			{active: list(gone), unknown: []string{"store_full"}, want: list(gone, full)},
			{active: list(gone), unknown: []string{"store_full"}, want: list(gone, full)},
			{},
			{unknown: []string{"store_full"}},
		},
		"each instance of the code stays, and one that begins comes to them": {
			{active: list(failing("forgejo"), failing("gitlab")), want: list(failing("forgejo"), failing("gitlab"))},
			{
				active: list(failing("github")), unknown: []string{"connection_failing"},
				want: list(failing("github"), failing("forgejo"), failing("gitlab")),
			},
			{active: list(failing("gitlab")), want: list(failing("gitlab"))},
		},
		"what is known now counts, not what was known": {
			{active: list(health.Condition{Code: "store_full", Since: since}), want: list(health.Condition{Code: "store_full", Since: since})},
			{active: list(full), unknown: []string{"store_full"}, want: list(full)},
		},
		"only the codes named stay": {
			{active: list(full, gone), want: list(full, gone)},
			{unknown: []string{"store_gone", "of_nobody"}, want: list(gone)},
		},
		"the first call has nothing to add": {
			{active: list(gone), unknown: []string{"store_full"}, want: list(gone)},
		},
	}
	for name, calls := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var known health.LastKnown
			for i, c := range calls {
				got := known.Fill(c.active, c.unknown...)
				if len(got) != len(c.want) || len(got) > 0 && !reflect.DeepEqual(got, c.want) {
					t.Errorf("call %d: Fill() =\n%v\nwant\n%v", i+1, got, c.want)
				}
			}
		})
	}
}

func TestLastKnown_KeepsItsOwnCopy(t *testing.T) {
	t.Parallel()
	var known health.LastKnown
	active := []health.Condition{{Code: "store_full", Facts: health.Facts{"max_bytes": []byte("100")}}}
	got := known.Fill(active)
	active[0].Facts["max_bytes"] = []byte("1")
	got[0].Facts["max_bytes"] = []byte("2")
	got[0].Code = "changed"
	want := []health.Condition{{Code: "store_full", Facts: health.Facts{"max_bytes": []byte("100")}}}
	if got := known.Fill(nil, "store_full"); !reflect.DeepEqual(got, want) {
		t.Errorf("Fill() = %v after its caller changed what it gave and got, want %v", got, want)
	}
}

func TestLastKnown_ConcurrentCalls(t *testing.T) {
	t.Parallel()
	var known health.LastKnown
	known.Fill([]health.Condition{{Code: "store_full"}})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := known.Fill(nil, "store_full"); len(got) != 1 {
				t.Errorf("Fill() = %v, want store_full kept", got)
			}
		})
	}
	wg.Wait()
}
