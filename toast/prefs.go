package toast

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/toast/internal/store"
)

// Switches are one kind's two switches in Custom. A member of a FoldWindow
// fold or of a digest has no surface of its own: it is included when either
// switch is on, and its fold's or digest's own switches decide where it
// shows. Settings shows such a member one Include switch, which saves both.
type Switches struct{ InApp, Browser bool }

// chosen and storedSwitches convert a document's switches from and to its row's.
func chosen(in map[string]store.Switches) map[string]Switches {
	if in == nil {
		return nil
	}
	out := make(map[string]Switches, len(in))
	for kind, sw := range in {
		out[kind] = Switches(sw)
	}
	return out
}

func storedSwitches(in map[string]Switches) map[string]store.Switches {
	out := make(map[string]store.Switches, len(in))
	for kind, sw := range in {
		out[kind] = store.Switches(sw)
	}
	return out
}

// Preferences is a person's preference document.
type Preferences struct {
	Custom   map[string]Switches // set only when Preset is "custom"
	Preset   string              // a preset id, or "custom"
	TZ       string              // IANA zone, "" for the app's
	Revision string              // the store's opaque tag
}

const (
	maxTZ      = 64
	pathCustom = "custom"
	// codeKindLocked is the field code on custom[<kind>] for a locked kind
	// a document turns off.
	codeKindLocked errcode.Code = "kind_locked"
)

// Preferences answers p's document, the default preset when none is stored.
func (s *Service) Preferences(ctx context.Context, p Principal) (Preferences, error) {
	var row store.Preferences
	err := s.read(ctx, func(tx *store.Tx) error {
		var err error
		row, _, err = tx.Preferences(p.Account)
		return err
	})
	if err != nil {
		return Preferences{}, err
	}
	return s.document(&row), nil
}

// document answers a stored row as a person's document.
func (s *Service) document(row *store.Preferences) Preferences {
	doc := Preferences{Preset: row.Preset, TZ: row.TZ, Revision: row.Revision, Custom: chosen(row.Custom)}
	if doc.Preset == "" {
		doc.Preset = s.cfg.Table.Default
	}
	return doc
}

// SavePreferences replaces p's document when ifMatch is the stored
// revision ("" when none is stored), in one save, and cancels
// or closes what the change turns off: a kind no longer included closes p's
// open toasts of it as kind_off, and a kind whose browser switch went off
// cancels their pushes not yet sent. It answers ErrStale or an
// errcode.FieldErrors (wrapped with ErrKindLocked when it names a locked
// kind), and writes nothing then.
func (s *Service) SavePreferences(ctx context.Context, p Principal, ifMatch string, doc Preferences) (Preferences, error) {
	var row *store.Preferences
	if err := s.save(ctx, func(tx *store.Tx) (err error) {
		if row, err = s.checkDocument(tx, p, &doc); err != nil {
			return err
		}
		return s.savePreferences(tx, ifMatch, row)
	}); err != nil {
		return Preferences{}, err
	}
	return s.document(row), nil
}

// savePreferences stores row in tx when ifMatch is the stored revision and
// applies the change to the person's open toasts.
func (s *Service) savePreferences(tx *store.Tx, ifMatch string, row *store.Preferences) error {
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
	if err := tx.PutPreferences(row); err != nil {
		return err
	}
	updated := old
	updated.prefs, updated.found = *row, true
	return s.applyPreferences(tx, &old, &updated)
}

// checkDocument checks doc against the table and p's rights and answers the
// row to store, its revision unset.
func (s *Service) checkDocument(tx *store.Tx, p Principal, doc *Preferences) (*store.Preferences, error) {
	fields := s.checkHead(doc)
	row := &store.Preferences{Account: p.Account, Preset: doc.Preset, TZ: doc.TZ}
	if doc.Preset != presetCustom {
		if len(doc.Custom) > 0 {
			fields = append(fields, errcode.Field{Path: pathCustom, Code: errcode.FieldUnion})
		}
		if len(fields) > 0 {
			return nil, fields
		}
		return row, nil
	}
	if doc.Custom == nil {
		fields = append(fields, errcode.Field{Path: pathCustom, Code: errcode.FieldRequired})
	}
	locked := s.checkCustom(tx, p, doc.Custom, &fields)
	switch {
	case locked:
		return nil, fmt.Errorf("%w: %w", ErrKindLocked, fields)
	case len(fields) > 0:
		return nil, fields
	}
	row.Custom = storedSwitches(doc.Custom)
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
func (s *Service) checkCustom(tx *store.Tx, p Principal, custom map[string]Switches, fields *errcode.FieldErrors) (locked bool) {
	for _, name := range sortedKeys(custom) {
		sw := custom[name]
		k, ok := s.kinds.byName[name]
		switch {
		case !ok || name == capKind || name != replyKind && !s.mayRead(tx, p, name, ""):
			*fields = append(*fields, errcode.Field{Path: kindPath(name), Code: errcode.FieldUnknown})
		case k.Locked == LockedBoth && (!sw.InApp || !sw.Browser), k.Locked == LockedInApp && !sw.InApp:
			*fields = append(*fields, errcode.Field{Path: kindPath(name), Code: codeKindLocked})
			locked = true
		}
	}
	return locked
}

// kindPath answers the path naming kind under custom, or custom itself for a
// name a path element cannot hold, so every field passes errcode.Field.Valid.
func kindPath(kind string) string {
	if kind == "" || len(kind) > 128 || !utf8.ValidString(kind) || strings.ContainsAny(kind, "[]/") ||
		strings.ContainsFunc(kind, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f }) {
		return pathCustom
	}
	return pathCustom + "[" + kind + "]"
}

// applyPreferences ends what a save turned off on the person's open toasts.
func (s *Service) applyPreferences(tx *store.Tx, old, updated *person) error {
	rows, err := tx.OpenOf(updated.prefs.Account)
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
func (s *Service) applyTo(tx *store.Tx, row *store.Toast, old, updated *person) error {
	k, ok := s.kinds.byName[row.Kind]
	if !ok || row.Locked {
		return nil
	}
	switch {
	case !s.includes(updated, k):
		if !s.includes(old, k) {
			return nil
		}
		return s.closeIfOpen(tx, row.ID, store.CauseKindOff)
	case s.switches(old, k).Browser && !s.switches(updated, k).Browser:
		return s.cancelPush(tx, row)
	}
	return nil
}

// cancelPush cancels an open row's pushes not yet sent. A held row keeps its
// hold, whose end the pages wait for, and is decided then.
func (s *Service) cancelPush(tx *store.Tx, row *store.Toast) error {
	switch row.Push.State {
	case PushNew, PushCapped, PushOffered:
		if err := tx.PutPush(row.ID, store.Push{State: PushNone}); err != nil {
			return err
		}
	case PushNone, PushHeld, PushSent:
	}
	return tx.ExpirePending(row.ID)
}

// KindsView is the table as Settings renders it, in one language.
type KindsView struct {
	Kinds      []KindInfo
	Categories []CategoryInfo
	Presets    []PresetInfo
}

// KindInfo is one kind as Settings shows it.
type KindInfo struct {
	Name     string
	Label    string
	Category string // a CategoryInfo ID; "" for reply
	Into     string // a member kind: the fold or digest kind it gathers into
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

// Kinds answers the table for a reader whose best language is lang, reply
// first, leaving out the kinds p may not read. Each label is the Title of the words entry its key
// names, in that language or else the default one, or the key itself.
func (s *Service) Kinds(ctx context.Context, p Principal, lang string) (KindsView, error) {
	r := reading{lang: s.kinds.langs.best(lang)}
	t := s.cfg.Table
	v := KindsView{Kinds: []KindInfo{s.kindInfo(&r, s.kinds.byName[replyKind])}}
	if err := s.read(ctx, func(tx *store.Tx) error {
		for i := range t.Kinds {
			if s.mayRead(tx, p, t.Kinds[i].Name, "") {
				v.Kinds = append(v.Kinds, s.kindInfo(&r, &t.Kinds[i]))
			}
		}
		return nil
	}); err != nil {
		return KindsView{}, err
	}
	for _, c := range t.Categories {
		v.Categories = append(v.Categories, CategoryInfo{ID: c.ID, Label: s.label(&r, c.Label)})
	}
	for _, pr := range t.Presets {
		v.Presets = append(v.Presets, PresetInfo{
			ID: pr.ID, Label: s.label(&r, pr.Label), Description: s.label(&r, pr.Description), Default: pr.ID == t.Default,
		})
	}
	return v, nil
}

func (s *Service) kindInfo(r *reading, k *Kind) KindInfo {
	label := k.Name // the built-in reply kind has no words: the page names it
	if k.Label != "" {
		label = s.label(r, k.Label)
	}
	return KindInfo{
		Name: k.Name, Label: label, Category: k.Category, Into: k.Into,
		Level: k.Level, Locked: k.Locked, Include: s.waitingKind(k),
	}
}

// waitingKind reports a member kind of a window fold or digest.
func (s *Service) waitingKind(k *Kind) bool {
	gk, member := s.kinds.byName[k.Into]
	return member && gatheredOnly(gk)
}
