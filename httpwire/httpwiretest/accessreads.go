package httpwiretest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// AccessReads proves that the table lets an API key with the one right for a
// write with If-Match make the read at its path too, which answers the tag that
// the write has to send. It fails t where that read takes no key, or asks for
// another right: name the write's Scope in the read's [httpwire.Access.Or]. It
// asks no guard, which [AccessMatrix] does, and leaves out the rows that an
// adapter admits itself.
func AccessReads(t testing.TB, api *httpwire.API) {
	t.Helper()
	if api == nil {
		t.Fatal("httpwiretest: AccessReads needs an API")
		return
	}
	table := api.Table()
	for i := range table.Endpoints {
		save := &table.Endpoints[i]
		if !save.IfMatch || table.AdmittedBy(save) != "" {
			continue
		}
		for j := range table.Endpoints {
			read := &table.Endpoints[j]
			if read.Method != http.MethodGet || table.Path(read) != table.Path(save) || table.AdmittedBy(read) != "" {
				continue
			}
			if why := shutOut(save.Access, read.Access); why != "" {
				t.Errorf("httpwiretest: row %q: %s, and row %q has the tag that it must send", save.Name, why, read.Name)
			}
		}
	}
}

// shutOut is why a key that save admits cannot make read, "" where it can.
func shutOut(save, read httpwire.Access) string {
	scopes := read.Scopes()
	switch {
	case !takesKeys(save) || read.Class == httpwire.Public:
		return ""
	case !takesKeys(read):
		return "it takes an API key, and its read takes none"
	case len(scopes) == 0 || slices.Contains(scopes, save.Scope):
		return ""
	case save.Scope == "":
		return "it asks for no scope, and its read asks for one"
	}
	return "its scope " + save.Scope + " alone does not open its read"
}

func takesKeys(a httpwire.Access) bool {
	return a.Class == httpwire.Key || a.Class == httpwire.Scoped
}
