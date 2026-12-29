// Package fields gives errcode.Field literals beside the struct literals that
// write codes.
package fields

import (
	"github.com/cplieger/go/core/errcode"
	hs "github.com/cplieger/go/httpserver/v3"
)

type fieldAlias = errcode.Field

type held struct {
	code errcode.Code
}

type embedded struct {
	errcode.Code
}

type heldPtr *held

var (
	_ = hs.ErrorResponse{Code: "envelope_code"}
	_ = errcode.Field{Path: "kind", Code: errcode.FieldRequired}
	_ = errcode.Field{nil, "kind", errcode.FieldUnknown}
	_ = fieldAlias{Path: "kind", Code: errcode.FieldRange}
	_ = []errcode.Field{{Path: "kind", Code: errcode.FieldEnum}}
	_ = []*errcode.Field{{Path: "kind", Code: errcode.FieldPattern}}
	_ = errcode.Field{Path: "name", Code: "own_row_code"}
	_ = held{code: "held_code"}
	_ = embedded{Code: "embedded_code"}
	_ = []*held{{code: "elided_ptr_code"}}
	_ = [1]*held{{code: "elided_array_ptr_code"}}
	_ = map[string]*held{"a": {code: "elided_map_ptr_code"}}
	_ = []heldPtr{{code: "named_ptr_code"}}
)
