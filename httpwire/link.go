package httpwire

import (
	"cmp"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire/internal/wirelink"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// endUnserved ends v, an Admission no binder gets.
func endUnserved(v any) {
	adm, _ := v.(Admission)
	for _, f := range slices.Backward(adm.ends) {
		if f != nil {
			f()
		}
	}
}

func init() {
	wirelink.Inspect = func(v any) wirelink.Built {
		a, _ := v.(*API)
		return wirelink.Built{Guard: a.o.guard, Version: a.version.String(), Schema: a.o.schema}
	}
	wirelink.OwnerProblems = func(v any) []error {
		o, _ := v.(*Owner)
		c := &tableChecker{t: &Table{}, owners: map[*Owner]bool{}}
		c.owner(o)
		return c.errs
	}
	wirelink.Stub = func(v any) any {
		ep, _ := v.(*Endpoint)
		return stubBinding(ep)
	}
	wirelink.PageProblem = pageProblem
	wirelink.Answer = func(t reflect.Type, body []byte, at string) []string {
		if len(body) == 0 {
			return []string{fmt.Sprintf("at %q: the body is empty", at)}
		}
		refused := answerRefusals(t, body)
		out := make([]string, len(refused))
		for i, f := range refused {
			path := at
			switch {
			case strings.HasPrefix(f.Path, "["):
				path = at + f.Path
			case f.Path != "":
				path = memberPath(at, f.Path)
			}
			message, _ := fixedMessage(f.Code)
			out[i] = fmt.Sprintf("at %q: %s (%s)", path, cmp.Or(message, "The value's type refuses it."), f.Code)
		}
		return out
	}
	wirelink.Unfilled = unfilledBody
	wirelink.BinderOnly = binderOnly
	wirelink.Heard = func(v any) (row string, holds bool) {
		ep, _ := v.(*Endpoint)
		return guardRow(ep), rowHolds(ep)
	}
	wirelink.NullOf = func(t reflect.Type) reflect.Type {
		v, _ := nullElem(t, jsonshape.SideRead)
		return v
	}
	wirelink.Findings = func(v any, each func(string, []string)) string {
		f, _ := v.(*Findings)
		for _, of := range f.found {
			each(string(of.code)+" at "+of.at, of.restOn)
		}
		for _, c := range f.closed {
			each(string(c.code)+" at "+c.at+", closing "+string(c.value)+",", c.restOn)
		}
		return f.wrong
	}
	wirelink.Admitted = func(v any) (any, bool) {
		adm, _ := v.(Admission)
		return adm.p, adm.refusal == nil
	}
	wirelink.SchemeOf = func(v any) string {
		adm, _ := v.(Admission)
		return adm.scheme
	}
	wirelink.End = endUnserved
	wirelink.Script = func(v any, h http.Handler, rows ...string) {
		a, _ := v.(*API)
		if a.scripts == nil {
			a.scripts = map[string]http.Handler{}
		}
		for _, row := range rows {
			a.scripts[row] = h
		}
	}
}

// missingOffers is an Offers that an answer leaves out, in a list or not.
type missingOffers struct {
	t      reflect.Type
	listed bool
}

// unfilledBody is the type of an Offers that body, an answer of type t, leaves
// out though it has to hold it: one of a thing by itself, and with asked one
// of a thing in a list; "" for none. It reads the finished JSON, so it needs no
// rule of the encoder's. One that an embedded pointer promotes is passed over,
// since the JSON does not say whether that pointer was nil.
func unfilledBody(t reflect.Type, body []byte, asked bool) string {
	if !holdsOffers(t) {
		return ""
	}
	_, w, _ := walkAs(t, body, jsonshape.SideWrite)
	for _, m := range w.unfilled {
		if asked || !m.listed {
			return m.t.String()
		}
	}
	return ""
}

// answerRefusals is what the answer check refuses in body, a non-empty
// answer of type t (wirelink.Answer words an empty one itself): a body that
// is not one strict JSON value (wireJSON), a member named twice included,
// which encoding/json can write, else what its walk refuses.
func answerRefusals(t reflect.Type, body []byte) []errcode.Field {
	if f := wireJSON(body, t, jsonshape.SideWrite); f != nil {
		return []errcode.Field{*f}
	}
	_, refused := decodeAs(t, body, jsonshape.SideWrite)
	return append(refused, strangeConditions(t, body)...)
}
