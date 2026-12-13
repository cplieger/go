package httpwire

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// areas holds the table's and its adapters' Areas to the rows and sets the
// derived table's Areas: the table's own, then each adapter area a row is
// in, in Adapters order. Each area has one describer, whichever source its
// rows come from.
func (c *tableChecker) areas(refs []*Endpoint) {
	used := map[string]bool{}
	for _, ep := range refs {
		if area := rowArea(ep); area != "" {
			used[area] = true
		}
	}
	describer := map[string]string{}
	own := c.areaList(c.t.Areas, "", describer)
	for _, a := range own {
		if !used[a.Name] {
			c.fail("Areas describes %q, which no row is in", a.Name)
		}
	}
	for _, u := range c.t.Adapters {
		if u.Adapter == nil {
			continue
		}
		for _, a := range c.areaList(u.Adapter.Areas, u.Adapter.Name, describer) {
			if used[a.Name] {
				own = append(own, a)
			}
		}
	}
	c.undescribed(refs, describer)
	c.t.Areas = own
}

// undescribed refuses each area a row is in that no source describes,
// naming its first row.
func (c *tableChecker) undescribed(refs []*Endpoint, describer map[string]string) {
	reported := map[string]bool{}
	for _, ep := range refs {
		if area := rowArea(ep); area != "" && describer[area] == "" && !reported[area] {
			reported[area] = true
			c.fail("%s is in area %q, which no Areas entry of the table or its adapters describes", rowAt(ep), area)
		}
	}
}

// rowArea answers ep's area, or "" for a name the name check refuses.
func rowArea(ep *Endpoint) string {
	if area, _, _ := strings.Cut(ep.Name, "."); isNameSegment(area) {
		return area
	}
	return ""
}

// areaList checks one source's Areas, answering its valid entries and
// recording each in describer as "the table" or the adapter it names.
func (c *tableChecker) areaList(list []Area, adapter string, describer map[string]string) []Area {
	at, by := "", "the table"
	if adapter != "" {
		at, by = fmt.Sprintf("adapter %q: ", adapter), fmt.Sprintf("adapter %q", adapter)
	}
	var out []Area
	for i, a := range list {
		switch prev := describer[a.Name]; {
		case a.Name == "":
			c.fail("%sAreas[%d] has no name", at, i)
		case !isNameSegment(a.Name):
			c.fail("%sarea %q: the name is not one row-name segment", at, a.Name)
		case prev == by:
			c.fail("%sarea %q is described twice", at, a.Name)
		case prev == "the table":
			c.fail("area %q is described by the table and %s", a.Name, by)
		case prev != "":
			c.fail("area %q is described by adapters %s and %q", a.Name, strings.TrimPrefix(prev, "adapter "), adapter)
		case strings.TrimSpace(a.Description) == "":
			describer[a.Name] = by
			c.fail("%sarea %q has no description", at, a.Name)
		case !utf8.ValidString(a.Description):
			describer[a.Name] = by
			c.fail("%sarea %q: the description is not valid UTF-8", at, a.Name)
		default:
			describer[a.Name] = by
			out = append(out, a)
		}
	}
	return out
}
