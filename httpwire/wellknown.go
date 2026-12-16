package httpwire

import (
	"net/url"
	"strings"
)

const wellKnownRoot = "/.well-known/"

func isWellKnown(path string) bool { return strings.HasPrefix(path, wellKnownRoot) }

// Path is the path the router serves ep at: a /.well-known/ row's own Path
// (RFC 8615), else the table's Prefix then the row's Path. wiregen names
// each row in the document and client by it.
func (t *Table) Path(ep *Endpoint) string {
	if isWellKnown(ep.Path) {
		return ep.Path
	}
	return t.Prefix + ep.Path
}

// wellKnown holds a /.well-known/ row to one literal suffix segment and the
// Public class. A path the gates refuse is left to shape, whose error does not
// quote it.
func (c *tableChecker) wellKnown(ep *Endpoint, at string) {
	suffix, ok := strings.CutPrefix(ep.Path, wellKnownRoot)
	if !ok || gatesRefusePath(ep.Path) {
		return
	}
	if strings.Contains(suffix, "/") || !isLiteralSegment(suffix) {
		c.fail("%s: path %q is under %s, so it is %s then one literal suffix segment (RFC 8615)", at, ep.Path, wellKnownRoot, wellKnownRoot)
	}
	if ep.Access.Class != Public {
		c.fail("%s: path %q is outside the Prefix, under %s, so the row is Public", at, ep.Path, wellKnownRoot)
	}
}

// wellKnownOnce refuses two rows declaring one /.well-known/ suffix, whatever
// their methods or sources, since each suffix names one registered resource.
// Suffixes compare once unescaped, as ServeMux matches them, so "%61" and
// "a" are one suffix. A path the gates refuse or one shape refuses is
// shape's to report.
func (c *tableChecker) wellKnownOnce(refs []*Endpoint) {
	by := map[string]*Endpoint{}
	for _, ep := range refs {
		if !isWellKnown(ep.Path) || gatesRefusePath(ep.Path) {
			continue
		}
		suffix, err := url.PathUnescape(ep.Path)
		if err != nil {
			continue
		}
		if prev := by[suffix]; prev != nil {
			c.fail("%s and %s both declare %s: a table declares each %s suffix once", rowAt(prev), rowAt(ep), ep.Path, wellKnownRoot)
			continue
		}
		by[suffix] = ep
	}
}
