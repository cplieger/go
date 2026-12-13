package httpwire

import "strings"

const wellKnownRoot = "/.well-known/"

func isWellKnown(path string) bool { return strings.HasPrefix(path, wellKnownRoot) }

// fullPath is the path ep is served at: a /.well-known/ row's own, else
// the table's Prefix then the row's Path.
func fullPath(prefix string, ep *Endpoint) string {
	if isWellKnown(ep.Path) {
		return ep.Path
	}
	return prefix + ep.Path
}

func (c *tableChecker) wellKnown(ep *Endpoint, at string) {
	suffix, ok := strings.CutPrefix(ep.Path, wellKnownRoot)
	if !ok {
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
func (c *tableChecker) wellKnownOnce(refs []*Endpoint) {
	by := map[string]*Endpoint{}
	for _, ep := range refs {
		if !isWellKnown(ep.Path) {
			continue
		}
		if prev := by[ep.Path]; prev != nil {
			c.fail("%s and %s both declare %s: a table declares each %s suffix once", rowAt(prev), rowAt(ep), ep.Path, wellKnownRoot)
			continue
		}
		by[ep.Path] = ep
	}
}
