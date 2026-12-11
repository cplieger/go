package words

import "strconv"

// ListForms join a list in one language: Two "{0} and {1}", Middle each pair
// but the last of a longer list, End its last pair, and More "{list} and
// {more} more".
type ListForms struct{ Two, Middle, End, More string }

// Join joins items: one alone, two through Two, more through Middle and
// then End.
func Join(items []string, f ListForms) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return pair(f.Two, items[0], items[1])
	}
	acc := items[0]
	for _, it := range items[1 : len(items)-1] {
		acc = pair(f.Middle, acc, it)
	}
	return pair(f.End, acc, items[len(items)-1])
}

func pair(form, a, b string) string {
	return Render(form, map[string]string{"0": a, "1": b})
}

// Count is one count key's tally and its count form, {n} in each string.
type Count struct {
	One   string
	Other string
	N     int
}

// Counts renders each count with at least one member through its form, in
// the order given, joined by f: the {counts} slot.
func Counts(cs []Count, f ListForms) string {
	items := make([]string, 0, len(cs))
	for _, c := range cs {
		if c.N <= 0 {
			continue
		}
		form := c.Other
		if c.N == 1 {
			form = c.One
		}
		items = append(items, Render(form, map[string]string{"n": strconv.Itoa(c.N)}))
	}
	return Join(items, f)
}

// List renders the {list} slot: named joined by f, then, when more values
// are left over, the more form ("" takes f.More) with {list} and {more}.
func List(named []string, more int, f ListForms, moreForm string) string {
	s := Join(named, f)
	if more <= 0 {
		return s
	}
	if moreForm == "" {
		moreForm = f.More
	}
	return Render(moreForm, map[string]string{"list": s, "more": strconv.Itoa(more)})
}
