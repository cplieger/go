package toast

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/toast/internal/words"
)

// Switches are one kind's two switches in Custom. A member of a FoldWindow
// fold or of a digest has no surface of its own: it is included when either
// switch is on, and its fold's or digest's own switches decide where it
// shows. Settings shows such a member one Include switch, which saves both.
type Switches struct{ InApp, Browser bool }

// Preferences is a person's preference document.
type Preferences struct {
	Custom   map[string]Switches // set only when Preset is "custom"
	Filters  map[string][]string // filter id to the values the person cleared, so a value the app adds later is on; set only when Preset is "custom"
	Preset   string              // a preset id, or "custom"
	TZ       string              // IANA zone, "" for the app's
	Revision string              // the store's opaque tag
}

const (
	maxCleared  = 256
	maxTZ       = 64
	labelCap    = 64
	callDrop    = "drop_filter_value"
	codeFilter  = "filter"
	pathCustom  = "custom"
	pathFilters = "filters"
	// codeKindLocked is the field code on custom[<kind>] for a locked kind
	// a document turns off.
	codeKindLocked errcode.Code = "kind_locked"
)

// Preferences answers p's document, the default preset when none is stored.
// Its cleared values are only those Config.FilterValues still answers for p,
// so a page never holds a value it cannot show; an error from FilterValues
// is returned.
func (s *Service) Preferences(ctx context.Context, p Principal) (Preferences, error) {
	var row PreferencesRow
	err := s.cfg.Store.View(ctx, func(tx Tx) error {
		var err error
		row, _, err = tx.Preferences(p.Account)
		return err
	})
	if err != nil {
		return Preferences{}, err
	}
	return s.document(ctx, p, &row)
}

// document answers a stored row as p's document, its cleared values those
// FilterValues still answers.
func (s *Service) document(ctx context.Context, p Principal, row *PreferencesRow) (Preferences, error) {
	doc := Preferences{Preset: row.Preset, TZ: row.TZ, Revision: row.Revision, Custom: maps.Clone(row.Custom)}
	if doc.Preset == "" {
		doc.Preset = s.cfg.Table.Default
	}
	for _, f := range sortedKeys(row.Filters) {
		values, err := s.filterValues(ctx, p, f)
		if err != nil {
			return Preferences{}, err
		}
		kept := slices.DeleteFunc(slices.Clone(row.Filters[f]), func(v string) bool {
			return !slices.ContainsFunc(values, func(fv FilterValue) bool { return fv.ID == v })
		})
		if len(kept) > 0 {
			if doc.Filters == nil {
				doc.Filters = map[string][]string{}
			}
			doc.Filters[f] = kept
		}
	}
	return doc, nil
}

// filterValues answers Config.FilterValues' values of filter for p, each
// label sanitized and capped, leaving out a value off the id pattern and
// logging that once per filter.
func (s *Service) filterValues(ctx context.Context, p Principal, filter string) ([]FilterValue, error) {
	values, err := s.cfg.FilterValues(ctx, p, filter)
	if err != nil {
		return nil, fmt.Errorf("toast: FilterValues(%s): %w", filter, err)
	}
	out := make([]FilterValue, 0, len(values))
	for _, v := range values {
		if !filterValueID.MatchString(v.ID) {
			if _, seen := s.once.LoadOrStore("malformed\x00"+filter, true); !seen {
				s.log().ErrorContext(ctx, "toast.filter.malformed", "filter", filter, "code", "malformed")
			}
			continue
		}
		out = append(out, FilterValue{ID: v.ID, Label: words.Clip(v.Label, labelCap)})
	}
	return out, nil
}

// SavePreferences replaces p's document when ifMatch is the stored
// revision ("" when none is stored), in one store transaction, and cancels
// or closes what the change turns off: a kind no longer included, or a
// value newly cleared, closes p's open toasts of it as kind_off, and a kind
// whose browser switch went off cancels their pushes not yet sent. Each
// cleared value must be one Config.FilterValues answers for p. It answers
// ErrStale, an errcode.FieldErrors (wrapped with ErrKindLocked when it
// names a locked kind), or FilterValues' error, and writes nothing then.
func (s *Service) SavePreferences(ctx context.Context, p Principal, ifMatch string, doc Preferences) (Preferences, error) {
	row, err := s.checkDocument(ctx, p, &doc)
	if err != nil {
		return Preferences{}, err
	}
	if err := s.cfg.Store.Update(ctx, func(tx Tx) error { return s.savePreferences(tx, ifMatch, row) }); err != nil {
		return Preferences{}, err
	}
	return s.document(ctx, p, row)
}

// savePreferences stores row in tx when ifMatch is the stored revision and
// applies the change to the person's open toasts.
func (s *Service) savePreferences(tx Tx, ifMatch string, row *PreferencesRow) error {
	old, err := s.person(tx, row.Account)
	if err != nil {
		return err
	}
	if old.prefs.Revision != ifMatch {
		return ErrStale
	}
	if row.Revision, err = newID(); err != nil {
		return err
	}
	if err := tx.PutPreferences(*row); err != nil {
		return err
	}
	updated := old
	updated.prefs, updated.found = *row, true
	return s.applyPreferences(tx, &old, &updated)
}

// checkDocument checks doc against the table and p's rights and answers the
// row to store, its revision unset.
func (s *Service) checkDocument(ctx context.Context, p Principal, doc *Preferences) (*PreferencesRow, error) {
	fields := s.checkHead(doc)
	row := &PreferencesRow{Account: p.Account, Preset: doc.Preset, TZ: doc.TZ}
	if doc.Preset != presetCustom {
		if len(doc.Custom) > 0 {
			fields = append(fields, errcode.Field{Path: pathCustom, Code: errcode.FieldUnion})
		}
		if len(doc.Filters) > 0 {
			fields = append(fields, errcode.Field{Path: pathFilters, Code: errcode.FieldUnion})
		}
		if len(fields) > 0 {
			return nil, fields
		}
		return row, nil
	}
	if doc.Custom == nil {
		fields = append(fields, errcode.Field{Path: pathCustom, Code: errcode.FieldRequired})
	}
	locked := s.checkCustom(ctx, p, doc.Custom, &fields)
	filters, err := s.checkFilters(ctx, p, doc.Filters, &fields)
	switch {
	case err != nil:
		return nil, err
	case locked:
		return nil, fmt.Errorf("%w: %w", ErrKindLocked, fields)
	case len(fields) > 0:
		return nil, fields
	}
	row.Custom, row.Filters = maps.Clone(doc.Custom), filters
	return row, nil
}

// checkHead checks doc's preset and zone.
func (s *Service) checkHead(doc *Preferences) errcode.FieldErrors {
	var fields errcode.FieldErrors
	_, preset := s.kinds.presetRank[doc.Preset]
	switch {
	case doc.Preset == "":
		fields = append(fields, errcode.Field{Path: "preset", Code: errcode.FieldRequired})
	case !preset && doc.Preset != presetCustom:
		fields = append(fields, errcode.Field{Path: "preset", Code: errcode.FieldMalformed})
	}
	if doc.TZ != "" {
		if _, err := time.LoadLocation(doc.TZ); err != nil || len(doc.TZ) > maxTZ {
			fields = append(fields, errcode.Field{Path: "tz", Code: errcode.FieldMalformed})
		}
	}
	return fields
}

// checkCustom adds a field for each kind custom names that the table lacks
// or p may not read, and one for each kind whose locked switch the document
// turns off, and reports whether it added one of those.
func (s *Service) checkCustom(ctx context.Context, p Principal, custom map[string]Switches, fields *errcode.FieldErrors) (locked bool) {
	for _, name := range sortedKeys(custom) {
		sw := custom[name]
		k, ok := s.kinds.byName[name]
		switch {
		case !ok || name == capKind || name != replyKind && !s.cfg.Authorize(ctx, p, name, ""):
			*fields = append(*fields, errcode.Field{Path: memberPath(pathCustom, name), Code: errcode.FieldUnknown})
		case k.Locked == LockedBoth && (!sw.InApp || !sw.Browser), k.Locked == LockedInApp && !sw.InApp:
			*fields = append(*fields, errcode.Field{Path: memberPath(pathCustom, name), Code: codeKindLocked})
			locked = true
		}
	}
	return locked
}

// checkFilters adds a field for each filter the table lacks and each filter
// holding a value FilterValues does not answer for p, and answers the
// cleared values with each repeat stored once.
func (s *Service) checkFilters(ctx context.Context, p Principal, filters map[string][]string, fields *errcode.FieldErrors) (map[string][]string, error) {
	out := map[string][]string{}
	total := 0
	for _, f := range sortedKeys(filters) {
		path := memberPath(pathFilters, f)
		if !slices.ContainsFunc(s.cfg.Table.Filters, func(d Filter) bool { return d.ID == f }) {
			*fields = append(*fields, errcode.Field{Path: path, Code: errcode.FieldUnknown})
			continue
		}
		values, err := s.filterValues(ctx, p, f)
		if err != nil {
			return nil, err
		}
		var cleared []string
		unknown := false
		for _, v := range filters[f] {
			switch {
			case !slices.ContainsFunc(values, func(fv FilterValue) bool { return fv.ID == v }):
				unknown = true
			case !slices.Contains(cleared, v):
				cleared = append(cleared, v)
			}
		}
		if unknown {
			*fields = append(*fields, errcode.Field{Path: path, Code: errcode.FieldUnknown})
		}
		total += len(cleared)
		if len(cleared) > 0 {
			out[f] = cleared
		}
	}
	if total > maxCleared {
		limit := int64(maxCleared)
		*fields = append(*fields, errcode.Field{Path: pathFilters, Code: errcode.FieldRange, Range: &errcode.Range{Max: &limit, Of: errcode.RangeItems}})
	}
	return out, nil
}

// memberPath answers the path naming key under base, or base itself for a
// key a path element cannot hold, so every field passes errcode.Field.Valid.
func memberPath(base, key string) string {
	if key == "" || len(key) > 128 || !utf8.ValidString(key) || strings.ContainsAny(key, "[]/") ||
		strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f }) {
		return base
	}
	return base + "[" + key + "]"
}

// applyPreferences ends what a save turned off on the person's open toasts.
func (s *Service) applyPreferences(tx Tx, old, updated *person) error {
	rows, err := s.openRows(tx, updated.prefs.Account)
	if err != nil {
		return err
	}
	for i := range rows {
		if err := s.applyTo(tx, &rows[i], old, updated); err != nil {
			return err
		}
	}
	return nil
}

// applyTo closes row kind_off when the save stopped including it, and
// cancels its pushes not yet sent when the save turned its browser switch
// off.
func (s *Service) applyTo(tx Tx, row *ToastRow, old, updated *person) error {
	k, ok := s.kinds.byName[row.Kind]
	if !ok || row.Locked {
		return nil
	}
	value := ""
	if k.Filter != "" {
		value = factText(row.Facts[k.Filter])
	}
	switch {
	case !s.includes(updated, k, value):
		if !s.includes(old, k, value) {
			return nil
		}
		return s.closeIfOpen(tx, row.ID, CauseKindOff)
	case s.switches(old, k).Browser && !s.switches(updated, k).Browser:
		return s.cancelPush(tx, row)
	}
	return nil
}

// cancelPush cancels an open row's pushes not yet sent.
func (s *Service) cancelPush(tx Tx, row *ToastRow) error {
	switch row.Push.State {
	case PushNew, PushHeld, PushCapped:
		if err := tx.PutPush(row.ID, Push{State: PushNone}); err != nil {
			return err
		}
	case PushNone, PushSent:
	}
	return s.expirePending(tx, row.ID)
}

// openRows answers every open row of receiver.
func (*Service) openRows(tx Tx, receiver string) ([]ToastRow, error) {
	var out []ToastRow
	for from := ""; ; {
		rows, next, err := tx.ToastsOf(receiver, Range{From: from, Limit: batch, OpenOnly: true})
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if from = next; from == "" {
			return out, nil
		}
	}
}

// DropFilterValue removes value from every person's cleared values for
// filter, in the app's own transaction that stops listing it. Each document
// it changes takes a new revision, so a page holding the old one reloads at
// its next save. A filter the table does not declare writes nothing and is
// logged once.
func (s *Service) DropFilterValue(txn Txn, filter, value string) error {
	if !slices.ContainsFunc(s.cfg.Table.Filters, func(f Filter) bool { return f.ID == filter }) {
		s.refused(callDrop, codeFilter)
		return nil
	}
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	accounts, err := tx.PreferencesClearing(filter, value)
	if err != nil {
		return err
	}
	for _, a := range accounts {
		row, found, err := tx.Preferences(a)
		if err != nil || !found {
			return err
		}
		row.Filters[filter] = slices.DeleteFunc(slices.Clone(row.Filters[filter]), func(v string) bool { return v == value })
		if len(row.Filters[filter]) == 0 {
			delete(row.Filters, filter)
		}
		if row.Revision, err = newID(); err != nil {
			return err
		}
		if err := tx.PutPreferences(row); err != nil {
			return err
		}
	}
	return nil
}

// KindsView is the table as Settings renders it, in one language.
type KindsView struct {
	Kinds      []KindInfo
	Categories []CategoryInfo
	Presets    []PresetInfo
	Filters    []FilterInfo
}

// KindInfo is one kind as Settings shows it.
type KindInfo struct {
	Name     string
	Label    string
	Category string // a CategoryInfo ID; "" for reply
	Into     string // a member kind: the fold or digest kind it gathers into
	Filter   string // a FilterInfo ID
	Level    Level
	Locked   Lock
	Include  bool // a member of a window fold or digest: one Include switch in place of its two
}

// CategoryInfo is one category and its label.
type CategoryInfo struct{ ID, Label string }

// PresetInfo is one preset with its label and description.
type PresetInfo struct {
	ID, Label, Description string
	Default                bool
}

// FilterInfo is one filter with its label and the values
// Config.FilterValues answers for the reader.
type FilterInfo struct {
	ID, Label string
	Values    []FilterValue
}

// Kinds answers the table for a reader whose best language is lang, reply
// first, leaving out the kinds p may not read, and an error from
// Config.FilterValues. Each label is the Title of the words entry its key
// names, in that language or else the default one, or the key itself.
func (s *Service) Kinds(ctx context.Context, p Principal, lang string) (KindsView, error) {
	r := reading{lang: s.kinds.langs.best(lang)}
	t := s.cfg.Table
	v := KindsView{Kinds: []KindInfo{s.kindInfo(&r, s.kinds.byName[replyKind])}}
	for i := range t.Kinds {
		if s.cfg.Authorize(ctx, p, t.Kinds[i].Name, "") {
			v.Kinds = append(v.Kinds, s.kindInfo(&r, &t.Kinds[i]))
		}
	}
	for _, c := range t.Categories {
		v.Categories = append(v.Categories, CategoryInfo{ID: c.ID, Label: s.label(&r, c.Label)})
	}
	for _, pr := range t.Presets {
		v.Presets = append(v.Presets, PresetInfo{
			ID: pr.ID, Label: s.label(&r, pr.Label), Description: s.label(&r, pr.Description), Default: pr.ID == t.Default,
		})
	}
	for _, f := range t.Filters {
		values, err := s.filterValues(ctx, p, f.ID)
		if err != nil {
			return KindsView{}, err
		}
		v.Filters = append(v.Filters, FilterInfo{ID: f.ID, Label: s.label(&r, f.Label), Values: values})
	}
	return v, nil
}

func (s *Service) kindInfo(r *reading, k *Kind) KindInfo {
	label := k.Name // the built-in reply kind has no words: the page names it
	if k.Label != "" {
		label = s.label(r, k.Label)
	}
	return KindInfo{
		Name: k.Name, Label: label, Category: k.Category, Into: k.Into, Filter: k.Filter,
		Level: k.Level, Locked: k.Locked, Include: s.waitingKind(k),
	}
}

// waitingKind reports a member kind of a window fold or digest.
func (s *Service) waitingKind(k *Kind) bool {
	gk, member := s.kinds.byName[k.Into]
	return member && gatheredOnly(gk)
}
