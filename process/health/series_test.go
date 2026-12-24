package health_test

import (
	"slices"
	"testing"

	"github.com/cplieger/go/process/health"
)

func TestSeries(t *testing.T) {
	t.Parallel()
	codes := health.Codes{
		{Name: "store_full", Level: health.LevelProblem, Meaning: "m"},
		{Name: "connection_failing", Subject: "connection", Level: health.LevelWarning, Meaning: "m"},
		{Name: "exposure", Subject: "reason", Level: health.LevelWarning, Meaning: "m"},
	}
	cond := func(code, id string) health.Condition {
		return health.Condition{Code: code, ID: id}
	}
	configured := map[string][]string{"connection": {"gitlab", "github"}, "owner": {"me"}}
	cases := []struct {
		name       string
		active     []health.Condition
		configured map[string][]string
		want       []health.Series
	}{
		{
			name:       "nothing active seeds every code at 0",
			configured: configured,
			want: []health.Series{
				{Code: "connection_failing", ID: "github"},
				{Code: "connection_failing", ID: "gitlab"},
				{Code: "store_full"},
			},
		},
		{
			name:       "active conditions read 1",
			active:     []health.Condition{cond("store_full", ""), cond("connection_failing", "github")},
			configured: configured,
			want: []health.Series{
				{Code: "connection_failing", ID: "github", Active: true},
				{Code: "connection_failing", ID: "gitlab"},
				{Code: "store_full", Active: true},
			},
		},
		{
			name:       "an instance not configured is emitted active",
			active:     []health.Condition{cond("exposure", "public_port"), cond("connection_failing", "removed")},
			configured: configured,
			want: []health.Series{
				{Code: "connection_failing", ID: "github"},
				{Code: "connection_failing", ID: "gitlab"},
				{Code: "connection_failing", ID: "removed", Active: true},
				{Code: "exposure", ID: "public_port", Active: true},
				{Code: "store_full"},
			},
		},
		{
			name:   "an unknown code is dropped and a repeat collapses",
			active: []health.Condition{cond("disk_slow", ""), cond("store_full", ""), cond("store_full", "")},
			want:   []health.Series{{Code: "store_full", Active: true}},
		},
		{
			name:   "an id on a code with no subject sets its one series",
			active: []health.Condition{cond("store_full", "store")},
			want:   []health.Series{{Code: "store_full", Active: true}},
		},
		{
			name:       "a configured id repeated yields one series",
			configured: map[string][]string{"connection": {"github", "github"}},
			want: []health.Series{
				{Code: "connection_failing", ID: "github"},
				{Code: "store_full"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := codes.Series(tc.active, tc.configured); !slices.Equal(got, tc.want) {
				t.Errorf("Series() =\n%v\nwant\n%v", got, tc.want)
			}
		})
	}
	t.Run("an empty list yields no series", func(t *testing.T) {
		t.Parallel()
		if got := health.Codes(nil).Series([]health.Condition{cond("store_full", "")}, configured); len(got) != 0 {
			t.Errorf("Series() = %v, want none", got)
		}
	})
}
