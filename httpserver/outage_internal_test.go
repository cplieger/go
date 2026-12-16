package httpserver

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestOutageRefusalListsEveryClass ties the unknown-class refusal's list to
// outageSentence, so a class added to or dropped from the map cannot leave the
// refusal text behind. outage_test.go checks the list's documented order.
func TestOutageRefusalListsEveryClass(t *testing.T) {
	t.Parallel()
	_, err := newOutageView(OutageConfig{Files: []OutageFile{{Setting: "DATA_PATH", Class: "corrupt"}}})
	if err == nil {
		t.Fatal("newOutageView accepted the class \"corrupt\"")
	}
	_, want, ok := strings.Cut(err.Error(), "; want ")
	if !ok {
		t.Fatalf("error %q does not list the classes", err)
	}
	var listed []OutageClass
	for c := range strings.SplitSeq(strings.ReplaceAll(want, " or ", ", "), ", ") {
		listed = append(listed, OutageClass(c))
	}
	slices.Sort(listed)
	if keys := slices.Sorted(maps.Keys(outageSentence)); !slices.Equal(listed, keys) {
		t.Errorf("refusal lists classes %q; outageSentence has %q", listed, keys)
	}
}
