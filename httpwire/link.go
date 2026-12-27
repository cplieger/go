package httpwire

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/internal/wirelink"
	"github.com/cplieger/go/httpwire/jsonshape"
)

func init() {
	wirelink.Inspect = func(v any) wirelink.Built {
		a, _ := v.(*API)
		return wirelink.Built{Guard: a.o.guard, Version: a.version.String()}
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
	wirelink.Admitted = func(v any) (any, bool) {
		adm, _ := v.(Admission)
		return adm.p, adm.refusal == nil
	}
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

// unfilledBody is the type of an Offers that body, an answer of type t, leaves
// out though it has to hold it (unfilled), "" for none.
func unfilledBody(t reflect.Type, body []byte, asked bool) string {
	v := reflect.New(t)
	if !holdsOffers(t) || json.Unmarshal(body, v.Interface()) != nil {
		return ""
	}
	if o := unfilled(v.Elem(), asked); o != nil {
		return o.String()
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
	return refused
}
