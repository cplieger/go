package toast

import (
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/words"
	"golang.org/x/text/language"
)

// languages picks a reader's best language among the table's.
type languages struct {
	matcher language.Matcher
	names   []string // the matcher's languages in its order, the default first
}

func newLanguages(w *Words) languages {
	names := []string{w.Default}
	for _, lang := range sortedKeys(w.Entries) {
		if lang != w.Default {
			names = append(names, lang)
		}
	}
	tags := make([]language.Tag, len(names))
	for i, n := range names {
		tags[i] = language.Make(n)
	}
	return languages{matcher: language.NewMatcher(tags), names: names}
}

// best answers the table language closest to lang, a BCP 47 tag, and the
// default language for "" or a tag no table language matches.
func (l *languages) best(lang string) string {
	tag, err := language.Parse(lang)
	if err != nil {
		return l.names[0]
	}
	_, i, conf := l.matcher.Match(tag)
	if conf == language.No {
		return l.names[0]
	}
	return l.names[i]
}

// reading is one reader's language, zone and now, which the words render in.
type reading struct {
	now  time.Time
	loc  *time.Location
	lang string
}

// entry answers the words entry key in r's language, else in the default
// language.
func (s *Service) entry(r *reading, key string) (Entry, bool) {
	w := &s.cfg.Table.Words
	if e, ok := w.Entries[r.lang][key]; ok {
		return e, true
	}
	e, ok := w.Entries[w.Default][key]
	return e, ok
}

// label answers a words key's Title in r's language, else the default
// language's, else the key itself.
func (s *Service) label(r *reading, key string) string {
	if e, ok := s.entry(r, key); ok && e.Title != "" {
		return e.Title
	}
	return key
}

func (s *Service) lists(r *reading) words.ListForms {
	w := &s.cfg.Table.Words
	f, ok := w.Lists[r.lang]
	if !ok {
		f = w.Lists[w.Default]
	}
	return words.ListForms(f)
}

func (s *Service) dates(r *reading) *words.DateForms {
	w := &s.cfg.Table.Words
	f, ok := w.Dates[r.lang]
	if !ok {
		f = w.Dates[w.Default]
	}
	df := words.DateForms(f)
	return &df
}

// slotText renders one fact value for a reader: a time through the date
// forms in the reader's zone, anything else as its text.
func (s *Service) slotText(r *reading, v any) string {
	if t, ok := v.(time.Time); ok {
		return words.Date(t, r.now, r.loc, s.dates(r))
	}
	return factText(v)
}

// rendered is a row's words for one reader.
type rendered struct{ title, body, action string }

// words renders row's words for r: a kind's own entry with its facts, or a
// fold's or digest's from its tallies.
func (s *Service) words(r *reading, k *Kind, row *store.Toast) rendered {
	if k.Name == capKind {
		return s.capWords(r, row)
	}
	return s.wordsOf(r, k, row, k.Words)
}

// capWords renders the cap's fold from Words.Capped with {n} and {app}.
func (s *Service) capWords(r *reading, row *store.Toast) rendered {
	w := &s.cfg.Table.Words
	e, ok := w.Capped[r.lang]
	if !ok {
		e = w.Capped[w.Default]
	}
	n, _ := row.Facts[factN].(int64)
	title, body := e.Title, e.Body
	if n != 1 {
		title, body = orElse(e.TitleOther, e.Title), orElse(e.BodyOther, e.Body)
	}
	slots := map[string]string{slotN: strconv.FormatInt(n, 10), slotApp: s.cfg.App}
	return rendered{
		title: words.Clip(words.Render(title, slots), words.TitleCap),
		body:  words.Clip(words.Render(body, slots), words.BodyCap),
	}
}

// wordsOf renders row's words from the entry key names, such as the kind's
// nameless variant.
func (s *Service) wordsOf(r *reading, k *Kind, row *store.Toast, key string) rendered {
	e, _ := s.entry(r, key)
	slots := make(map[string]string, len(row.Facts))
	title, body := e.Title, e.Body
	if isGatherer(k) {
		slots = s.gathererSlots(r, k, row.Facts)
		if n, _ := row.Facts[factN].(int64); n != 1 {
			title, body = orElse(e.TitleOther, e.Title), orElse(e.BodyOther, e.Body)
		}
	} else {
		for name, v := range row.Facts {
			slots[name] = s.slotText(r, v)
		}
	}
	return rendered{
		title:  words.Clip(words.Render(title, slots), words.TitleCap),
		body:   words.Clip(words.Render(body, slots), words.BodyCap),
		action: words.Clip(words.Render(e.Action, slots), words.ActionCap),
	}
}

func orElse(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// gathererSlots fills a fold's or digest's five slots from its tallies:
// {n}, {start}, {counts} in the order each count key's first member kind
// appears in the table, {list} with its "and {more} more", and {<By>}.
func (s *Service) gathererSlots(r *reading, gk *Kind, facts map[string]any) map[string]string {
	g := groupOf(gk)
	n, _ := facts[factN].(int64)
	slots := map[string]string{slotN: strconv.FormatInt(n, 10)}
	if start, ok := facts[factStart].(time.Time); ok {
		slots[slotStart] = s.slotText(r, start)
	}
	lists := s.lists(r)
	keys := s.countKeys(gk)
	counts := make([]words.Count, 0, len(keys))
	for _, key := range keys {
		c, _ := facts[factCount+key].(int64)
		e, _ := s.entry(r, key)
		counts = append(counts, words.Count{N: int(c), One: e.CountOne, Other: e.CountOther})
	}
	slots[slotCounts] = words.Counts(counts, lists)
	var named []string
	for i := 0; ; i++ {
		v, ok := facts[factList+strconv.Itoa(i)].(string)
		if !ok {
			break
		}
		named = append(named, v)
	}
	more, _ := facts[factListMore].(int64)
	e, _ := s.entry(r, gk.Words)
	slots[slotList] = words.List(named, int(more), lists, e.More)
	if g.By != "" {
		slots[g.By] = factText(facts[g.By])
	}
	return slots
}

// countKeys answers gk's members' count keys, each once, in the order its
// first member kind appears in the table.
func (s *Service) countKeys(gk *Kind) []string {
	var keys []string
	for i := range s.cfg.Table.Kinds {
		k := &s.cfg.Table.Kinds[i]
		if k.Into == gk.Name && !slices.Contains(keys, countKey(k)) {
			keys = append(keys, countKey(k))
		}
	}
	return keys
}
