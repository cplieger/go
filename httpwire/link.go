package httpwire

import (
	"net/http"

	"github.com/cplieger/go/httpwire/internal/wirelink"
)

func init() {
	wirelink.Inspect = func(v any) wirelink.Built {
		a, _ := v.(*API)
		return wirelink.Built{Schema: a.schema, Guard: a.o.guard, Version: a.version}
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
	wirelink.AllowKeyed = func() any { return withKeyed() }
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
