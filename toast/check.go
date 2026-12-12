package toast

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/toast/internal/words"
	"golang.org/x/text/language"
)

// The table's limits.
const (
	maxKinds      = 200
	maxPresets    = 3
	maxShow       = 5
	maxFactCap    = 200
	sampleTitle   = 40
	sampleBody    = 120
	securityGroup = "account_security"
)

var (
	kindName = regexp.MustCompile(`^[a-z0-9_.]{1,48}$`)
	factName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// The slots toast fills in a fold's or digest's words and subject.
const (
	slotN      = "n"
	slotCounts = "counts"
	slotList   = "list"
	slotStart  = "start"
	slotWindow = "window"
	slotDate   = "date"
	slotApp    = "app" // the server-written texts' Config.App
)

// CheckTable reports every declaration error at once, joined. It is the
// table's own test and New runs it again.
func CheckTable(t *Table) error {
	if t == nil {
		return errors.New("toast: nil table")
	}
	c := newChecker(t)
	c.checkTable()
	for i := range t.Kinds {
		c.checkKind(&t.Kinds[i])
	}
	c.checkFilters()
	c.checkLanguages()
	return errors.Join(c.errs...)
}

type checker struct {
	t          *Table
	kinds      map[string]*Kind
	members    map[string][]*Kind
	presets    map[string]int
	categories map[string]bool
	filters    map[string]bool
	named      map[string]bool // filters some kind names
	errs       []error
}

func newChecker(t *Table) *checker {
	c := &checker{
		t:          t,
		kinds:      map[string]*Kind{},
		members:    map[string][]*Kind{},
		presets:    map[string]int{},
		categories: map[string]bool{},
		filters:    map[string]bool{},
		named:      map[string]bool{},
	}
	for i := range t.Kinds {
		k := &t.Kinds[i]
		if _, dup := c.kinds[k.Name]; dup {
			c.add("kind %q: duplicate name", k.Name)
			continue
		}
		c.kinds[k.Name] = k
		if k.Into != "" {
			c.members[k.Into] = append(c.members[k.Into], k)
		}
	}
	return c
}

func (c *checker) add(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf("toast: "+format, args...))
}

func (c *checker) checkTable() {
	c.checkPresets()
	for _, g := range c.t.Categories {
		if c.categories[g.ID] || g.ID == "" {
			c.add("category %q: empty or duplicate id", g.ID)
		}
		c.categories[g.ID] = true
	}
	for _, f := range c.t.Filters {
		if c.filters[f.ID] || !factName.MatchString(f.ID) {
			c.add("filter %q: malformed or duplicate id", f.ID)
		}
		c.filters[f.ID] = true
	}
	if len(c.t.Kinds) > maxKinds {
		c.add("%d kinds, over %d", len(c.t.Kinds), maxKinds)
	}
}

func (c *checker) checkPresets() {
	for i, p := range c.t.Presets {
		if _, dup := c.presets[p.ID]; dup || p.ID == "" {
			c.add("preset %q: empty or duplicate id", p.ID)
		}
		c.presets[p.ID] = i
	}
	if n := len(c.t.Presets); n < 1 || n > maxPresets {
		c.add("%d presets, want 1 to %d", n, maxPresets)
	}
	if _, ok := c.presets[c.t.Default]; !ok {
		c.add("default preset %q is not declared", c.t.Default)
	}
}

func (c *checker) checkKind(k *Kind) {
	switch {
	case k.Name == replyKind, k.Name == capKind:
		c.add("kind %q: the name is toast's built-in kind", k.Name)
	case !kindName.MatchString(k.Name):
		c.add("kind %q: malformed name", k.Name)
	}
	c.checkFields(k)
	c.checkFacts(k)
	c.checkFilter(k)
	c.checkWords(k)
	switch {
	case k.Fold != nil && k.Digest != nil:
		c.add("kind %q: both Fold and Digest", k.Name)
	case k.Fold != nil || k.Digest != nil:
		c.checkGatherer(k)
	default:
		c.checkSlots(k)
	}
	if k.Into != "" {
		c.checkMember(k)
	} else if k.Count != "" {
		c.add("kind %q: Count with no Into", k.Name)
	}
}

func (c *checker) checkFields(k *Kind) {
	if !k.Level.valid() {
		c.add("kind %q: Level %d is not Critical, Important or Info", k.Name, k.Level)
	}
	if k.Tone > ToneDanger {
		c.add("kind %q: Tone %d is not declared", k.Name, k.Tone)
	}
	switch k.Locked {
	case Unlocked:
	case LockedBoth:
		if k.Category != securityGroup {
			c.add("kind %q: LockedBoth outside the %s category", k.Name, securityGroup)
		}
	case LockedInApp:
		c.add("kind %q: LockedInApp is the reply kind's alone", k.Name)
	default:
		c.add("kind %q: Locked %d is not declared", k.Name, k.Locked)
	}
	c.checkRoute(k)
	if !c.categories[k.Category] {
		c.add("kind %q: category %q is not declared", k.Name, k.Category)
	}
	if _, ok := c.presets[k.Preset]; k.Preset != "" && !ok {
		c.add("kind %q: preset %q is not declared", k.Name, k.Preset)
	}
	if k.Read == "" {
		c.add("kind %q: no Read", k.Name)
	}
	if strings.TrimSpace(k.Why) == "" {
		c.add("kind %q: no Why", k.Name)
	}
	if k.TTL < 0 || k.Hold < 0 {
		c.add("kind %q: a negative TTL or Hold", k.Name)
	}
}

func (c *checker) checkRoute(k *Kind) {
	switch {
	case k.Route == "":
		c.add("kind %q: no Route", k.Name)
	case !rootRelative(k.Route):
		c.add("kind %q: Route %q is not root-relative", k.Name, k.Route)
	}
}

func (c *checker) checkFacts(k *Kind) {
	seen := map[string]bool{}
	for _, f := range k.Facts {
		if !factName.MatchString(f.Name) || seen[f.Name] {
			c.add("kind %q: fact %q: malformed or duplicate name", k.Name, f.Name)
		}
		seen[f.Name] = true
		if f.Cap < 1 || f.Cap > maxFactCap {
			c.add("kind %q: fact %q: cap %d outside 1 to %d", k.Name, f.Name, f.Cap, maxFactCap)
		}
	}
	for _, m := range k.Material {
		if !seen[m] {
			c.add("kind %q: material %q is not a declared fact", k.Name, m)
		}
	}
}

func (c *checker) checkFilter(k *Kind) {
	if k.Filter == "" {
		return
	}
	c.named[k.Filter] = true
	if !c.filters[k.Filter] {
		c.add("kind %q: filter %q is not declared", k.Name, k.Filter)
	}
	if k.Locked == LockedBoth {
		c.add("kind %q: a Filter on a LockedBoth kind", k.Name)
	}
	switch f, ok := fact(k, k.Filter); {
	case !ok:
		c.add("kind %q: filter %q is not among its Facts", k.Name, k.Filter)
	case f.Time:
		c.add("kind %q: filter %q names a Time fact", k.Name, k.Filter)
	}
}

func (c *checker) checkFilters() {
	for _, f := range c.t.Filters {
		if !c.named[f.ID] {
			c.add("filter %q: no kind names it", f.ID)
		}
	}
}

func fact(k *Kind, name string) (Fact, bool) {
	i := slices.IndexFunc(k.Facts, func(f Fact) bool { return f.Name == name })
	if i < 0 {
		return Fact{}, false
	}
	return k.Facts[i], true
}

// entries answers k's words entries in every language: its Words key's and
// its nameless variant's.
func (c *checker) entries(k *Kind) []*Entry {
	var es []*Entry
	for _, lang := range sortedKeys(c.t.Words.Entries) {
		for _, key := range []string{k.Words, k.Private} {
			if e, ok := c.t.Words.Entries[lang][key]; ok && key != "" {
				es = append(es, &e)
			}
		}
	}
	return es
}

// templates answers e's five templates.
func (e *Entry) templates() []string {
	return []string{e.Title, e.Body, e.Action, e.TitleOther, e.BodyOther}
}

// usedSlots answers every slot k's words, subject and route use.
func (c *checker) usedSlots(k *Kind) map[string]bool {
	used := map[string]bool{}
	tpls := []string{k.Subject, k.Route}
	for _, e := range c.entries(k) {
		tpls = append(tpls, e.templates()...)
	}
	for _, tpl := range tpls {
		for _, s := range words.Slots(tpl) {
			used[s] = true
		}
	}
	return used
}

// checkSlots holds an app-raised kind's slots to its facts: every slot names
// a declared fact, and every fact is used, other than those toast reads
// itself (the filter's, and a member's group facts).
func (c *checker) checkSlots(k *Kind) {
	used := c.usedSlots(k)
	for _, s := range sortedKeys(used) {
		if _, ok := fact(k, s); !ok {
			c.add("kind %q: slot {%s} names no declared fact", k.Name, s)
		}
	}
	exempt := map[string]bool{k.Filter: true}
	if g := c.groupOf(k); g != nil {
		exempt[g.By], exempt[g.List], exempt[g.Label] = true, true, true
	}
	for _, f := range k.Facts {
		if !used[f.Name] && !exempt[f.Name] {
			c.add("kind %q: fact %q is not used by its words, subject or route", k.Name, f.Name)
		}
	}
}

// groupOf answers the Group of the fold or digest k gathers into, or nil.
func (c *checker) groupOf(k *Kind) *Group {
	into, ok := c.kinds[k.Into]
	switch {
	case !ok || k.Into == "":
		return nil
	case into.Fold != nil:
		return &into.Fold.Group
	case into.Digest != nil:
		return &into.Digest.Group
	}
	return nil
}

func (c *checker) checkWords(k *Kind) {
	def := c.t.Words.Entries[c.t.Words.Default]
	if _, ok := def[k.Words]; !ok || k.Words == "" {
		c.add("kind %q: no words %q in the default language", k.Name, k.Words)
	}
	if _, ok := def[k.Private]; k.Private != "" && !ok {
		c.add("kind %q: no nameless words %q in the default language", k.Name, k.Private)
	}
	switch _, ok := def[k.Label]; {
	case k.Label == "":
		c.add("kind %q: no Label", k.Name)
	case !ok:
		c.add("kind %q: no label words %q in the default language", k.Name, k.Label)
	}
	for _, lang := range sortedKeys(c.t.Words.Entries) {
		for _, key := range []string{k.Words, k.Private} {
			if e, ok := c.t.Words.Entries[lang][key]; ok && key != "" {
				c.checkSamples(k, lang, key, &e)
			}
		}
	}
}

// checkSamples renders e with each of its samples, or with none, and holds
// the result to the 40, 120 and 16 budgets.
func (c *checker) checkSamples(k *Kind, lang, key string, e *Entry) {
	samples := e.Samples
	if len(samples) == 0 {
		samples = []map[string]any{nil}
	}
	df, hasDates := c.t.Words.Dates[lang]
	wdf := words.DateForms(df)
	for i, s := range samples {
		slots := map[string]string{}
		for name, v := range s {
			text, err := sampleText(k, name, v, &wdf, hasDates)
			if err != nil {
				c.add("kind %q: %s words %q sample %d: %v", k.Name, lang, key, i, err)
				continue
			}
			slots[name] = text
		}
		budget := func(field, tpl string, n int) {
			if got := utf8.RuneCountInString(words.Render(tpl, slots)); got > n {
				c.add("kind %q: %s words %q sample %d: %s is %d characters, over %d", k.Name, lang, key, i, field, got, n)
			}
		}
		budget("Title", e.Title, sampleTitle)
		budget("TitleOther", e.TitleOther, sampleTitle)
		budget("Body", e.Body, sampleBody)
		budget("BodyOther", e.BodyOther, sampleBody)
		budget("Action", e.Action, words.ActionCap)
	}
}

// sampleText renders one sample value as a raise would: clipped at its
// fact's cap, and a time in its widest date form.
func sampleText(k *Kind, name string, v any, df *words.DateForms, hasDates bool) (string, error) {
	f, declared := fact(k, name)
	if !declared {
		f = Fact{Name: name, Cap: maxFactCap}
	}
	if t, ok := v.(time.Time); ok {
		if !hasDates {
			return "", errors.New("a time with no DateForms")
		}
		return words.Widest(t, df), nil
	}
	if f.Time {
		return "", fmt.Errorf("fact %q is a Time fact and its sample is %T", name, v)
	}
	text, ok := factString(v)
	if !ok {
		return "", fmt.Errorf("fact %q has type %T", name, v)
	}
	return words.Clip(text, f.Cap), nil
}

// factString answers a non-time fact value's text: a string, int, int64 or
// bool.
func factString(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

// checkGatherer holds a fold or digest kind to its shape.
func (c *checker) checkGatherer(k *Kind) {
	members := c.members[k.Name]
	if len(members) == 0 {
		c.add("kind %q: a fold or digest with no member", k.Name)
	}
	if len(k.Facts) > 0 || len(k.Material) > 0 || k.Hold != 0 || k.Filter != "" || k.Receivers != 0 || k.RaiseAfterClear {
		c.add("kind %q: a fold or digest declares Facts, Material, Hold, Filter, Receivers or RaiseAfterClear", k.Name)
	}
	if k.Into != "" {
		c.add("kind %q: an Into on a fold or digest", k.Name)
	}
	var g *Group
	if k.Fold != nil {
		g = &k.Fold.Group
		c.checkFold(k)
	} else {
		g = &k.Digest.Group
		c.checkDigest(k)
	}
	c.checkGroup(k, g, members)
	c.checkGathererWords(k, g)
	c.checkGathererSubject(k, g)
	for _, s := range words.Slots(k.Route) {
		if s != g.By || g.By == "" {
			c.add("kind %q: route slot {%s} is not {<By>}", k.Name, s)
		}
	}
	c.checkMembersOf(k, members)
}

// checkMembersOf holds members to their fold's or digest's Read, and a
// window fold's or digest's members to a preset no quieter than its own,
// since such a member has no surface of its own.
func (c *checker) checkMembersOf(k *Kind, members []*Kind) {
	quiet := k.Digest != nil || k.Fold.Mode == FoldWindow
	for _, m := range members {
		if m.Read != k.Read {
			c.add("kind %q: member %q reads %q, its fold or digest %q", k.Name, m.Name, m.Read, k.Read)
		}
		if quiet && c.presetRank(m.Preset) < c.presetRank(k.Preset) {
			c.add("kind %q: member %q is in a quieter preset", k.Name, m.Name)
		}
	}
}

// presetRank orders presets quietest first; "" (Custom only) is louder
// than every preset.
func (c *checker) presetRank(id string) int {
	if r, ok := c.presets[id]; ok && id != "" {
		return r
	}
	return len(c.t.Presets)
}

func (c *checker) checkFold(k *Kind) {
	f := k.Fold
	if f.Window != 0 && (f.Window < time.Minute || f.Window > 24*time.Hour) {
		c.add("kind %q: Window %s outside 1 minute to 24 hours", k.Name, f.Window)
	}
	if f.Align && (24*time.Hour)%foldWindow(f) != 0 {
		c.add("kind %q: an Align whose Window %s does not divide 24 hours", k.Name, foldWindow(f))
	}
	if f.Mode > FoldWindow {
		c.add("kind %q: Mode %d is not declared", k.Name, f.Mode)
	}
}

func (c *checker) checkDigest(k *Kind) {
	d := k.Digest
	if d.Event && d.Fallback == (LocalTime{}) {
		c.add("kind %q: an Event digest with no Fallback", k.Name)
	}
	if d.Event && d.At != (LocalTime{}) {
		c.add("kind %q: an Event digest with an At", k.Name)
	}
	if !d.Event && d.Fallback != (LocalTime{}) {
		c.add("kind %q: a Fallback with no Event", k.Name)
	}
	for _, t := range []LocalTime{d.At, d.Fallback} {
		if t.Hour < 0 || t.Hour > 23 || t.Minute < 0 || t.Minute > 59 {
			c.add("kind %q: local time %02d:%02d out of range", k.Name, t.Hour, t.Minute)
		}
	}
}

func (c *checker) checkGroup(k *Kind, g *Group, members []*Kind) {
	if g.Show < 0 || g.Show > maxShow {
		c.add("kind %q: Show %d outside 0 to %d", k.Name, g.Show, maxShow)
	}
	if g.Label != "" && g.By == "" {
		c.add("kind %q: a Label with no By", k.Name)
	}
	for _, name := range []string{g.By, g.List, g.Label} {
		if name == "" {
			continue
		}
		for _, m := range members {
			switch f, ok := fact(m, name); {
			case !ok:
				c.add("kind %q: member %q does not declare fact %q", k.Name, m.Name, name)
			case f.Time:
				c.add("kind %q: group fact %q is a Time fact on member %q", k.Name, name, m.Name)
			}
		}
	}
}

func (c *checker) checkGathererWords(k *Kind, g *Group) {
	allowed := map[string]bool{slotN: true, slotCounts: true, slotList: true, slotStart: true}
	if g.By != "" {
		allowed[g.By] = true
	}
	for _, e := range c.entries(k) {
		if e.TitleOther == "" || e.BodyOther == "" {
			c.add("kind %q: fold or digest words with no TitleOther or BodyOther", k.Name)
		}
		for _, s := range slotsOf(e.templates()) {
			if !allowed[s] {
				c.add("kind %q: fold or digest words use slot {%s}", k.Name, s)
			}
			if s == slotList && g.List == "" {
				c.add("kind %q: words use {list} with no List", k.Name)
			}
		}
	}
}

// slotsOf answers every slot tpls use, in order, each once.
func slotsOf(tpls []string) []string {
	var all []string
	for _, tpl := range tpls {
		for _, s := range words.Slots(tpl) {
			if !slices.Contains(all, s) {
				all = append(all, s)
			}
		}
	}
	return all
}

func (c *checker) checkGathererSubject(k *Kind, g *Group) {
	own := slotWindow
	if k.Digest != nil {
		own = slotDate
	}
	slots := words.Slots(k.Subject)
	if k.Subject == "" {
		c.add("kind %q: a fold or digest with no Subject", k.Name)
	}
	for _, s := range slots {
		if s != own && (s != g.By || g.By == "") {
			c.add("kind %q: subject slot {%s} is not {<By>} or {%s}", k.Name, s, own)
		}
	}
	if g.By != "" && !slices.Contains(slots, g.By) {
		c.add("kind %q: the subject does not use By {%s}", k.Name, g.By)
	}
	if k.Digest != nil && !slices.Contains(slots, slotDate) {
		c.add("kind %q: a digest subject without {date}", k.Name)
	}
	if c.subjectWidth(k, g, own) > maxSubject {
		c.add("kind %q: the subject can render past %d bytes", k.Name, maxSubject)
	}
}

// The widest a gatherer subject's slots render: {window} is Unix seconds
// through the year 9999, {date} a local date, and an integer fact an int64.
const (
	windowWidth = 12
	dateWidth   = len(time.DateOnly)
	intWidth    = 20
)

// subjectWidth answers the most bytes k's subject can render: its own slot
// at its widest, and {<By>} at the widest value a member's fact can hold, a
// filter id's Cap ASCII bytes with a cut value's ellipsis, else 4 bytes per
// rune.
func (c *checker) subjectWidth(k *Kind, g *Group, own string) int {
	slots := map[string]string{own: strings.Repeat("0", windowWidth)}
	if own == slotDate {
		slots[own] = strings.Repeat("0", dateWidth)
	}
	if g.By != "" {
		by := intWidth
		for _, m := range c.members[k.Name] {
			if f, ok := fact(m, g.By); ok && m.Filter == g.By {
				by = max(by, f.Cap-1+len(words.Ellipsis))
			} else if ok {
				by = max(by, utf8.UTFMax*f.Cap)
			}
		}
		slots[g.By] = strings.Repeat("x", by)
	}
	return len(words.Render(k.Subject, slots))
}

// checkMember holds a member kind to its fold or digest.
func (c *checker) checkMember(k *Kind) {
	into, ok := c.kinds[k.Into]
	switch {
	case !ok || into.Fold == nil && into.Digest == nil:
		c.add("kind %q: Into %q names no fold or digest kind", k.Name, k.Into)
	case k.Locked == LockedBoth:
		c.add("kind %q: an Into on a LockedBoth kind", k.Name)
	}
	key := k.Count
	if key == "" {
		key = k.Words
	}
	e := c.t.Words.Entries[c.t.Words.Default][key]
	if e.CountOne == "" || e.CountOther == "" {
		c.add("kind %q: count key %q has no CountOne or CountOther in the default language", k.Name, key)
	}
}

// checkLanguages holds every language to its tag, the table's server-written
// texts to their caps, and each language with entries to the list and date
// forms the table's words need.
func (c *checker) checkLanguages() {
	w := &c.t.Words
	for _, lang := range allLanguages(w) {
		if _, err := language.Parse(lang); err != nil {
			c.add("language %q is not a BCP 47 tag", lang)
		}
	}
	c.checkDefaults()
	c.checkServerTexts()
	lists, dates := c.formsNeeded()
	for _, lang := range sortedKeys(w.Entries) {
		if _, ok := w.Lists[lang]; lists && !ok {
			c.add("language %q has entries and no ListForms", lang)
		}
		if _, ok := w.Dates[lang]; dates && !ok {
			c.add("language %q has entries and no DateForms", lang)
		}
	}
}

// checkDefaults requires the default language's entries and each
// server-written text the payload or the cap's fold carries.
func (c *checker) checkDefaults() {
	w := &c.t.Words
	if _, ok := w.Entries[w.Default]; !ok {
		c.add("default language %q has no entries", w.Default)
	}
	if _, ok := w.Fallback[w.Default]; !ok {
		c.add("no Fallback words in the default language %q", w.Default)
	}
	if _, ok := w.Late[w.Default]; !ok {
		c.add("no Late forms in the default language %q", w.Default)
	}
	if _, ok := w.Locked[w.Default]; !ok && c.anyLocked() {
		c.add("no Locked words in the default language %q", w.Default)
	}
	if _, ok := w.Capped[w.Default]; !ok {
		c.add("no Capped words in the default language %q", w.Default)
	}
}

// checkServerTexts holds Fallback, Capped and every LateForms string to the
// caps that keep the payload's worst case within budget.
func (c *checker) checkServerTexts() {
	w := &c.t.Words
	for _, lang := range sortedKeys(w.Fallback) {
		e := w.Fallback[lang]
		c.capped(lang, "Fallback title", e.Title, words.FallbackTitleCap)
		c.capped(lang, "Fallback body", e.Body, words.FallbackBodyCap)
	}
	for _, lang := range sortedKeys(w.Capped) {
		e := w.Capped[lang]
		c.capped(lang, "Capped title", e.Title, words.TitleCap)
		c.capped(lang, "Capped title", e.TitleOther, words.TitleCap)
		c.capped(lang, "Capped body", e.Body, words.BodyCap)
		c.capped(lang, "Capped body", e.BodyOther, words.BodyCap)
		for _, slot := range slotsOf(e.templates()) {
			if slot != slotN && slot != slotApp {
				c.add("%s Capped words use the slot {%s}; only {n} and {app} are filled", lang, slot)
			}
		}
	}
	for _, lang := range sortedKeys(w.Late) {
		l := w.Late[lang]
		for _, s := range []string{l.TitleOne, l.TitleOther, l.BodyOne, l.BodyOther} {
			c.capped(lang, "Late form", s, words.LateCap)
		}
	}
}

func (c *checker) capped(lang, what, s string, n int) {
	if got := utf8.RuneCountInString(s); got > n {
		c.add("%s %s is %d runes, over %d", lang, what, got, n)
	}
}

func (c *checker) anyLocked() bool {
	return slices.ContainsFunc(c.t.Kinds, func(k Kind) bool { return k.Locked == LockedBoth })
}

// formsNeeded answers whether a fold's or digest's words use {counts} or
// {list}, and whether a kind declares a Time fact or such words use {start}.
func (c *checker) formsNeeded() (lists, dates bool) {
	for i := range c.t.Kinds {
		k := &c.t.Kinds[i]
		dates = dates || slices.ContainsFunc(k.Facts, func(f Fact) bool { return f.Time })
		if k.Fold == nil && k.Digest == nil {
			continue
		}
		for _, e := range c.entries(k) {
			slots := slotsOf(e.templates())
			lists = lists || slices.Contains(slots, slotCounts) || slices.Contains(slots, slotList)
			dates = dates || slices.Contains(slots, slotStart)
		}
	}
	return lists, dates
}

func allLanguages(w *Words) []string {
	seen := map[string]bool{w.Default: true}
	for _, keys := range [][]string{
		sortedKeys(w.Entries), sortedKeys(w.Lists), sortedKeys(w.Dates),
		sortedKeys(w.Late), sortedKeys(w.Fallback), sortedKeys(w.Locked), sortedKeys(w.Capped),
	} {
		for _, k := range keys {
			seen[k] = true
		}
	}
	return sortedKeys(seen)
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
