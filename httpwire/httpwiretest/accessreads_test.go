package httpwiretest_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

func TestAccessReads(t *testing.T) {
	scoped := func(scope string, or ...string) httpwire.Access {
		return httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: scope, Or: or}
	}
	person := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true}
	ofPerson := person
	ofPerson.Scope = "operate"
	anyKey := httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}}
	for name, tc := range map[string]struct {
		want       string // "" for a read that the save's caller can make
		read, save httpwire.Access
	}{
		"the same scope":                  {read: scoped("operate"), save: scoped("operate")},
		"the save's scope opens the read": {read: scoped("read", "admin", "operate"), save: scoped("operate")},
		"another scope":                   {read: scoped("read"), save: scoped("operate"), want: "its scope operate alone does not open its read"},
		"other scopes":                    {read: scoped("read", "admin"), save: scoped("operate"), want: "its scope operate alone does not open its read"},
		"a save for persons alone":        {read: scoped("read"), save: ofPerson},
		"a read for everybody":            {read: httpwire.Access{Class: httpwire.Public}, save: scoped("operate")},
		"a read with no scope":            {read: anyKey, save: scoped("operate")},
		"a read for persons alone":        {read: person, save: scoped("operate"), want: "it takes an API key, and its read takes none"},
		"a save with no scope":            {read: scoped("read"), save: anyKey, want: "it asks for no scope, and its read asks for one"},
	} {
		t.Run(name, func(t *testing.T) {
			tb := matrixTable(t)
			at := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "me.get" })
			read, save := tb.Endpoints[at], tb.Endpoints[at]
			read.Name, read.Path, read.Access = "plan.get", "/plan", tc.read
			save.Name, save.Path, save.Access = "plan.save", "/plan", tc.save
			save.Method, save.IfMatch = http.MethodPut, true
			tb.Endpoints = append(tb.Endpoints, read, save)
			tb = described(tb)
			var rows []string
			for i := range tb.Endpoints {
				rows = append(rows, tb.Endpoints[i].Name)
			}
			api, err := httpwire.New(tb, scripted(tb, rows...), append(matrixOptions(t), httpwire.WithGuard(newMatrixGuard()), httpwire.WithSealer(sealed.New([32]byte{1})), httpwire.WithSchema(statedDoc(t, tb, nil)))...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			r := record(t, func(tb testing.TB) { httpwiretest.AccessReads(tb, api) })
			switch {
			case tc.want == "" && len(r.failures) != 0:
				t.Errorf("failures %q, want none", r.failures)
			case tc.want != "" && (len(r.failures) != 1 || !r.failed(`"plan.save"`, tc.want, `"plan.get"`)):
				t.Errorf("failures %q, want one with %q", r.failures, tc.want)
			}
		})
	}
}

func TestAccessReadsNeedsAnAPI(t *testing.T) {
	if r := record(t, func(tb testing.TB) { httpwiretest.AccessReads(tb, nil) }); !r.failed("needs an API") {
		t.Errorf("failures %q", r.failures)
	}
}
