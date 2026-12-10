package httpwire

import (
	"fmt"
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpwire/internal/wirelink"
)

func init() {
	wirelink.Inspect = func(v any) wirelink.Built {
		a, _ := v.(*API)
		return wirelink.Built{Guard: a.o.guard, Version: a.version}
	}
	wirelink.Primary = func(v any) int {
		ep, _ := v.(*Endpoint)
		return primaryStatus(ep)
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
		refused := []FieldError{}
		if f := wireJSON(body); f != nil {
			refused = append(refused, *f)
		} else {
			_, refused, _ = decodeAs(t, body, true)
		}
		out := make([]string, len(refused))
		for i, f := range refused {
			path := at
			if f.Path != "" {
				path = memberPath(at, f.Path)
			}
			out[i] = fmt.Sprintf("at %q: %s (%s)", path, f.Message, f.Code)
		}
		return out
	}
	wirelink.AllowKeyed = func() any { return withKeyed() }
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
