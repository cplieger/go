package toast

import (
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
)

// TestFieldsValid holds every path and code a field refusal answers to
// errcode.Field.Valid, the kinds through kindPath over names a
// table may declare.
func TestFieldsValid(t *testing.T) {
	limit267 := int64(maxOrigin)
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
		{Path: kindPath("host.reenrol_required"), Code: errcode.FieldUnknown},
		{Path: kindPath("account.refused"), Code: codeKindLocked},
		{Path: kindPath(replyKind), Code: codeKindLocked},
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
		t.Run("kindPath keeps a key no element holds out", func(t *testing.T) {
			if got := kindPath(key); got != pathCustom {
				t.Errorf("kindPath(%q) = %q, want %q", key, got, pathCustom)
			}
		})
	}
}
