package toast

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/toast/internal/payload"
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
func (s *Service) pushInput(ctx context.Context, tx Tx, row *ToastRow, k *Kind, sub *SubscriptionRow, d *DeliveryRow, ep webpush.Endpoint) (*payload.Input, error) {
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
		_, n, rerr := s.openCounts(ctx, tx, Principal{Account: row.Receiver})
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
func pushTag(row *ToastRow) string {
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
// was sent, and the receiver's toasts closed in the last 7 days that it was
// sent. Settled deliveries expire after 24 h, so a closed toast that pushed
// with no delivery row left counts as sent to every subscription made
// before its close.
func (s *Service) closes(tx Tx, row *ToastRow, sub *SubscriptionRow, now time.Time) ([]payload.Close, error) {
	fold, err := s.foldCloses(tx, row, sub, now)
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

// foldCloses answers the open members a fold or digest row took over that
// were sent to sub.
func (s *Service) foldCloses(tx Tx, row *ToastRow, sub *SubscriptionRow, now time.Time) ([]closed, error) {
	if !isGatherer(s.kinds.byName[row.Kind]) || row.Window == "" {
		return nil, nil
	}
	members, err := drain(tx.Members(row.Window))
	if err != nil {
		return nil, err
	}
	var out []closed
	for i := range members {
		m := &members[i]
		if m.ID == row.ID || m.Fold != row.ID || m.State != Open {
			continue
		}
		if out, err = appendSent(tx, out, m, sub, now, m.UpdatedAt); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// closedSent answers receiver's toasts closed in the last 7 days that were
// sent to sub, but for a locked one its receiver closed: it stays on every
// device until it is cleared there.
func closedSent(tx Tx, receiver string, sub *SubscriptionRow, now time.Time) ([]closed, error) {
	var out []closed
	for from := ""; ; {
		rows, next, err := tx.ToastsOf(receiver, Range{From: from, Limit: batch})
		if err != nil {
			return nil, err
		}
		for i := range rows {
			c := &rows[i]
			if sendsYet(c) || now.Sub(c.ClosedAt) > closesWindow {
				continue
			}
			if out, err = appendSent(tx, out, c, sub, c.ClosedAt, c.ClosedAt); err != nil {
				return nil, err
			}
		}
		if from = next; from == "" {
			return out, nil
		}
	}
}

// appendSent appends row's closes entry, at left, when it was sent to sub
// by the time by.
func appendSent(tx Tx, out []closed, row *ToastRow, sub *SubscriptionRow, by, left time.Time) ([]closed, error) {
	sent, err := sentTo(tx, row, sub, by)
	if err != nil || !sent {
		return out, err
	}
	return append(out, closed{at: left, ID: row.ID, Rev: row.Rev}), nil
}

// sentTo reports whether row was pushed to sub: an accepted delivery, or,
// once its delivery rows expired, a push made to the receiver's devices
// while sub already existed at by.
func sentTo(tx Tx, row *ToastRow, sub *SubscriptionRow, by time.Time) (bool, error) {
	ds, err := tx.DeliveriesOf(row.ID)
	if err != nil {
		return false, err
	}
	if d, ok := deliveryTo(ds, sub.ID); ok {
		return !d.HasAt.IsZero(), nil
	}
	return row.Push.State == PushSent && sub.CreatedAt.Before(by), nil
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
