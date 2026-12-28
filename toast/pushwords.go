package toast

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/toast/internal/payload"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/words"
	"github.com/cplieger/go/webpush"
)

// closesWindow is how far back a push's closes reach.
const closesWindow = 7 * 24 * time.Hour

// payloadLevels are data.cp.level's names, by Level.
var payloadLevels = map[Level]string{Critical: payload.Critical, Important: payload.Important, Info: payload.Info}

// pushInput is row's payload for sub: the words in the subscription's
// language and the receiver's zone, the outer words naming nothing for a
// locked or Private kind, the closes this device still shows and the badge.
func (s *Service) pushInput(tx *store.Tx, row *store.Toast, k *Kind, sub *store.Subscription, d *store.Delivery, ep webpush.Endpoint) (*payload.Input, error) {
	r, err := s.reading(tx, row.Receiver, sub.Lang)
	if err != nil {
		return nil, err
	}
	own := s.words(&r, k, row)
	fallback := s.serverText(s.cfg.Table.Words.Fallback, r.lang, words.FallbackTitleCap, words.FallbackBodyCap)
	outer, named, last := text(own), text(own), fallback
	if k.Private != "" {
		nameless := text(s.wordsOf(&r, k, row, k.Private))
		outer, last = nameless, nameless
		if sub.Private {
			named = nameless
		}
	}
	if row.Locked {
		outer = s.serverText(s.cfg.Table.Words.Locked, r.lang, words.TitleCap, words.BodyCap)
		last = outer
	}
	closes, err := s.closes(tx, row, sub, r.now)
	if err != nil {
		return nil, err
	}
	badge, err := s.sendWords.badges.get(row.Receiver, func() (int, error) {
		_, n, rerr := s.openCounts(tx, Principal{Account: row.Receiver})
		return n, rerr
	})
	if err != nil {
		return nil, err
	}
	return &payload.Input{
		Raised: row.RaisedAt, Late: payload.LatePolicy(payloadLevels[k.Level], row.Locked),
		Outer: outer, Named: named, Last: last, Fallback: fallback, Forms: s.lateForms(r.lang),
		Origin: sub.Origin, Lang: sub.Lang, Tag: pushTag(row), ID: row.ID, Binding: sub.Binding, Kind: row.Kind,
		Level: payloadLevels[k.Level], Action: own.action, Closes: closes, Rev: row.Rev, Badge: badge,
		Declarative: ep.Declarative, RequireInteraction: k.Level.requireInteraction(), Silent: !d.HasAt.IsZero(),
		Locked: row.Locked, Private: sub.Private,
	}, nil
}

// pushTag is what a newer push of row's takes the place of on a device and
// at its push service: the subject's last, or for a locked row only its own,
// since each notice about an account has to arrive.
func pushTag(row *store.Toast) string {
	if row.Locked {
		return row.ID
	}
	return row.Subject
}

func text(w rendered) payload.Text { return payload.Text{Title: w.title, Body: w.body} }

// serverText answers one of the table's server-written entries in lang,
// else the default language's, with {app} as the app's name and clipped at
// its caps.
func (s *Service) serverText(entries map[string]Entry, lang string, titleCap, bodyCap int) payload.Text {
	e, ok := entries[lang]
	if !ok {
		e = entries[s.cfg.Table.Words.Default]
	}
	return payload.Text{Title: s.appText(e.Title, titleCap), Body: s.appText(e.Body, bodyCap)}
}

// appText fills only {app}, since the late forms keep their {n} and
// {title} slots for the worker.
func (s *Service) appText(tpl string, n int) string {
	return words.Clip(strings.ReplaceAll(tpl, "{"+slotApp+"}", s.cfg.App), n)
}

func (s *Service) lateForms(lang string) payload.Forms {
	f, ok := s.cfg.Table.Words.Late[lang]
	if !ok {
		f = s.cfg.Table.Words.Late[s.cfg.Table.Words.Default]
	}
	return payload.Forms{
		TitleOne: s.appText(f.TitleOne, words.LateCap), TitleOther: s.appText(f.TitleOther, words.LateCap),
		BodyOne: s.appText(f.BodyOne, words.LateCap), BodyOther: s.appText(f.BodyOther, words.LateCap),
	}
}

// closed is one closes entry and when it left the device's surface.
type closed struct {
	at time.Time
	payload.Close
}

// closes answers what the push closes on sub's device, newest first, at
// most payload.MaxCloses: a fold's members it took over that the device
// has, and the receiver's toasts closed in the last 7 days that it has.
func (s *Service) closes(tx *store.Tx, row *store.Toast, sub *store.Subscription, now time.Time) ([]payload.Close, error) {
	fold, err := s.foldCloses(tx, row, sub)
	if err != nil {
		return nil, err
	}
	recent, err := s.sendWords.closed.get(sub.ID, func() ([]closed, error) { return closedSent(tx, row.Receiver, sub, now) })
	if err != nil {
		return nil, err
	}
	out := slices.Concat(fold, recent)
	slices.SortStableFunc(out, func(a, b closed) int { return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.ID, b.ID)) })
	cs := make([]payload.Close, 0, min(len(out), payload.MaxCloses))
	for i := range out[:min(len(out), payload.MaxCloses)] {
		cs = append(cs, out[i].Close)
	}
	return cs, nil
}

// foldCloses answers the open members a fold or digest row took over that sub
// has.
func (s *Service) foldCloses(tx *store.Tx, row *store.Toast, sub *store.Subscription) ([]closed, error) {
	if !isGatherer(s.kinds.byName[row.Kind]) {
		return nil, nil
	}
	members, err := tx.SentUnder(row.ID, sub.ID)
	if err != nil {
		return nil, err
	}
	out := make([]closed, 0, len(members))
	for i := range members {
		m := &members[i]
		out = append(out, closed{at: m.UpdatedAt, ID: m.ID, Rev: m.Rev})
	}
	return out, nil
}

// closedSent answers receiver's toasts closed in the last 7 days that sub has,
// but for a locked one its receiver closed: it stays on every device until it
// is cleared there.
func closedSent(tx *store.Tx, receiver string, sub *store.Subscription, now time.Time) ([]closed, error) {
	rows, err := tx.SentClosed(receiver, sub.ID, now.Add(-closesWindow))
	if err != nil {
		return nil, err
	}
	out := make([]closed, 0, len(rows))
	for i := range rows {
		if c := &rows[i]; !sendsYet(c) {
			out = append(out, closed{at: c.ClosedAt, ID: c.ID, Rev: c.Rev})
		}
	}
	return out, nil
}

// sendWords is what the pushes of one delivery pass share, read once per
// pass by the first send that needs it: each receiver's badge, and each
// subscription's closes of the receiver's closed toasts, which no caller
// changes. Each pass resets it, so a send reads what the commits before the
// latest pass left.
type sendWords struct {
	badges passCache[int]
	closed passCache[[]closed] // by subscription id
}

func (w *sendWords) reset() {
	w.badges.reset()
	w.closed.reset()
}

// passCache keeps one delivery pass's reads by key. gen counts resets, so
// a read begun before a reset is never kept after it.
type passCache[V any] struct {
	m   map[string]V
	gen uint64
	mu  sync.Mutex
}

func (c *passCache[V]) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = nil
	c.gen++
}

// get answers key's value, or read's answer, which it keeps unless the
// cache was reset while read ran. read runs without mu held, since it
// reads the store.
func (c *passCache[V]) get(key string, read func() (V, error)) (V, error) {
	c.mu.Lock()
	v, ok := c.m[key]
	gen := c.gen
	c.mu.Unlock()
	if ok {
		return v, nil
	}
	v, err := read()
	if err != nil {
		return v, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return v, nil
	}
	if c.m == nil {
		c.m = map[string]V{}
	}
	c.m[key] = v
	return v, nil
}
