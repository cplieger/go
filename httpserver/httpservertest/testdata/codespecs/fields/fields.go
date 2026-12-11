// Package fields gives errcode.Field literals, whose codes are field codes,
// beside the struct literals that write codes.
package fields

import (
	"github.com/cplieger/go/errcode"
	hs "github.com/cplieger/go/httpserver/v3"
)

type fieldAlias = errcode.Field

type held struct {
	code errcode.Code
}

type embedded struct {
	errcode.Code
}

var (
	_ = hs.ErrorResponse{Code: "envelope_code"}
	_ = errcode.Field{Path: "kind", Code: errcode.FieldRequired}
	_ = errcode.Field{nil, "kind", errcode.FieldUnknown}
	_ = fieldAlias{Path: "kind", Code: errcode.FieldRange}
	_ = []errcode.Field{{Path: "kind", Code: errcode.FieldEnum}}
	_ = held{code: "held_code"}
	_ = embedded{Code: "embedded_code"}
)
