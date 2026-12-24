package toast_test

import (
	"testing"

	"github.com/cplieger/go/apptest/importrules"
)

// engine is the root package and every internal package: toast's own
// domain, which an app links whether or not it serves toast's rows.
var engine = []string{".", "./internal/..."}

// importRules are the module's import rules. Each counts test files too, so
// no engine test reaches for an HTTP or access type either.
func importRules() []importrules.Rule {
	rules := make([]importrules.Rule, 0, 9)
	for _, m := range []string{
		"github.com/cplieger/go/httpwire/...",
		"github.com/cplieger/go/httpserver/...",
		"github.com/cplieger/go/sse/...",
		"github.com/cplieger/access/...",
	} {
		rules = append(rules, importrules.NotFrom(m, engine...).
			Because("the engine serves no HTTP and reads no access type; toasthttp and toastaccess do"))
	}
	return append(rules,
		importrules.OnlyFrom("./toasthttp/...", "./toasttest/...").
			Because("only the harness builds on the rows; the follower never does"),
		importrules.OnlyFrom("./toastaccess/...", "./toasthttp/...", "./toasttest/...").
			Because("only the adapters and the harness build on the follower"),
		importrules.OnlyFrom("github.com/cplieger/go/wiregen/...").
			Because("the TypeScript generator is a build tool, never linked into an app"),
		importrules.NotFrom("github.com/cplieger/bolttable/boltwire/...", engine...).
			Because("the engine takes bolttable's tables, never its HTTP rows"),
		importrules.NotFrom("github.com/cplieger/bolttable/v2/boltwire/...", engine...).
			Because("the engine takes bolttable's tables, never its HTTP rows"),
	)
}

func TestImportRules(t *testing.T) {
	importrules.Check(t, importRules())
}
