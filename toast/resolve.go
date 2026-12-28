package toast

import (
	"time"

	"github.com/cplieger/go/toast/internal/store"
)

// presetCustom is store.Preferences.Preset for a person who manages each kind.
const presetCustom = "custom"

// person is one receiver's stored preferences and the zone their times
// render in.
type person struct {
	loc   *time.Location
	prefs store.Preferences
	found bool
}

// person reads account's preferences in tx. The zone is the document's tz,
// else Config.Zone's answer, else UTC.
func (s *Service) person(tx *store.Tx, account string) (person, error) {
	prefs, found, err := tx.Preferences(account)
	if err != nil {
		return person{}, err
	}
	p := person{prefs: prefs, found: found, loc: s.appZone(tx)}
	if prefs.TZ != "" {
		if loc, err := time.LoadLocation(prefs.TZ); err == nil {
			p.loc = loc
		}
	}
	return p, nil
}

func (s *Service) appZone(tx *store.Tx) *time.Location {
	if s.cfg.Zone != nil {
		if loc := s.cfg.Zone(tx.Context(), tx.DB()); loc != nil {
			return loc
		}
	}
	return time.UTC
}

// switches answers k's two switches for p: a LockedBoth kind and the cap's
// fold, which sums rows the person's switches already sent to the browser,
// are on for both and reply's in-app switch is on; the preset in force includes a kind of
// its rung or a quieter one; under Custom a kind the document does not
// name, such as one the app added later, takes the default preset's.
func (s *Service) switches(p *person, k *Kind) Switches {
	if k.Locked == LockedBoth || k.Name == capKind {
		return Switches{InApp: true, Browser: true}
	}
	preset := s.cfg.Table.Default
	if p.found && p.prefs.Preset != "" {
		preset = p.prefs.Preset
	}
	var sw Switches
	if c, ok := p.prefs.Custom[k.Name]; ok && preset == presetCustom {
		sw = Switches(c)
	} else {
		if preset == presetCustom {
			preset = s.cfg.Table.Default
		}
		on := s.presetIncludes(preset, k)
		sw = Switches{InApp: on, Browser: on}
	}
	if k.Locked == LockedInApp {
		sw.InApp = true
	}
	return sw
}

func (s *Service) presetIncludes(preset string, k *Kind) bool {
	rank, ok := s.kinds.presetRank[preset]
	if !ok {
		rank = s.kinds.presetRank[s.cfg.Table.Default]
	}
	kr, ok := s.kinds.presetRank[k.Preset]
	return ok && kr <= rank
}

// includes reports whether p gets a row of k: either switch on. A member
// that delivers only through its fold or digest also needs that kind
// included.
func (s *Service) includes(p *person, k *Kind) bool {
	if sw := s.switches(p, k); !sw.InApp && !sw.Browser {
		return false
	}
	if gk, ok := s.kinds.byName[k.Into]; ok && gatheredOnly(gk) {
		return s.includes(p, gk)
	}
	return true
}
