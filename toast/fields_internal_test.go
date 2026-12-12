package toast

import (
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
)

// TestFieldsValid holds every path and code TL 1.4.8's field table names to
// errcode.Field.Valid, the map members through memberPath over names a
// table may declare.
func TestFieldsValid(t *testing.T) {
	limit256, limit267 := int64(maxCleared), int64(maxOrigin)
	fields := []errcode.Field{
		{Path: "preset", Code: errcode.FieldRequired},
		{Path: "preset", Code: errcode.FieldMalformed},
		{Path: "lang", Code: errcode.FieldRequired},
		{Path: "lang", Code: errcode.FieldMalformed},
		{Path: "client", Code: errcode.FieldRequired},
		{Path: "client", Code: errcode.FieldMalformed},
		{Path: "tz", Code: errcode.FieldMalformed},
		{Path: pathCustom, Code: errcode.FieldUnion},
		{Path: pathCustom, Code: errcode.FieldRequired},
		{Path: pathFilters, Code: errcode.FieldUnion},
		{Path: pathFilters, Code: errcode.FieldRange, Range: &errcode.Range{Max: &limit256, Of: errcode.RangeItems}},
		{Path: memberPath(pathCustom, "host.reenrol_required"), Code: errcode.FieldUnknown},
		{Path: memberPath(pathCustom, "account.refused"), Code: "kind_locked"},
		{Path: memberPath(pathCustom, replyKind), Code: "kind_locked"},
		{Path: memberPath(pathFilters, "owner"), Code: errcode.FieldUnknown},
		{Path: "endpoint", Code: "push_host_unknown"},
		{Path: "endpoint", Code: errcode.FieldMalformed},
		{Path: "keys", Code: errcode.FieldMalformed},
		{Path: "origin", Code: errcode.FieldRange, Range: &errcode.Range{Max: &limit267, Of: errcode.RangeBytes}},
		{Path: "replaces", Code: errcode.FieldUnknown},
	}
	for _, f := range fields {
		t.Run(f.Path+" "+string(f.Code), func(t *testing.T) {
			if !f.Valid() {
				t.Errorf("%+v fails errcode.Field.Valid", f)
			}
		})
	}
	for _, key := range []string{"", "a/b", "a[b", "x\x01", strings.Repeat("k", 129)} {
		t.Run("memberPath keeps a key no element holds out", func(t *testing.T) {
			if got := memberPath(pathCustom, key); got != pathCustom {
				t.Errorf("memberPath(%q) = %q, want %q", key, got, pathCustom)
			}
		})
	}
}
