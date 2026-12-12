package toast

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/toast/internal/words"
)

// Receivers names who a raise is for. Build it with Person, Starter, Role,
// Holder or Accounts.
type Receivers struct {
	role     string
	accounts []string
	rule     Rule
	audience bool // Accounts: it meets every receiver rule
}

// Person names one account a kind of RulePerson is for.
func Person(account string) Receivers {
	return Receivers{rule: RulePerson, accounts: []string{account}}
}

// Starter names the account that started the job.
func Starter(account string) Receivers {
	return Receivers{rule: RuleStarter, accounts: []string{account}}
}

// Holder names the account a security change is about.
func Holder(account string) Receivers {
	return Receivers{rule: RuleHolder, accounts: []string{account}}
}

// Role names a role, resolved by Config.Members in the raise.
func Role(name string) Receivers { return Receivers{rule: RuleRole, role: name} }

// Accounts names an audience the caller resolved itself. It meets every
// kind's receiver rule.
func Accounts(accounts ...string) Receivers {
	return Receivers{accounts: slices.Clone(accounts), audience: true}
}

// Devices fixes which of a receiver's subscriptions are eligible; the toast
// row stores it. The zero Devices is AllDevices.
type Devices struct {
	seq    uint64
	filter DeviceFilter
}

// AllDevices makes eligible the subscriptions whose grant is live when the
// delivery is written.
var AllDevices Devices

// AtSeq makes eligible the grants valid when security-log entry seq
// committed. Only an accounts adapter that follows the security log sets it.
func AtSeq(seq uint64) Devices { return Devices{filter: DevicesAtSeq, seq: seq} }

// CurrentGrants records the receiver's live grants in the raise's own
// transaction, with no checkpoint wait, for an unlocked raise no log entry
// backs. Only an accounts adapter that follows the security log sets it.
var CurrentGrants = Devices{filter: DevicesCurrent}

// Toast is one raise.
type Toast struct {
	At      time.Time      // the fact's own time; zero is the clock's now
	Facts   map[string]any // string, int, int64, bool or time.Time, keyed by Fact.Name
	Kind    string
	Subject string // the one subject the app names, never a time; 1 to 128 bytes
	Route   string // root-relative; "" renders the kind's Route template
	To      Receivers
	Devices Devices
}

// The drop reasons, toast_dropped_total's labels.
const (
	dropUnknownKind  = "unknown_kind"
	dropSubject      = "subject"
	dropFactMissing  = "fact_missing"
	dropFilterValue  = "filter_value"
	dropRoute        = "route"
	dropReceiverRule = "receiver_rule"
	dropBound        = "bound"
)

const (
	maxSubject   = 128
	reopenWindow = 10 * time.Minute
)

var filterValueID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// dropError is a declaration bug: the toast is dropped and counted.
type dropError struct{ reason string }

func (e *dropError) Error() string { return "toast: dropped: " + e.reason }

// Raise writes one toast row per receiver whose preferences include the
// kind and do not clear its filter value, in txn; a member row joins its
// window and may form its fold. An open toast of another kind on the
// receiver and subject is replaced in place under this kind, or closed
// Resolved for a receiver whose preferences leave this kind out. A
// declaration error drops the toast and answers nil, so a product commit
// never fails for a toast; only a store or Config.Members error is returned,
// and Members is called with context.Background, since Raise takes none.
func (s *Service) Raise(txn Txn, t Toast) error { //nolint:gocritic // hugeParam: the exported signature takes Toast by value
	tx, err := s.cfg.Store.In(txn)
	if err != nil {
		return err
	}
	k, ok := s.kinds.appKind(t.Kind)
	if !ok {
		s.drop(t.Kind, dropUnknownKind)
		return nil
	}
	r, err := s.prepare(k, t.Subject, t.Route, t.Facts, t.To)
	if err != nil {
		return s.dropped(k.Name, err)
	}
	r.at, r.devices = t.At, t.Devices
	return s.raise(tx, r)
}

// dropped counts a dropError or a bound refusal and answers nil, or
// answers any other error.
func (s *Service) dropped(kind string, err error) error {
	if d, ok := errors.AsType[*dropError](err); ok {
		s.drop(kind, d.reason)
		return nil
	}
	if errors.Is(err, ErrBound) {
		s.drop(kind, dropBound)
		return nil
	}
	return err
}

// drop counts a dropped toast and logs its kind and reason once.
func (s *Service) drop(kind, reason string) {
	s.metrics.dropped.Inc(reason)
	if _, seen := s.once.LoadOrStore("dropped\x00"+kind+"\x00"+reason, true); !seen {
		s.log().Log(context.Background(), slog.LevelError, "toast.kind.dropped", "kind", kind, "code", reason)
	}
}

// refused logs a refused call once per call and code.
func (s *Service) refused(call, code string) {
	if _, seen := s.once.LoadOrStore("refused\x00"+call+"\x00"+code, true); !seen {
		s.log().Log(context.Background(), slog.LevelError, "toast.call.refused", "call", call, "code", code)
	}
}

// raising is one checked raise, before its receivers are written.
type raising struct {
	at        time.Time
	kind      *Kind
	facts     map[string]any
	subject   string
	route     string
	filter    string // the filter value, "" for an unfiltered kind
	receivers []string
	devices   Devices
	sync      bool // a Sync raise: it holds for the kind's Hold, and a reopen pushes nothing
}

// prepare checks a raise's subject, facts, route and receivers and answers
// it with its facts sanitized and capped, or a dropError.
func (s *Service) prepare(k *Kind, subject, route string, in map[string]any, to Receivers) (*raising, error) {
	if subject == "" || len(subject) > maxSubject {
		return nil, &dropError{dropSubject}
	}
	r := &raising{kind: k, subject: subject}
	var err error
	if r.facts, r.filter, err = checkFacts(k, in); err != nil {
		return nil, err
	}
	if route == "" {
		route = renderRoute(k.Route, in)
	}
	if !rootRelative(route) {
		return nil, &dropError{dropRoute}
	}
	r.route = route
	if r.receivers, err = s.receivers(k, to); err != nil {
		return nil, err
	}
	return r, nil
}

// checkFacts answers k's declared facts from in, strings clipped at their
// caps and integers as int64, and the filter value. A fact absent or of the
// wrong type is fact_missing; a filter fact that is not a string or an
// integer on the id pattern is filter_value.
func checkFacts(k *Kind, in map[string]any) (out map[string]any, filter string, err error) {
	out = make(map[string]any, len(k.Facts))
	for _, f := range k.Facts {
		v, ok := in[f.Name]
		if !ok {
			return nil, "", &dropError{dropFactMissing}
		}
		if f.Name == k.Filter {
			text, ok := filterText(v)
			if !ok {
				return nil, "", &dropError{dropFilterValue}
			}
			filter = text
		}
		if _, isTime := v.(time.Time); isTime != f.Time {
			return nil, "", &dropError{dropFactMissing}
		}
		switch v := v.(type) {
		case time.Time:
			out[f.Name] = v.UTC()
		case string:
			out[f.Name] = words.Clip(v, f.Cap)
		case int:
			out[f.Name] = int64(v)
		case int64, bool:
			out[f.Name] = v
		default:
			return nil, "", &dropError{dropFactMissing}
		}
	}
	return out, filter, nil
}

func filterText(v any) (string, bool) {
	var text string
	switch v := v.(type) {
	case string, int, int64:
		text = factText(v)
	default:
		return "", false
	}
	return text, filterValueID.MatchString(text)
}

// renderRoute fills a route template from facts, each value path-escaped.
func renderRoute(tpl string, facts map[string]any) string {
	slots := make(map[string]string, len(facts))
	for name, v := range facts {
		slots[name] = url.PathEscape(factText(v))
	}
	return words.Render(tpl, slots)
}

// rootRelative answers whether route stays on the app's origin. The WHATWG
// URL parser (https://url.spec.whatwg.org/#concept-basic-url-parser) strips
// tabs and newlines and reads a backslash as a slash, so "/\t/host" would
// resolve as "//host".
func rootRelative(route string) bool {
	return strings.HasPrefix(route, "/") && !strings.HasPrefix(route, "//") &&
		!strings.ContainsFunc(route, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' })
}

// receivers resolves to against k's receiver rule, each account once.
func (s *Service) receivers(k *Kind, to Receivers) ([]string, error) {
	if !to.audience && (to.rule == 0 || to.rule != k.Receivers) {
		return nil, &dropError{dropReceiverRule}
	}
	accounts := to.accounts
	if to.rule == RuleRole {
		var err error
		if accounts, err = s.members(to.role); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(accounts))
	for _, a := range accounts {
		switch {
		case a == "" && to.rule != RuleRole:
			return nil, &dropError{dropReceiverRule}
		case a != "" && !slices.Contains(out, a):
			out = append(out, a)
		}
	}
	return out, nil
}

// members resolves a role through Config.Members.
func (s *Service) members(role string) ([]string, error) {
	if role == "" {
		return nil, &dropError{dropReceiverRule}
	}
	accounts, err := s.cfg.Members(context.Background(), role)
	if err != nil {
		return nil, fmt.Errorf("toast: Members(%s): %w", role, err)
	}
	return accounts, nil
}

// raise writes r for each of its receivers.
func (s *Service) raise(tx Tx, r *raising) error {
	if r.at.IsZero() {
		r.at = s.clock.Now()
	}
	for _, receiver := range r.receivers {
		if err := s.dropped(r.kind.Name, s.raiseFor(tx, r, receiver)); err != nil {
			return err
		}
	}
	return nil
}

// raiseFor applies the sent record's steps for one receiver.
func (s *Service) raiseFor(tx Tx, r *raising, receiver string) error {
	k := r.kind
	p, err := s.person(tx, receiver)
	if err != nil {
		return err
	}
	included := s.includes(&p, k, r.filter)
	open, found, err := tx.OpenToast(receiver, r.subject)
	if err != nil {
		return err
	}
	if found {
		var done bool
		if found, done, err = s.meetOpen(tx, k, &open, included); err != nil || done {
			return err
		}
	}
	if !found && !included {
		return nil
	}
	row, err := s.newRow(tx, r, receiver)
	if err != nil {
		return err
	}
	if !found {
		return s.place(tx, &row, &p, false)
	}
	return s.replaceOpen(tx, &row, &open, &p)
}

// replaceOpen writes row in open's place: in place of a row of its own
// kind; for another kind in open's window when windowKept, moving open's
// count, and otherwise leaving open's window.
func (s *Service) replaceOpen(tx Tx, row, open *ToastRow, p *person) error {
	sameKind := open.Kind == row.Kind
	inPlace(row, open, sameKind)
	kept := sameKind
	if !sameKind {
		var err error
		if kept, err = s.windowKept(tx, row, open, p); err != nil {
			return err
		}
	}
	if err := s.place(tx, row, p, kept); err != nil {
		return err
	}
	switch {
	case sameKind:
		return nil
	case kept:
		return s.moveCount(tx, row, open.Kind, p)
	case open.Window != "":
		return s.leaveWindow(tx, open.Window, s.countKeyOf(open.Kind), Closed, CauseSuperseded)
	}
	return nil
}

// windowKept reports whether row, replacing open of another kind, stays in
// open's window: both gather into one fold or digest, and row would join
// open's window. It then keeps open's fold and window on row.
func (s *Service) windowKept(tx Tx, row, open *ToastRow, p *person) (bool, error) {
	k, old := s.kinds.byName[row.Kind], s.kinds.byName[open.Kind]
	if open.Window == "" || old == nil || k.Into == "" || k.Into != old.Into {
		return false, nil
	}
	w, err := s.window(tx, row, s.kinds.byName[k.Into], p.loc, s.clock.Now())
	if err != nil || w.ID != open.Window {
		return false, err
	}
	row.Fold, row.Window = open.Fold, open.Window
	return true, nil
}

// moveCount moves one count of row's window from oldKind's count key to
// row's, with the members and open members unchanged, and rewrites the
// window's fold or digest toast when it has one and p's preferences include
// it.
func (s *Service) moveCount(tx Tx, row *ToastRow, oldKind string, p *person) error {
	gk := s.kinds.byName[s.kinds.byName[row.Kind].Into]
	w, found, err := tx.Window(row.Window)
	if err != nil || !found {
		return err
	}
	if key := s.countKeyOf(oldKind); w.Counts[key] > 0 {
		w.Counts[key]--
	}
	if err := s.tally(tx, &w, groupOf(gk), row); err != nil {
		return err
	}
	if w.Toast != "" && s.includes(p, gk, "") {
		if _, err := s.writeGatherer(tx, &w, gk, p, s.clock.Now()); err != nil {
			return err
		}
	}
	return tx.PutWindow(w)
}

// inPlace makes row replace open in place: it keeps open's id and any hold
// or cap, and a raise of open's own kind keeps its fold and window.
func inPlace(row, open *ToastRow, sameKind bool) {
	row.ID, row.Push = open.ID, replacePush(open.Push, row.Push)
	if sameKind {
		row.Fold, row.Window = open.Fold, open.Window
	}
}

// meetOpen applies the precedence rules to the receiver's open toast on
// the subject before a raise of k: a fold's or digest's drops the raise, a
// locked one stands against an unlocked raise, a locked raise supersedes an
// unlocked one, and a receiver whose preferences leave k out has another
// kind's closed Resolved. It answers whether the raise replaces open in
// place, and whether the raise is done.
func (s *Service) meetOpen(tx Tx, k *Kind, open *ToastRow, included bool) (replace, done bool, err error) {
	locked := k.Locked == LockedBoth
	switch {
	case isGatherer(s.kinds.byName[open.Kind]):
		return false, true, &dropError{dropSubject}
	case open.Locked && !locked:
		return false, true, nil
	case locked && !open.Locked:
		return false, false, s.endRow(tx, open, Closed, CauseSuperseded)
	case !included && open.Kind == k.Name:
		return false, true, nil
	case !included:
		return false, true, s.endRow(tx, open, Closed, CauseResolved)
	}
	return true, false, nil
}

// newRow answers r's row for receiver with a new id and its first push
// state, its grants recorded for CurrentGrants.
func (s *Service) newRow(tx Tx, r *raising, receiver string) (ToastRow, error) {
	now := s.clock.Now()
	row := ToastRow{
		Receiver: receiver, Kind: r.kind.Name, Subject: r.subject, Facts: r.facts, Route: r.route,
		RaisedAt: r.at, UpdatedAt: now, ExpiresAt: r.at.Add(kindTTL(r.kind)), State: Open,
		Locked: r.kind.Locked == LockedBoth, Devices: r.devices.filter, Seq: r.devices.seq,
	}
	var err error
	if row.Push, row.Quiet, err = s.freshPush(tx, r, receiver, now); err != nil {
		return ToastRow{}, err
	}
	if row.ID, err = newID(); err != nil {
		return ToastRow{}, err
	}
	if row.Devices == DevicesCurrent {
		if row.Grants, err = liveGrants(tx, receiver); err != nil {
			return ToastRow{}, err
		}
	}
	return row, nil
}

// freshPush answers a new row's push state and whether it is quiet: a Sync
// raise holds for the kind's Hold, and one that reopens a subject its kind
// closed less than reopenWindow ago pushes nothing and pops nowhere.
func (s *Service) freshPush(tx Tx, r *raising, receiver string, now time.Time) (p Push, quiet bool, err error) {
	if !r.sync {
		return Push{State: PushNew}, false, nil
	}
	last, found, err := tx.LastToast(receiver, r.subject)
	if err != nil {
		return Push{}, false, err
	}
	if found && last.Kind == r.kind.Name && (last.State == Closed || last.State == Expired) && now.Sub(last.ClosedAt) < reopenWindow {
		return Push{State: PushNone}, true, nil
	}
	return Push{State: PushHeld, HoldUntil: now.Add(kindHold(r.kind))}, false, nil
}

// replacePush keeps a replaced row's hold or cap, which a replace never
// cuts short, and otherwise decides the replacement again.
func replacePush(old, fresh Push) Push {
	if old.State == PushHeld || old.State == PushCapped {
		return old
	}
	return fresh
}

func (s *Service) countKeyOf(kind string) string {
	if k, ok := s.kinds.byName[kind]; ok {
		return countKey(k)
	}
	return ""
}

// place writes row: a member joins its window, unless kept keeps it in the
// window it was in, and a locked row writes its deliveries.
func (s *Service) place(tx Tx, row *ToastRow, p *person, kept bool) error {
	k := s.kinds.byName[row.Kind]
	gk, member := s.kinds.byName[k.Into]
	switch {
	case member && gatheredOnly(gk):
		row.Push, row.ExpiresAt = Push{State: PushNone}, time.Time{}
	case row.Fold != "":
		row.Push = Push{State: PushNone}
	}
	if row.Locked {
		if err := s.lockedDeliveries(tx, row); err != nil {
			return err
		}
	}
	if !member || kept && row.Window != "" {
		return s.putRaised(tx, row, k)
	}
	return s.join(tx, row, k, gk, p)
}

// putRaised writes a raised row and counts it.
func (s *Service) putRaised(tx Tx, row *ToastRow, k *Kind) error {
	if err := tx.PutToast(*row); err != nil {
		return err
	}
	s.metrics.raised.Inc(levelLabels[k.Level-1])
	return nil
}

// newID answers 16 random bytes, base64url.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
