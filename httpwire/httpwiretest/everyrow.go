package httpwiretest

import (
	"maps"
	"slices"
	"strings"
)

// WithEveryRow proves that the test tries every row of the API's table, an
// adapter's among them: it fails each row whose handler no case ran. leftOut
// names the rows another test tries, each with the reason, such as "a stream,
// in TestEvents". A name that no row has, one with no reason and one that a
// case ran fail too. Passed more than once, the lists are joined.
func WithEveryRow(leftOut map[string]string) Option {
	return func(o *options) {
		if o.leftOut == nil {
			o.leftOut = map[string]string{}
		}
		maps.Copy(o.leftOut, leftOut)
	}
}

// everyRow fails t for each row that neither ran nor is left out, and for
// each name of leftOut that does not hold; a nil leftOut asks nothing.
func (c *checker) everyRow(leftOut map[string]string, ran map[string]bool) {
	if leftOut == nil {
		return
	}
	for _, ep := range c.order {
		if _, out := leftOut[ep.Name]; !out && !ran[ep.Name] {
			c.t.Errorf("httpwiretest: row %q (%s): no case ran its handler: give a case that the row takes, or name the row in WithEveryRow with the reason", ep.Name, pattern(c.table, ep))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(leftOut)) {
		switch {
		case c.rows[name] == nil:
			c.t.Errorf("httpwiretest: WithEveryRow leaves out %q, and the API's table has no row of that name", name)
		case strings.TrimSpace(leftOut[name]) == "":
			c.t.Errorf("httpwiretest: row %q: WithEveryRow leaves it out with no reason: say which test tries it", name)
		case ran[name]:
			c.t.Errorf("httpwiretest: row %q: WithEveryRow leaves it out, and a case ran it: take it off the list", name)
		}
	}
}
