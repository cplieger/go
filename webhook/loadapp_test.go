package webhook

import (
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func app(files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, s := range files {
		out[name] = &fstest.MapFile{Data: []byte(s)}
	}
	return out
}

// called is small under another name, so a test sees which of two files it has.
func called(name string) string { return strings.Replace(small, `"Mine"`, `"`+name+`"`, 1) }

// namesBut are the names of ts by their IDs, without one and with another.
func namesBut(ts *Templates, without, id, name string) map[string]string {
	out := map[string]string{id: name}
	for _, x := range ts.All() {
		if x.ID != without {
			out[x.ID] = x.Name
		}
	}
	return out
}

func TestLoad_whatComesWithTheApp(t *testing.T) {
	all, _ := Load(t.Context(), "")
	twelve := slices.Sorted(maps.Keys(all.byID))
	for name, c := range map[string]struct {
		folder map[string]string
		opts   []LoadOption
		want   map[string]string // a template's name by its ID
		bad    []Problem
	}{
		"the app's beside two of the package": {
			opts: []LoadOption{WithShipped("ntfy", "generic"), WithTemplates(app(map[string]string{"wake.json": called("Wake"), "readme.md": "x", "sub/other.json": small}))},
			want: map[string]string{"ntfy": "ntfy", "generic": "Generic", "wake": "Wake"},
		},
		"the app's beside all of the package, and one that cannot be read in the place of its own": {
			opts: []LoadOption{WithTemplates(fstest.MapFS{"wake.json": {Data: []byte(called("Wake"))}, "ntfy.json": {Mode: fs.ModeDir}})},
			want: namesBut(all, "ntfy", "wake", "Wake"),
			bad:  []Problem{{File: "ntfy.json", Reason: ProblemUnreadable}},
		},
		"the app's one folder too high": {
			opts: []LoadOption{WithTemplates(app(map[string]string{"webhooks/wake.json": called("Wake")}))},
			want: map[string]string{},
			bad:  []Problem{{Reason: ProblemMissing}},
		},
		"the app's alone": {
			opts: []LoadOption{nil, WithShipped(), WithTemplates(app(map[string]string{"wake.json": called("Wake")}))},
			want: map[string]string{"wake": "Wake"},
		},
		"the app's in the place of one of the package": {
			opts: []LoadOption{WithShipped("ntfy"), WithTemplates(app(map[string]string{"ntfy.json": called("Ours")}))},
			want: map[string]string{"ntfy": "Ours"},
		},
		"a person's in the place of the app's, and one the app does not offer": {
			folder: map[string]string{"wake.json": called("Theirs"), "discord.json": called("Theirs too")},
			opts:   []LoadOption{WithShipped(), WithTemplates(app(map[string]string{"wake.json": called("Wake")}))},
			want:   map[string]string{"wake": "Theirs", "discord": "Theirs too"},
		},
		"a person's that is broken": {
			folder: map[string]string{"wake.json": "{"},
			opts:   []LoadOption{WithShipped("ntfy"), WithTemplates(app(map[string]string{"wake.json": called("Wake")}))},
			want:   map[string]string{"ntfy": "ntfy"},
			bad:    []Problem{{File: "wake.json", Reason: ProblemMalformed}},
		},
		"faults of the app": {
			opts: []LoadOption{WithShipped("ntfy", "nfty"), WithTemplates(app(map[string]string{"ntfy.json": "{", "Wake Up.json": small, "wake.json": strings.Replace(small, `"version": 1`, `"version": 2`, 1)}))},
			want: map[string]string{},
			bad: []Problem{
				{File: "nfty.json", Reason: ProblemMissing},
				{File: "Wake Up.json", Reason: ProblemFileName},
				{File: "ntfy.json", Reason: ProblemMalformed},
				{File: "wake.json", Place: "/version", Reason: ProblemVersion},
			},
		},
	} {
		dir := ""
		if c.folder != nil {
			dir = folder(t, c.folder)
		}
		ts, bad := Load(t.Context(), dir, c.opts...)
		got := map[string]string{}
		for id, x := range ts.byID {
			got[id] = x.Name
			if _, theirs := c.folder[id+ending]; x.Own != theirs {
				t.Errorf("%s: %s is a person's own: %v", name, id, x.Own)
			}
		}
		if !maps.Equal(got, c.want) || !slices.Equal(bad, c.bad) {
			t.Errorf("%s: %v with %+v, want %v with %+v", name, got, bad, c.want, c.bad)
		}
	}
	if again, bad := Load(t.Context(), "", WithTemplates(nil)); len(bad) > 0 || !slices.Equal(slices.Sorted(maps.Keys(again.byID)), twelve) || len(twelve) != 12 {
		t.Errorf("without a choice: %v with %v, want all twelve", again.byID, bad)
	}
}

// Doubt about a person's folder leaves no template, and the app's own neither: theirs may
// lie there under the same name.
func TestLoad_doubtTakesTheAppsToo(t *testing.T) {
	dir := folder(t, map[string]string{"file": ""}) + "/file"
	ts, bad := Load(t.Context(), dir, WithTemplates(app(map[string]string{"wake.json": small})))
	if len(ts.All()) > 0 || !slices.Equal(bad, []Problem{{Reason: ProblemUnreadable}}) {
		t.Errorf("%d templates, %+v, want none and the folder", len(ts.All()), bad)
	}
}
