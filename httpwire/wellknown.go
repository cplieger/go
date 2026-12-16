package httpwire

import (
	"net/url"
	"strings"
)

// wellKnownName is the first segment of an RFC 8615 path, as written.
const wellKnownName = ".well-known"

const wellKnownRoot = "/" + wellKnownName + "/"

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
// Public class. A Path scanRoute refuses is shape's to report.
func (c *tableChecker) wellKnown(ep *Endpoint, at string) {
	if !isWellKnown(ep.Path) {
		return
	}
	if _, f := pathWildcards(ep.Path); f != nil {
		return
	}
	if _, ok := wellKnownSuffix(ep.Path); !ok {
		c.fail("%s: Path is under %s, so it is %s then one literal suffix segment (RFC 8615)", at, wellKnownRoot, wellKnownRoot)
	}
	if ep.Access.Class != Public {
		c.fail("%s: Path is under %s, outside the Prefix, so the row is Public", at, wellKnownRoot)
	}
}

// wellKnownSuffix answers the suffix of a /.well-known/ path scanRoute
// passed, unescaped as ServeMux matches it, when it is one literal segment.
// The literal is valid percent-encoding with no encoded "/", so one unescape
// gives the segment ServeMux compares: "%61" and "a" are one suffix, and
// "%252F" stays the text "%2F".
func wellKnownSuffix(path string) (string, bool) {
	suffix, _ := strings.CutPrefix(path, wellKnownRoot)
	if strings.Contains(suffix, "/") || strings.HasPrefix(suffix, "{") {
		return "", false
	}
	decoded, err := url.PathUnescape(suffix)
	return decoded, err == nil
}

// wellKnownOnce refuses two rows declaring one /.well-known/ suffix, whatever
// their methods or sources, since each suffix names one registered resource.
// Only a valid literal suffix is keyed; shape and wellKnown report the rest.
// scanRoute refuses every other spelling of the root, so these rows are every
// row the router serves under /.well-known/.
func (c *tableChecker) wellKnownOnce(refs []*Endpoint) {
	by := map[string]*Endpoint{}
	for _, ep := range refs {
		if !isWellKnown(ep.Path) {
			continue
		}
		if _, f := pathWildcards(ep.Path); f != nil {
			continue
		}
		suffix, ok := wellKnownSuffix(ep.Path)
		if !ok {
			continue
		}
		if prev := by[suffix]; prev != nil {
			c.fail("%s and %s declare one %s suffix: a table declares each once", rowAt(prev), rowAt(ep), wellKnownRoot)
			continue
		}
		by[suffix] = ep
	}
}
