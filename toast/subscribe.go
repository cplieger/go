package toast

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/webpush"
	"golang.org/x/text/language"
)

// subscribing is one subscribe call's checked request and what its write
// needs.
type subscribing struct {
	now     time.Time
	req     *SubscribeRequest
	headNow func() (uint64, error) // Config.Head over the call's context, read again before the write
	account string
	session string
	device  string
	host    string
	epoch   string // read in the write's transaction
	keyID   string // read in the write's transaction
	head    uint64
	private bool
	// conflicted is set when the write met an endpoint conflict.
	conflicted bool
}

const pathLang = "lang"

var (
	endpointMalformed = errcode.Field{Path: "endpoint", Code: errcode.FieldMalformed}
	keysMalformed     = errcode.Field{Path: "keys", Code: errcode.FieldMalformed}
	replacesUnknown   = errcode.Field{Path: "replaces", Code: errcode.FieldUnknown}
)

// Subscribe is a press: it makes a new installation, issues its proof once
// and writes the subscription, or moves the stored row of an exact repeat
// to the new installation. p must be a session over HTTPS; toasthttp
// checks both before the call. It answers ErrStarting before Ready or
// while the head cannot be read, ErrPushHost, an errcode.FieldErrors,
// ErrLimit at the 21st live grant, or *RateLimitError past 10 subscribes an
// hour, and writes nothing then.
func (s *Service) Subscribe(ctx context.Context, p Principal, req SubscribeRequest) (Created, error) { //nolint:gocritic // hugeParam: the request is a decoded body, passed once
	w, err := s.admit(ctx, p, &req)
	if err != nil {
		return Created{}, err
	}
	err = s.subscribes.take(p.Account, w.now)
	if err != nil {
		return Created{}, err
	}
	proof, err := newProof()
	if err != nil {
		return Created{}, err
	}
	var out Created
	if err = s.cfg.Store.Update(ctx, func(tx Tx) (txErr error) {
		out, txErr = w.subscribe(tx, &proof)
		return txErr
	}); err != nil {
		s.conflictLogged(ctx, w)
		return Created{}, err
	}
	return out, nil
}

// subscribe writes a press under a new installation for proof.
func (w *subscribing) subscribe(tx Tx, proof *Proof) (Created, error) {
	if err := w.load(tx); err != nil {
		return Created{}, err
	}
	stored, found, err := tx.SubscriptionByEndpoint(w.req.Endpoint)
	switch {
	case err != nil:
		return Created{}, err
	case found && stored.Account != w.account:
		return Created{}, w.conflict(endpointMalformed)
	case found && !sameKeys(&stored, &w.req.Subscription):
		return Created{}, w.conflict(keysMalformed)
	case !found || stored.EndSeq != 0:
		err = w.underCap(tx)
		if err != nil {
			return Created{}, err
		}
	}
	inst := InstallationRow{ID: proof.Installation, Account: w.account, Epoch: w.epoch, ProofHash: proofHash(proof), CreatedAt: w.now}
	err = tx.PutInstallation(inst)
	if err != nil {
		return Created{}, err
	}
	row, err := w.place(tx, &stored, found, inst.ID)
	return Created{ID: row.ID, Binding: row.Binding, Installation: inst.ID, Proof: proof.header()}, err
}

// Resubscribe is the silent subscribe on load or a refresh: it joins the
// installation the proof names and never makes one. A missing proof is
// Unknown. A refresh replaces only the proven installation's old binding,
// in one transaction; an exact repeat answers the stored row. Its errors
// are Subscribe's.
func (s *Service) Resubscribe(ctx context.Context, p Principal, proof *Proof, req SubscribeRequest) (Resubscribed, error) { //nolint:gocritic // hugeParam: the request is a decoded body, passed once
	w, err := s.admit(ctx, p, &req)
	if err != nil {
		return Resubscribed{}, err
	}
	if proof == nil {
		return Resubscribed{Outcome: Unknown}, nil
	}
	err = s.subscribes.take(p.Account, w.now)
	if err != nil {
		return Resubscribed{}, err
	}
	var out Resubscribed
	if err = s.cfg.Store.Update(ctx, func(tx Tx) (txErr error) {
		out, txErr = s.resubscribe(tx, w, proof)
		return txErr
	}); err != nil {
		s.conflictLogged(ctx, w)
		return Resubscribed{}, err
	}
	return out, nil
}

// resubscribe writes w's subscription under the installation proof proves.
func (s *Service) resubscribe(tx Tx, w *subscribing, proof *Proof) (Resubscribed, error) {
	if err := w.load(tx); err != nil {
		return Resubscribed{}, err
	}
	inst, refused, err := s.proveIn(tx, w.account, proof, true)
	if err != nil || refused != 0 {
		return Resubscribed{Outcome: refused}, err
	}
	old, oldLive, err := w.replaced(tx, inst.ID)
	if err != nil {
		return Resubscribed{}, err
	}
	stored, found, err := tx.SubscriptionByEndpoint(w.req.Endpoint)
	if err != nil {
		return Resubscribed{}, err
	}
	repeat, err := w.meet(tx, &stored, found, inst.ID, old, oldLive)
	switch {
	case err != nil:
		return Resubscribed{}, err
	case repeat:
		return Resubscribed{Outcome: Repeat, Binding: Binding{ID: stored.ID, Binding: stored.Binding}}, nil
	}
	row, err := w.place(tx, &stored, found, inst.ID)
	if err != nil {
		return Resubscribed{}, err
	}
	if old != "" && old != row.ID {
		err = tx.DeleteSubscription(old)
		if err != nil {
			return Resubscribed{}, err
		}
	}
	if !inst.EndedAt.IsZero() {
		inst.EndedAt = time.Time{}
		err = tx.PutInstallation(inst)
		if err != nil {
			return Resubscribed{}, err
		}
	}
	return Resubscribed{Outcome: Written, Binding: Binding{ID: row.ID, Binding: row.Binding}}, nil
}

// replaced answers the id of the subscription a refresh's Replaces names,
// "" for none, and whether it is a live grant, refusing one that is not
// inst's with that binding.
func (w *subscribing) replaced(tx Tx, inst string) (id string, live bool, err error) {
	b := w.req.Replaces
	if b == nil {
		return "", false, nil
	}
	row, found, err := tx.Subscription(b.ID)
	switch {
	case err != nil:
		return "", false, err
	case !found || row.Installation != inst || row.Binding != b.Binding:
		return "", false, errcode.FieldErrors{replacesUnknown}
	}
	return row.ID, row.EndSeq == 0, nil
}

// meet decides a resubscribe against the row stored at its endpoint: it
// refuses another account's endpoint and changed keys another installation
// holds, reports an exact repeat of inst's live row, and holds a new grant
// to the cap unless it replaces old, a live grant whose slot it takes.
func (w *subscribing) meet(tx Tx, stored *SubscriptionRow, found bool, inst, old string, oldLive bool) (repeat bool, err error) {
	same := found && sameKeys(stored, &w.req.Subscription)
	switch {
	case found && stored.Account != w.account:
		return false, w.conflict(endpointMalformed)
	case found && !same && stored.Installation != inst:
		return false, w.conflict(keysMalformed)
	case same && stored.Installation == inst && stored.EndSeq == 0 && (old == "" || old == stored.ID):
		return true, nil
	case takesSlot(stored, found, old, oldLive):
		return false, w.underCap(tx)
	}
	return false, nil
}

// takesSlot reports whether a write at stored's endpoint adds a live grant
// that no live grant it replaces frees: none is stored there, or an ended
// one is, and old is none or ended.
func takesSlot(stored *SubscriptionRow, found bool, old string, oldLive bool) bool {
	return (!found || stored.EndSeq != 0) && (old == "" || !oldLive)
}

// conflict answers an endpoint conflict's refusal on field and records it
// for the log.
func (w *subscribing) conflict(field errcode.Field) error {
	w.conflicted = true
	return errcode.FieldErrors{field}
}

// admit runs a subscribe's checks before its transaction.
func (s *Service) admit(ctx context.Context, p Principal, req *SubscribeRequest) (*subscribing, error) {
	if !s.Ready() || s.key.Load() == nil {
		return nil, ErrStarting
	}
	ep, fields, err := s.checkPush(req)
	if err != nil {
		return nil, err
	}
	if fields = append(fields, checkBody(req)...); len(fields) > 0 {
		return nil, fields
	}
	head, err := s.cfg.Head(ctx)
	if err != nil {
		return nil, ErrStarting
	}
	return &subscribing{
		now: s.clock.Now(), req: req, account: p.Account, session: p.Session, device: p.Device,
		host: ep.Host, head: head, private: req.Private == nil || *req.Private,
		headNow: func() (uint64, error) { return s.cfg.Head(ctx) },
	}, nil
}

// checkPush runs webpush's subscription check: ErrPushHost for a host off
// the list, a field for an endpoint or keys it refuses.
func (s *Service) checkPush(req *SubscribeRequest) (webpush.Endpoint, errcode.FieldErrors, error) {
	ep, err := webpush.CheckSubscription(webpush.Subscription{Endpoint: req.Endpoint, P256dh: req.P256dh, Auth: req.Auth})
	if err == nil {
		return ep, nil, nil
	}
	pe, ok := errors.AsType[*webpush.Error](err)
	switch {
	case ok && pe.Reason == webpush.ReasonHost:
		return webpush.Endpoint{}, nil, ErrPushHost
	case ok && pe.Reason == webpush.ReasonEndpoint:
		return webpush.Endpoint{}, errcode.FieldErrors{endpointMalformed}, nil
	case ok && pe.Reason == webpush.ReasonKey:
		return webpush.Endpoint{}, errcode.FieldErrors{keysMalformed}, nil
	}
	return webpush.Endpoint{}, nil, fmt.Errorf("toast: check the subscription: %w", err)
}

// checkBody checks the subscribe body's lang, tz and origin.
func checkBody(req *SubscribeRequest) errcode.FieldErrors {
	fields := checkLang(req.Lang)
	if req.TZ != "" && !validZone(req.TZ) {
		fields = append(fields, errcode.Field{Path: "tz", Code: errcode.FieldMalformed})
	}
	if len(req.Origin) > maxOrigin {
		limit := int64(maxOrigin)
		fields = append(fields, errcode.Field{Path: "origin", Code: errcode.FieldRange, Range: &errcode.Range{Max: &limit, Of: errcode.RangeBytes}})
	}
	return fields
}

func checkLang(lang string) errcode.FieldErrors {
	if lang == "" {
		return errcode.FieldErrors{{Path: pathLang, Code: errcode.FieldRequired}}
	}
	if _, err := language.Parse(lang); err != nil || len(lang) > maxLang {
		return errcode.FieldErrors{{Path: pathLang, Code: errcode.FieldMalformed}}
	}
	return nil
}

func validZone(tz string) bool {
	if len(tz) > maxTZ {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

// load reads the accounts epoch and the key id in the write's transaction,
// and seeds the person's zone.
func (w *subscribing) load(tx Tx) error {
	c, _, err := tx.Cursor()
	if err != nil {
		return err
	}
	key, found, err := tx.ServerKey()
	switch {
	case err != nil:
		return err
	case !found:
		return ErrStarting
	}
	w.epoch, w.keyID = c.Epoch, key.KeyID
	if w.req.TZ == "" {
		return nil
	}
	prefs, found, err := tx.Preferences(w.account)
	if err != nil || found && prefs.TZ != "" {
		return err
	}
	// A new row's empty Preset is the table's default.
	prefs.Account, prefs.TZ = w.account, w.req.TZ
	if prefs.Revision, err = newID(); err != nil {
		return err
	}
	return tx.PutPreferences(prefs)
}

// underCap answers ErrLimit when the account already holds its 20 live
// grants; an ended grant holds no slot.
func (w *subscribing) underCap(tx Tx) error {
	rows, err := tx.SubscriptionsOf(w.account)
	if err != nil {
		return err
	}
	live := 0
	for i := range rows {
		if rows[i].EndSeq == 0 {
			live++
		}
	}
	if live >= maxSubscriptions {
		return ErrLimit
	}
	return nil
}

// place writes the request's subscription under installation inst: stored,
// when found, is the account's row at the endpoint, rewritten in place with
// a new binding as a live grant, and otherwise a new row is made.
func (w *subscribing) place(tx Tx, stored *SubscriptionRow, found bool, inst string) (SubscriptionRow, error) {
	row := *stored
	moved := ""
	switch {
	case !found:
		id, err := newID()
		if err != nil {
			return SubscriptionRow{}, err
		}
		row = SubscriptionRow{ID: id, Account: w.account, CreatedAt: w.now, KeyID: w.keyID}
	case row.Installation != inst:
		moved = row.Installation
	}
	if found && !sameKeys(stored, &w.req.Subscription) {
		row.KeyID = w.keyID
	}
	binding, err := newID()
	if err != nil {
		return SubscriptionRow{}, err
	}
	r := w.req
	row.Epoch, row.Endpoint, row.P256dh, row.Auth, row.Installation = w.epoch, r.Endpoint, r.P256dh, r.Auth, inst
	row.PushHost, row.Origin, row.Lang, row.Private, row.ExpiresAt = w.host, r.Origin, r.Lang, w.private, r.Expires
	row.Binding, row.RenewedBy, row.Device, row.RenewedAt = binding, w.session, w.device, w.now
	head, err := w.headNow()
	if err != nil {
		return SubscriptionRow{}, ErrStarting
	}
	row.CreatedSeq, row.EndSeq = max(w.head, head), 0
	err = tx.PutSubscription(row)
	if err != nil {
		return SubscriptionRow{}, err
	}
	if moved == "" {
		return row, nil
	}
	return row, endIfEmpty(tx, w.account, moved, w.now)
}

func sameKeys(row *SubscriptionRow, sub *Subscription) bool {
	return row.P256dh == sub.P256dh && row.Auth == sub.Auth
}

// conflictLogged logs an endpoint conflict, at most once an hour per
// account; it is an event, so the limit is a rate, never a state.
func (s *Service) conflictLogged(ctx context.Context, w *subscribing) {
	if w.conflicted && s.subscribes.conflictDue(w.account, w.now) {
		s.log().Log(ctx, slog.LevelInfo, "toast.endpoint.conflict", "account_id", w.account)
	}
}

// subscribeLimits is the subscribe rate per account, and the conflict
// log's rate, both in memory: a restart forgets them, and the durable cap
// of 20 still bounds what a session can add.
type subscribeLimits struct {
	recent    map[string][]time.Time // the account's subscribes in the last hour, oldest first
	conflicts map[string]time.Time   // the account's last conflict line
	mu        sync.Mutex
}

// take counts one subscribe of account at now, or answers *RateLimitError
// when 10 already fell in the hour before.
func (l *subscribeLimits) take(account string, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.recent == nil {
		l.recent = map[string][]time.Time{}
	}
	times := slices.DeleteFunc(l.recent[account], func(t time.Time) bool { return !now.Before(t.Add(time.Hour)) })
	if len(times) >= subscribesPerHr {
		l.recent[account] = times
		return &RateLimitError{RetryAfter: times[0].Add(time.Hour).Sub(now)}
	}
	l.recent[account] = append(times, now)
	return nil
}

func (l *subscribeLimits) conflictDue(account string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conflicts == nil {
		l.conflicts = map[string]time.Time{}
	}
	if last, ok := l.conflicts[account]; ok && now.Before(last.Add(time.Hour)) {
		return false
	}
	l.conflicts[account] = now
	return true
}
