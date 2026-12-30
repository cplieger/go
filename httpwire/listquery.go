package httpwire

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/textfold"
)

// Search is what a person types to find rows, in the query parameter q. Every
// piece of it has to stand somewhere in the fields that the row Searches, without
// case and accents (docs/concepts/searching.md).
type Search string

// Bytes bounds the text.
func (Search) Bytes() (lo, hi int) { return 1, 256 }

// quotes are the marks around a phrase, those of a keyboard and what a phone
// writes for them. The first three stand behind or inside of a word too, as in
// 12" and צה"ל, and open a phrase only where no word runs up to them.
const (
	wordQuotes = "\"”＂"
	quotes     = wordQuotes + "“„«»"
)

// Pieces are the words of s and what stands in double quotes, each as
// [textfold.Fold] writes it. A row is found when each of them is a part of one of
// its folded fields: in SQLite (instr(title_folded, ?1) or instr(path_folded, ?1))
// for each of them. There is none in an s that is empty or has only signs that
// the fold leaves out, and then every row is found.
func (s Search) Pieces() []string {
	var all []string
	add := func(text string) {
		if p := textfold.Fold(text); strings.TrimSpace(p) != "" && !slices.Contains(all, p) {
			all = append(all, p)
		}
	}
	words := func(text string) {
		for w := range strings.FieldsSeq(text) {
			add(w)
		}
	}
	text, from := string(s), 0
	for i := 0; i < len(text); {
		open, n := utf8.DecodeRuneInString(text[i:])
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		if !strings.ContainsRune(quotes, open) || strings.ContainsRune(wordQuotes, open) && unicode.In(before, unicode.L, unicode.M, unicode.N) {
			i += n
			continue
		}
		size := strings.IndexAny(text[i+n:], quotes)
		if size < 0 {
			break // a quote that is not closed is a letter
		}
		words(text[from:i])
		add(strings.Join(strings.Fields(text[i+n:i+n+size]), " "))
		_, end := utf8.DecodeRuneInString(text[i+n+size:])
		i += n + size + end
		from = i
	}
	words(text[from:])
	return all
}

// Finds reports whether s finds a row with these fields, for a list that is
// searched in memory.
func (s Search) Finds(fields ...string) bool {
	pieces := s.Pieces()
	if len(pieces) == 0 {
		return true
	}
	folded := make([]string, len(fields))
	for i, f := range fields {
		folded[i] = textfold.Fold(f)
	}
	for _, p := range pieces {
		if !slices.ContainsFunc(folded, func(f string) bool { return strings.Contains(f, p) }) {
			return false
		}
	}
	return true
}

// BestMatch is the order that has the best hits of a search first, for a list
// that knows which these are. It has no other direction.
const BestMatch = "match"

// Orders are the Values of the type of a list's sort parameter. A name goes up,
// and with a - in front of it down, and a list takes each in both directions.
// first is the order of a list that nobody sorts:
//
//	func (noteSort) Values() []string { return httpwire.Orders("-updated", "title") }
func Orders(first string, more ...string) []string {
	var all []string
	for _, o := range append([]string{first}, more...) {
		all = append(all, o)
		if o != BestMatch {
			all = append(all, turned(o))
		}
	}
	return all
}

func turned(order string) string {
	if name, down := strings.CutPrefix(order, "-"); down {
		return name
	}
	return "-" + order
}

// OrderOf is the order a list answers in: the one of sort, or without one
// [BestMatch] while q looks for something and the list has it, and else the first
// one. Where q looks for nothing, BestMatch is the first other one. The app adds a
// unique column behind it, so that no row is lost between two pages.
func OrderOf[S interface {
	~string
	Values() []string
}](sort S, q Search) (name string, down bool) {
	o, all := string(sort), sort.Values()
	switch searched := len(q.Pieces()) > 0; {
	case searched && o == "" && slices.Contains(all, BestMatch):
		o = BestMatch
	case o == "" || o == BestMatch && !searched:
		o = all[slices.IndexFunc(all, func(v string) bool { return v != BestMatch })]
	}
	return strings.CutPrefix(o, "-")
}

// AskCounts is embedded in the Query of a list whose answer embeds [Counted]:
// the handler counts only when Counts is true.
type AskCounts struct {
	// Counts also asks how many rows there are for each value of a filter.
	Counts bool `json:"counts,omitempty"`
}

// Tally is a number of rows.
type Tally int64

// Range is that of a list's total.
func (Tally) Range() (lo, hi int64) { return 0, maxTotal }

// Counted is embedded in the answer of a list beside its [List].
type Counted struct {
	// Counts are, for each filter and each of its values, how many rows there would
	// be with that value in place of the filter's own. It is left out when nobody
	// asked.
	Counts map[string]map[string]Tally `json:"counts,omitzero"`
	// CountsMore names the filters that have more values than are counted here.
	CountsMore []string `json:"counts_more,omitzero"`
}

// sortName is the query parameter that takes an order.
const sortName = "sort"

// maxCounted is how many values of a filter an answer counts, the most frequent.
const maxCounted = 100

// Count sets the numbers behind a filter, by its values. Of more than 100 it
// keeps the most frequent, and CountsMore names the filter.
func (c *Counted) Count(filter string, rows map[string]int64) {
	most := slices.SortedFunc(maps.Keys(rows), func(a, b string) int {
		return cmp.Or(cmp.Compare(rows[b], rows[a]), strings.Compare(a, b))
	})
	if len(most) > maxCounted {
		most = most[:maxCounted]
		c.CountsMore = append(c.CountsMore, filter)
	}
	if c.Counts == nil {
		c.Counts = map[string]map[string]Tally{}
	}
	c.Counts[filter] = make(map[string]Tally, len(most))
	for _, v := range most {
		c.Counts[filter][v] = Tally(rows[v])
	}
}

var (
	searchType    = reflect.TypeFor[Search]()
	askCountsType = reflect.TypeFor[AskCounts]()
	countedType   = reflect.TypeFor[Counted]()
)

// inOneForm reports whether a caller of ep can search, sort or count.
func inOneForm(ep *Endpoint) bool {
	_, counts := embedIndex(ep.Query, askCountsType)
	return counts || slices.ContainsFunc(queryFields(ep), func(f textField) bool { return deref(f.typ) == searchType || f.name == sortName })
}

func queryFields(ep *Endpoint) []textField {
	if ep.Query == nil || ep.Query == noneType {
		return nil
	}
	fields, _ := textFields(ep.Query)
	return fields
}

// queryProblems says where ep's query leaves the one form of all lists: q is a
// Search and sort takes Orders, and nothing else is.
func queryProblems(ep *Endpoint) []string {
	var p []string
	searches := false
	fields := queryFields(ep)
	for i := range fields {
		name, t := fields[i].name, deref(fields[i].typ)
		if (name == "q") != (t == searchType) {
			p = append(p, fmt.Sprintf("the query parameter %q is a %v; q is an httpwire.Search, and no other one is", name, t))
		}
		searches = searches || t == searchType
		if name == sortName {
			p = append(p, ordersProblem(t)...)
		}
	}
	if len(ep.Searches) > 0 && !searches {
		p = append(p, "Searches names fields, and the Query has no q")
	}
	for i, f := range ep.Searches {
		if !isCode(f) || slices.Contains(ep.Searches[:i], f) {
			p = append(p, fmt.Sprintf("Searches names %q, which is no name of a field or is named twice", f))
		}
	}
	_, asks := embedIndex(ep.Query, askCountsType)
	_, counts := embedIndex(bodyOf(ep), countedType)
	named := slices.ContainsFunc(fields, func(f textField) bool { return f.name == "counts" })
	if asks != counts || ep.List && named != asks {
		p = append(p, "a list that counts embeds httpwire.AskCounts in its Query and httpwire.Counted in its Response, both or neither")
	}
	return p
}

// ordersOf are the orders of a list, nil for one with a single order.
func ordersOf(ep *Endpoint) []string {
	for _, f := range queryFields(ep) {
		if f.name == sortName {
			vals, _ := EnumValues(deref(f.typ))
			return vals
		}
	}
	return nil
}

// ordersProblem refuses a sort whose values are not those of Orders.
func ordersProblem(t reflect.Type) []string {
	vals, ok := EnumValues(t)
	if !ok {
		return []string{fmt.Sprintf("the query parameter sort is a %v without Values; give it those of httpwire.Orders", t)}
	}
	if !slices.ContainsFunc(vals, func(v string) bool { return v != BestMatch }) {
		return []string{fmt.Sprintf("%v has no order for a list that nobody searches; give httpwire.Orders another one than BestMatch", t)}
	}
	for _, v := range vals {
		if !isCode(strings.TrimPrefix(v, "-")) || v != BestMatch && !slices.Contains(vals, turned(v)) || v == turned(BestMatch) {
			return []string{fmt.Sprintf("the values of %v have %q, which is no name, has no other direction, or is a best match turned round; take them from httpwire.Orders", t, v)}
		}
	}
	return nil
}
