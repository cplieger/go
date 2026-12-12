package toast

import (
	"iter"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/toast/internal/words"
)

// kindIndex is the checked table as the Service reads it: its kinds by name,
// the built-in reply kind among them, and its presets' places.
type kindIndex struct {
	byName     map[string]*Kind
	presetRank map[string]int // preset id to its place, quietest first
	langs      languages
}

func newKindIndex(t *Table) *kindIndex {
	x := &kindIndex{byName: map[string]*Kind{}, presetRank: map[string]int{}, langs: newLanguages(&t.Words)}
	for i, p := range t.Presets {
		x.presetRank[p.ID] = i
	}
	kinds := slices.Clone(t.Kinds)
	for i := range kinds {
		x.byName[kinds[i].Name] = &kinds[i]
	}
	x.byName[replyKind] = &Kind{Name: replyKind, Level: Info, Locked: LockedInApp, Words: replyKind}
	x.byName[capKind] = &Kind{Name: capKind, Level: Info}
	return x
}

// appKind answers a kind the app raises itself: neither a fold, a digest,
// the page's reply nor the cap's fold.
func (x *kindIndex) appKind(name string) (*Kind, bool) {
	k, ok := x.byName[name]
	if !ok || isGatherer(k) || name == replyKind || name == capKind {
		return nil, false
	}
	return k, true
}

func isGatherer(k *Kind) bool { return k != nil && (k.Fold != nil || k.Digest != nil) }

// gatheredOnly reports a fold or digest whose members deliver only through
// it: a window fold or a digest.
func gatheredOnly(gk *Kind) bool {
	return gk.Digest != nil || gk.Fold != nil && gk.Fold.Mode == FoldWindow
}

func groupOf(gk *Kind) *Group {
	if gk.Fold != nil {
		return &gk.Fold.Group
	}
	return &gk.Digest.Group
}

// countKey is the words key a member is counted under in {counts}.
func countKey(k *Kind) string {
	if k.Count != "" {
		return k.Count
	}
	return k.Words
}

// factText answers a stored fact's text, an integer in decimal.
func factText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	case bool:
		return strconv.FormatBool(v)
	case time.Time:
		return v.UTC().Format(time.RFC3339)
	}
	return ""
}

// renderText fills tpl's slots with the facts' text.
func renderText(tpl string, facts map[string]any) string {
	slots := make(map[string]string, len(facts))
	for name, v := range facts {
		slots[name] = factText(v)
	}
	return words.Render(tpl, slots)
}

// drain collects an iterator inside its transaction, so the caller may
// write while it walks the rows.
func drain[R any](seq iter.Seq2[R, error]) ([]R, error) {
	var out []R
	for r, err := range seq {
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
