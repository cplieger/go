package field

import (
	"net/http"
	"reflect"
	"slices"
	"testing"
)

// aliased is a header map holding one field under three spellings, and
// keys that name no field: two holding a colon, one under
// http.TrailerPrefix, and one folding to a field only outside ASCII.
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
		"X-Id": {"a", "b", "c"}, http.TrailerPrefix + "x-late": {"l"},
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
