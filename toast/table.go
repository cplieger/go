package toast

import (
	"time"
)

// Level fixes a kind's push Urgency, default TTL, in-app persistence,
// announcement and requireInteraction.
type Level uint8

// The levels.
const (
	Critical  Level = iota + 1 // Urgency high, TTL 12 h (7 days for LockedBoth), stays, assertive
	Important                  // Urgency normal, TTL 4 h, stays, polite
	Info                       // Urgency low, TTL 1 h, passes after 7 s, polite
)

// Tone is the @cplieger/ui toast kind, for colour and glyph. The zero Tone takes the
// level's default: danger for Critical, warning for Important, info for Info.
type Tone uint8

// The tones.
const (
	ToneDefault Tone = iota
	ToneInfo
	ToneSuccess
	ToneWarning
	ToneDanger
)

// Lock says which of a kind's two switches the person cannot turn off.
type Lock uint8

// The locks.
const (
	Unlocked    Lock = iota
	LockedBoth       // the always-on set: on in the app and in the browser, under every preset
	LockedInApp      // reply only; toast declares it, an app table may not
)

// Rule is the receiver rule a kind declares; Raise drops a toast whose
// To does not match it, as a declaration bug.
type Rule uint8

// The receiver rules.
const (
	RulePerson Rule = iota + 1
	RuleStarter
	RuleRole
	RuleHolder
)

// Fact names one fact a kind's words use, with its cap in runes.
type Fact struct {
	Name string // [a-z][a-z0-9_]{0,31}
	Cap  int    // 1 to 200 runes
	// Time marks a time.Time, rendered in the reader's zone through the
	// language's DateForms: "21:14" on the reader's today, "Tue 21:14" on
	// another day within 6 days of it, "7 Dec" further off in the same
	// year, and "7 Dec 2025" in another year.
	Time bool
}

// FoldMode is when a fold's members reach a surface.
type FoldMode uint8

// The fold modes.
const (
	// FoldBurst delivers each member on its own until its window holds
	// more than 3, and the fold then takes their place.
	FoldBurst FoldMode = iota
	// FoldWindow delivers no member on its own; the fold delivers once
	// when its window ends, and an empty window delivers nothing.
	FoldWindow
)

// Group is how a fold or digest groups its members and which member fact
// its words list.
type Group struct {
	// By names the grouping fact: members whose values of it differ gather
	// apart, and the fold's or digest's words, subject and route may use it
	// as {<By>}. "" gathers each receiver's members together.
	By string
	// Label names a member fact whose value the words show as {<By>} in
	// place of the grouping value, which the subject and route keep. The
	// value of the member that opened the window is shown. "" shows the By
	// value itself.
	Label string
	// List names the member fact whose distinct values the words name as
	// {list}: the first Show values in the order their members arrived,
	// then "and {more} more". "" for none.
	List string
	Show int // 1 to 5; 0 is 2
}

// Fold makes a kind a fold kind. toast raises it, never the app: one toast
// per receiver, group and window, over the toasts of the kinds that name it
// in Into.
type Fold struct {
	Group
	// Window is how long one window gathers: 1 minute to 24 hours; 0 is
	// 2 minutes. Without Align a window starts at its group's first member.
	Window time.Duration
	Mode   FoldMode
	// Align starts each window at a wall-clock multiple of Window after
	// local midnight in the receiver's zone and ends it at the next such
	// start. Window must divide 24 hours. A start a daylight-saving change
	// skips is absent, so the window before it runs on, and a start in a
	// repeated hour counts once, at its first occurrence.
	Align bool
}

// LocalTime is a wall-clock time of day in a person's zone.
type LocalTime struct{ Hour, Minute int }

// Digest makes a kind a daily digest. toast raises it, never the app: at
// most one per receiver, group and local date, over the toasts of the kinds
// that name it in Into, which deliver only through it. Its trigger is At
// alone, or Event with a Fallback; the zero trigger is 09:00.
type Digest struct {
	Group
	At       LocalTime
	Fallback LocalTime // required when Event; the zero LocalTime is none
	Event    bool      // the app reports it with DigestDue
	// Carry counts a member that is still open at the next digest again,
	// for a standing list such as the items that wait on a choice; without
	// it a member counts in one digest and closes with it.
	Carry bool
}

// Kind is one row of an app's kind table. Name is stable forever: it keys
// preferences.
type Kind struct {
	Name     string   // [a-z0-9_.]{1,48}, unique in the table
	Label    string   // the words key of its name in Settings, a noun phrase; required
	Category string   // one of Table.Categories
	Preset   string   // the quietest preset that includes it; "" is Custom only
	Read     string   // the app's permission, passed to Config.Authorize
	Route    string   // root-relative route template, {fact} slots
	Subject  string   // subject template, {fact} slots; at most 128 bytes rendered
	Filter   string   // a Table.Filters id, also the name of the kind's fact that carries the value; "" for none
	Into     string   // a member kind: the fold or digest kind its toasts gather into, "" for none
	Count    string   // a member kind: the words key of the count form it is counted under; "" is its own Words key
	Words    string   // the words table key
	Private  string   // the nameless variant's key, "" when the words name nothing
	Why      string   // the scope rule's one-line test, required; toast reads it nowhere else
	Fold     *Fold    // non-nil on a fold kind
	Digest   *Digest  // non-nil on a digest kind
	Material []string // condition-backed: the facts whose change updates the open toast
	Facts    []Fact
	Hold     time.Duration // condition-backed: how long it holds before it pushes; 0 is 10 min
	TTL      time.Duration // 0 is the level's; on a digest kind 8 h, on a FoldWindow kind its Window
	Level    Level
	Tone     Tone
	Locked   Lock
	// Receivers is the receiver rule; a fold or digest kind declares none.
	Receivers Rule
	// RaiseAfterClear: condition-backed, its baseline Sync raises every
	// present subject instead.
	RaiseAfterClear bool
}

// Category carries an id and the words key of its label.
type Category struct{ ID, Label string }

// Preset carries an id and the words keys of its label and description.
type Preset struct{ ID, Label, Description string }

// Filter narrows the kinds that name it by one object the person picks,
// such as an arr, an account, a host or an owner. ID is also the fact name
// each of those kinds declares, whose value in a raise is the filter value;
// the values themselves are the app's data, answered by Config.FilterValues.
type Filter struct{ ID, Label string }

// Entry is one words entry: {fact} slots in each string. On a fold or
// digest kind, Title and Body are its words for one member, TitleOther and
// BodyOther for more, and its slots are toast's own: {n}, {counts},
// {list}, {start} and {<By>}. CountOne and CountOther are the count form,
// "{n} better release(s)", of the member kinds counted under this entry's
// key; More replaces the language's ListForms.More for one fold or digest.
type Entry struct {
	Title, Body, Action   string
	TitleOther, BodyOther string
	CountOne, CountOther  string
	More                  string
	Samples               []map[string]any // the longest facts, for CheckTable's budgets
}

// Words holds one entry table per language. Default is the table's default
// language; Late, Fallback, Locked and Capped are the app-wide
// server-written texts the payload carries.
type Words struct {
	Entries  map[string]map[string]Entry // language, then words key
	Lists    map[string]ListForms        // language: how {counts} and {list} join
	Dates    map[string]DateForms        // language: how a Time fact and {start} render
	Late     map[string]LateForms        // language; each string at most 40 runes
	Fallback map[string]Entry            // "<app> has an update" / "Open <app> to see it."; title at most 40 runes, body 60
	Locked   map[string]Entry            // "Account security notice" / "Open <app> to see it."
	Capped   map[string]Entry            // the cap's end-of-hour fold, {n} and {app}: "{n} more toasts from {app}"
	Default  string                      // BCP 47
}

// ListForms join a list in one language: Two joins a list of two, "{0} and
// {1}"; Middle every pair but the last of a longer one, "{0}, {1}"; End its
// last pair, "{0} and {1}"; More follows the named values with the count of
// the rest, "{list} and {more} more".
type ListForms struct{ Two, Middle, End, More string }

// DateForms render a time in one language: the weekday and month names, in
// time.Weekday and time.Month order, and the three patterns, with {time} as
// "21:14" (24-hour, two digits each), {weekday}, {day}, {month} and {year}.
type DateForms struct {
	Week     string     // another day within 6 days: "{weekday} {time}"
	Date     string     // further off in the same year: "{day} {month}"
	Year     string     // another year: "{day} {month} {year}"
	Weekdays [7]string  // "Sun" to "Sat"
	Months   [12]string // "Jan" to "Dec"
}

// LateForms are the late summary's slots: {n} and {title}. Each string is
// at most 40 runes in every language, so the payload's worst case fits the
// push budget.
type LateForms struct{ TitleOne, TitleOther, BodyOne, BodyOther string }

// Table is an app's whole declaration.
type Table struct {
	Words      Words
	Default    string // a Presets ID
	Categories []Category
	Presets    []Preset // 1 to 3, quietest first
	Filters    []Filter
	Kinds      []Kind
}
