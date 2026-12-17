package field

import (
	"net/http"
	"reflect"
	"slices"
	"testing"
)

// aliased is a header map holding one field under three spellings, a
// trailer under a lowercase suffix, and keys that name no field.
func aliased() http.Header {
	canon := make([]string, 1, 4)
	canon[0] = "a"
	return http.Header{
		"X-Id": canon, "x-id": {"c"}, "X-ID": {"b"},
		http.TrailerPrefix + "x-late": {"l"},
		"trailer:x":                   {"not the prefix"},
		"X-Requeſt-Id":                {"outside ASCII"},
		"empty":                       nil,
	}
}

func TestCanonicalizeMergesEverySpelling(t *testing.T) {
	h := aliased()
	canon := h["X-Id"]
	Canonicalize(h)
	want := http.Header{
		"X-Id": {"a", "b", "c"}, http.TrailerPrefix + "X-Late": {"l"},
		"trailer:x": {"not the prefix"}, "X-Requeſt-Id": {"outside ASCII"}, "Empty": nil,
	}
	if !reflect.DeepEqual(h, want) {
		t.Errorf("Canonicalize gave %q, want %q", h, want)
	}
	if spare := canon[:cap(canon)][1]; spare != "" {
		t.Errorf("Canonicalize wrote %q into the canonical key's own array", spare)
	}
}

func TestValuesReadsEverySpellingInPlace(t *testing.T) {
	h := aliased()
	if got := Values(h, "x-ID"); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("Values = %q, want the canonical key's, then each other spelling's in key order", got)
	}
	if !reflect.DeepEqual(h, aliased()) {
		t.Errorf("Values changed the map: %q", h)
	}
	if got := Values(http.Header{"X-Id": {"a"}}, "X-Id"); !slices.Equal(got, []string{"a"}) {
		t.Errorf("Values of one key = %q", got)
	}
}

func TestGivenNeedsAValueNotEmpty(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.Header
		want bool
	}{
		"no key":                     {http.Header{}, false},
		"empty under two spellings":  {http.Header{"X-Key": {""}, "x-key": {""}}, false},
		"a value under an alias":     {http.Header{"X-Key": {""}, "x-key": {"v"}}, true},
		"a value as a trailer alone": {http.Header{http.TrailerPrefix + "X-Key": {"v"}}, false},
	} {
		if got := Given(tc.h, "X-Key"); got != tc.want {
			t.Errorf("%s: Given = %v, want %v", name, got, tc.want)
		}
	}
}

func TestDeleteDeletesEveryHeaderSpelling(t *testing.T) {
	h := aliased()
	Delete(h, "X-Id")
	if len(h) != 4 || Values(h, "X-Id") != nil || h[http.TrailerPrefix+"x-late"] == nil {
		t.Errorf("Delete left %q, want every header spelling gone and the rest kept", h)
	}
}

// Untrail keeps each other declared name once, canonical: net/http's
// server sends a trailer's value once for each declaration of its name.
func TestUntrailDropsNamedAndFramingTrailers(t *testing.T) {
	h := http.Header{
		"Trailer":                                {"X-Kept, content-length", " Feed-Position ,,TRAILER", "x-other\t, x-kept"},
		http.TrailerPrefix + "Content-Length":    {"9"},
		http.TrailerPrefix + "Transfer-Encoding": {"chunked"},
		http.TrailerPrefix + "Feed-Position":     {"late"},
		http.TrailerPrefix + "X-Kept":            {"kept"},
		"Content-Length":                         {"2"},
		"Feed-Position":                          {"stamped"},
	}
	Untrail(h, "feed-position")
	want := http.Header{
		"Trailer":                     {"X-Kept", "X-Other"},
		http.TrailerPrefix + "X-Kept": {"kept"},
		"Content-Length":              {"2"},
		"Feed-Position":               {"stamped"},
	}
	if !reflect.DeepEqual(h, want) {
		t.Errorf("Untrail gave %q, want %q", h, want)
	}
	none := http.Header{"X-Kept": {"v"}}
	if Untrail(none); !reflect.DeepEqual(none, http.Header{"X-Kept": {"v"}}) {
		t.Errorf("Untrail of a map declaring no trailer gave %q", none)
	}
}

func TestNamesAreTheHeaderKeysAlone(t *testing.T) {
	h := http.Header{"X-Id": {"a"}, "x-id": {"b"}, http.TrailerPrefix + "X-Late": {"c"}, "Trailer": {"X-Late"}}
	got := Names(h)
	slices.Sort(got)
	if want := []string{"Trailer", "X-Id", "x-id"}; !slices.Equal(got, want) {
		t.Errorf("Names = %q, want %q", got, want)
	}
}
