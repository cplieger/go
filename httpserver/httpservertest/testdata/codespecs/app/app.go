package app

import (
	"net/http"

	"github.com/cplieger/go/core/errcode"
	hs "github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpserver/v3/httpservertest/testdata/codespecs/codes"
	"github.com/cplieger/go/httpserver/v3/httpservertest/testdata/codespecs/lookalike"
)

const (
	constCode errcode.Code = "const_code"
	notACode               = "not a code"
)

type refuser func(w http.ResponseWriter, code errcode.Code, msg string)

type config struct {
	respond hs.ErrorResponder
	deny    refuser
	code    errcode.Code
	msg     string
}

func newConfig() *config {
	return &config{code: "field_code", msg: notACode}
}

func withCode(code errcode.Code) func(*config) {
	return func(c *config) { c.code = code }
}

var _ = withCode("option_code")

func (c *config) serve(w http.ResponseWriter, r *http.Request) {
	hs.WriteError(w, r, http.StatusNotFound, "literal_code", notACode)
	hs.WriteError(w, r, http.StatusConflict, constCode, "m")
	hs.WriteError(w, r, http.StatusConflict, errcode.Code("converted_code"), "m")
	hs.WriteError(w, r, http.StatusConflict, c.code, "not followed")
	c.respond(w, r, http.StatusGone, "responder_code", "m")
	c.deny(w, "func_type_code", "m")
	hs.WriteErrorBody(w, http.StatusConflict, hs.NewErrorResponse(r, "constructor_code", "m"))
	hs.WriteErrorBody(w, http.StatusConflict, hs.ErrorResponse{Code: "envelope_code"})
	http.Error(w, "plain_error_text", http.StatusTeapot)
	hs.WriteError(w, r, http.StatusConflict, codes.Shared, "imported constant")
	hs.WriteError(w, r, http.StatusConflict, codes.Concatenated, "concatenation")
	hs.WriteError(w, r, http.StatusConflict, (errcode.Code)("paren_"+"code"), "m")
	codes.Register("registered_code")
	codes.Responder{}.Respond(w, r, http.StatusGone, "other_value_code", "m")
	_ = codes.Spec{Code: "other_struct_code"}
	_ = codes.Row{Codes: []errcode.Code{"row_list_code", codes.Shared}}
	_ = row{[2]errcode.Code{"array_code"}}
	_ = map[errcode.Code]int{"map_key_code": 1}
	_ = []errcode.Code{"bare_list_code"}
	_ = pair{"positional_code", 1}
	c.warn(w, "variadic_code", "second_variadic_code")
	c.refuse(w, "lookalike_arg_code", "m")
	_ = lookalike.Holder{Code: "lookalike_field_code"}
}

type row struct {
	codes [2]errcode.Code
}

type pair struct {
	code errcode.Code
	n    int
}

func (*config) warn(_ http.ResponseWriter, codes ...errcode.Code) {}

// refuse takes a Code named as errcode's from another package path.
func (*config) refuse(_ http.ResponseWriter, _ lookalike.Code, _ string) {}
