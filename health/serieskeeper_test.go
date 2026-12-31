package health_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/cplieger/go/health/v2"
)

func TestSeriesKeeper(t *testing.T) {
	t.Parallel()
	codes := health.Codes{
		{Name: "connection_failing", Subject: "connection", Level: health.LevelWarning, Meaning: "m"},
		{Name: "store_full", Level: health.LevelProblem, Meaning: "m"},
		{Name: "store_gone", Level: health.LevelProblem, Meaning: "m"},
	}
	cond := func(code, id string) health.Condition { return health.Condition{Code: code, ID: id} }
	of := func(ids ...string) map[string][]string { return map[string][]string{"connection": ids} }
	type read struct {
		active     []health.Condition
		configured map[string][]string
		unknown    []string
		want       []health.Series
	}
	cases := map[string][]read{
		"a condition nobody can judge stays at 1 until somebody can": {
			{
				active: []health.Condition{cond("store_full", "")},
				want:   []health.Series{{Code: "store_full", Active: true}, {Code: "store_gone"}},
			},
			{
				active: []health.Condition{cond("store_gone", "")}, unknown: []string{"store_full"},
				want: []health.Series{{Code: "store_full", Active: true}, {Code: "store_gone", Active: true}},
			},
			{
				active: []health.Condition{cond("store_gone", "")}, unknown: []string{"store_full"},
				want: []health.Series{{Code: "store_full", Active: true}, {Code: "store_gone", Active: true}},
			},
			{want: []health.Series{{Code: "store_full"}, {Code: "store_gone"}}},
		},
		"the ids are kept when the settings are what is gone": {
			{
				active: []health.Condition{cond("connection_failing", "gitlab")}, configured: of("forgejo", "gitlab"),
				want: []health.Series{
					{Code: "connection_failing", ID: "forgejo"},
					{Code: "connection_failing", ID: "gitlab", Active: true},
					{Code: "store_full"},
					{Code: "store_gone"},
				},
			},
			{
				active: []health.Condition{cond("connection_failing", "github")}, unknown: []string{"connection_failing"},
				want: []health.Series{
					{Code: "connection_failing", ID: "forgejo"},
					{Code: "connection_failing", ID: "github", Active: true},
					{Code: "connection_failing", ID: "gitlab", Active: true},
					{Code: "store_full"},
					{Code: "store_gone"},
				},
			},
			{
				configured: of("gitlab"),
				want:       []health.Series{{Code: "connection_failing", ID: "gitlab"}, {Code: "store_full"}, {Code: "store_gone"}},
			},
		},
		"a condition of an unknown code that begins counts at once": {
			{want: []health.Series{{Code: "store_full"}, {Code: "store_gone"}}},
			{
				active: []health.Condition{cond("store_full", "")}, unknown: []string{"store_full"},
				want: []health.Series{{Code: "store_full", Active: true}, {Code: "store_gone"}},
			},
		},
		"only the codes named are kept": {
			{
				active: []health.Condition{cond("store_full", ""), cond("store_gone", "")},
				want:   []health.Series{{Code: "store_full", Active: true}, {Code: "store_gone", Active: true}},
			},
			{
				unknown: []string{"store_gone", "of_another_list"},
				want:    []health.Series{{Code: "store_full"}, {Code: "store_gone", Active: true}},
			},
		},
		"the first answer has nothing to keep": {
			{unknown: []string{"store_full"}, want: []health.Series{{Code: "store_full"}, {Code: "store_gone"}}},
		},
	}
	for name, reads := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := health.NewSeriesKeeper(codes)
			for i, r := range reads {
				got := k.Series(r.active, r.configured, r.unknown...)
				if !slices.Equal(got, r.want) {
					t.Errorf("read %d: Series() =\n%v\nwant\n%v", i+1, got, r.want)
				}
				clear(got) // the caller's own: what is kept must not change with it
			}
		})
	}
}

func TestSeriesKeeper_ConcurrentReads(t *testing.T) {
	t.Parallel()
	k := health.NewSeriesKeeper(health.Codes{{Name: "store_full", Level: health.LevelProblem, Meaning: "m"}})
	k.Series([]health.Condition{{Code: "store_full"}}, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := k.Series(nil, nil, "store_full"); len(got) != 1 || !got[0].Active {
				t.Errorf("Series() = %v, want store_full kept at 1", got)
			}
		})
	}
	wg.Wait()
}
