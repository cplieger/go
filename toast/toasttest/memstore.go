package toasttest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/toast"
)

// defaultBound is toaststore's default per-receiver bound.
const defaultBound = 10_000

// The expiry deadlines, toaststore's leases.
const (
	closedToastLife       = 30 * 24 * time.Hour
	settledDeliveryLife   = 24 * time.Hour
	clearedConditionLife  = 30 * 24 * time.Hour
	endedInstallationLife = 30 * 24 * time.Hour
)

var (
	errTxDone       = errors.New("toasttest: transaction used after its fn returned")
	errReadOnly     = errors.New("toasttest: write in a View")
	errForeignTxn   = errors.New("toasttest: Txn is not an open Update of this MemStore")
	errNoKey        = errors.New("toasttest: row without its key")
	errOpenTaken    = errors.New("toasttest: another open toast holds the receiver and subject")
	errEndpoint     = errors.New("toasttest: another subscription holds the endpoint")
	errLimit        = errors.New("toasttest: limit below 1")
	errPosition     = errors.New("toasttest: malformed position")
	errUnknownToken = errors.New("toasttest: unknown clear token")
	errUnknownTable = errors.New("toasttest: unknown table")
)

// MemStore is an in-memory toast.Store with the same expiry and
// per-receiver bound as toaststore. Its deadlines are read at now, and its
// Expire step deletes the rows past them. It gives each Update one stamp,
// strictly above the last, which every PutToast in that Update sets as Rev,
// and runs its Updates one at a time. A failed Update writes nothing.
type MemStore struct {
	now     func() time.Time
	cur     *state // published at commit and never written again
	changed map[string]struct{}
	sem     chan struct{} // held by the running write, a cancellable lock
	wake    chan struct{}
	bound   int
	stamp   uint64
	tokens  uint64
	mu      sync.Mutex // guards cur, changed and stamp
}

var _ toast.Store = (*MemStore)(nil)

// NewMemStore answers an empty MemStore. bound is the toasts a receiver may
// hold; 0 is toaststore's default.
func NewMemStore(bound int, now func() time.Time) *MemStore {
	if bound == 0 {
		bound = defaultBound
	}
	return &MemStore{
		now:     now,
		cur:     newState(),
		changed: map[string]struct{}{},
		sem:     make(chan struct{}, 1),
		wake:    make(chan struct{}, 1),
		bound:   bound,
	}
}

// Update runs fn in a write transaction and commits what it wrote when fn
// answers nil.
func (m *MemStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.unlock()
	m.mu.Lock()
	tx := &memTx{m: m, s: m.cur.clone(), changed: map[string]struct{}{}, stamp: m.stamp + 1, write: true}
	m.mu.Unlock()
	err := run(tx, fn)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.cur, m.stamp = tx.s, tx.stamp
	for r := range tx.changed {
		m.changed[r] = struct{}{}
	}
	m.mu.Unlock()
	if tx.wake {
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

// View runs fn in a read transaction over the last commit.
func (m *MemStore) View(ctx context.Context, fn func(toast.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	tx := &memTx{m: m, s: m.cur}
	m.mu.Unlock()
	return run(tx, fn)
}

func run(tx *memTx, fn func(toast.Tx) error) error {
	defer tx.done.Store(true)
	return fn(tx)
}

// In answers the transaction of txn, which must wrap the toast.Tx one of
// this store's Updates passed to its fn, while that fn runs.
func (m *MemStore) In(txn toast.Txn) (toast.Tx, error) {
	tx, ok := txn.Unwrap().(*memTx)
	if !ok || tx.m != m || !tx.write || tx.done.Load() {
		return nil, errForeignTxn
	}
	return tx, nil
}

// Wake answers the store's one-slot commit signal.
func (m *MemStore) Wake() <-chan struct{} { return m.wake }

// Changed answers, in order, and forgets the receivers committed PutToast
// calls wrote since the last call.
func (m *MemStore) Changed() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Sorted(maps.Keys(m.changed))
	clear(m.changed)
	return out
}

// Expire deletes the rows whose deadline now has reached: a closed toast
// 30 days after ClosedAt with its deliveries, a settled delivery 24 hours
// after SettledAt, a cleared condition 30 days after ClearedAt and an ended
// installation 30 days after EndedAt with its subscriptions.
func (m *MemStore) Expire(ctx context.Context) error {
	return m.write(ctx, func(s *state) error {
		now := m.now()
		due := func(at time.Time, life time.Duration) bool { return !at.IsZero() && !now.Before(at.Add(life)) }
		for id, r := range s.toasts {
			if r.State != toast.Open && due(r.ClosedAt, closedToastLife) {
				s.deleteToast(id)
			}
		}
		maps.DeleteFunc(s.deliveries, func(_ deliveryKey, r *toast.DeliveryRow) bool {
			return r.State != toast.DeliveryPending && due(r.SettledAt, settledDeliveryLife)
		})
		maps.DeleteFunc(s.conditions, func(_ conditionKey, r *toast.ConditionRow) bool {
			return !r.Present && due(r.ClearedAt, clearedConditionLife)
		})
		for id, r := range s.installations {
			if due(r.EndedAt, endedInstallationLife) {
				s.deleteInstallation(id)
			}
		}
		return nil
	})
}

// The tables a Clear names.
const (
	tableToasts        = "toasts"
	tableDeliveries    = "deliveries"
	tableConditions    = "conditions"
	tableWindows       = "windows"
	tableValues        = "window_values"
	tableCursors       = "cursors"
	tablePreferences   = "preferences"
	tableInstallations = "installations"
	tableSubscriptions = "subscriptions"
	tableCheckpoint    = "checkpoint"
	tableServerKey     = "server_key"
	tableForgotten     = "forgotten"
)

// clearGroups and cascadeChildren are toaststore's ClearGroups and cascades.
var (
	clearGroups = [][]string{
		{tableToasts, tableWindows, tableValues},
		{tableSubscriptions, tableCheckpoint, tableServerKey, tableCursors},
	}
	cascadeChildren = map[string][]string{
		tableToasts:        {tableDeliveries},
		tableWindows:       {tableValues},
		tableInstallations: {tableSubscriptions},
	}
)

// The reasons a Clear carries. A MemStore clears only as a format change
// does, since toast.Store has no clear call.
const (
	reasonFormat  = "format"
	reasonGroup   = "group"
	reasonCascade = "cascade"
)

// reportClear empties table with everything its ClearGroup and cascades
// reach, as a format change does in toaststore, and reports one Clear per
// table emptied: table itself with reason format, a table its group reached
// with reason group and cause table, and a cascade child with reason
// cascade and its parent as cause.
func (m *MemStore) reportClear(ctx context.Context, table string) error {
	if !slices.Contains(tables, table) {
		return errUnknownTable
	}
	return m.write(ctx, func(s *state) error {
		reached := []toast.Clear{{Table: table, Reason: reasonFormat}}
		for i := 0; i < len(reached); i++ {
			t := reached[i].Table
			for _, g := range clearGroups {
				if slices.Contains(g, t) {
					reached = appendNew(reached, g, reasonGroup, table)
				}
			}
			reached = appendNew(reached, cascadeChildren[t], reasonCascade, t)
		}
		for i := range reached {
			s.empty(reached[i].Table)
			m.tokens++
			reached[i].Token = "clear-" + strconv.FormatUint(m.tokens, 10)
		}
		s.clears = append(s.clears, reached...)
		return nil
	})
}

func appendNew(reached []toast.Clear, tables []string, reason, cause string) []toast.Clear {
	for _, t := range tables {
		if !slices.ContainsFunc(reached, func(c toast.Clear) bool { return c.Table == t }) {
			reached = append(reached, toast.Clear{Table: t, Reason: reason, Cause: cause})
		}
	}
	return reached
}

// markUnopenable makes the subscription id no longer open, as a replaced
// key file does to a sealed row in toaststore.
func (m *MemStore) markUnopenable(ctx context.Context, id string) error {
	return m.write(ctx, func(s *state) error {
		if _, ok := s.subscriptions[id]; !ok {
			return errNoKey
		}
		s.unopenable[id] = struct{}{}
		return nil
	})
}

// write runs fn on a copy of the state and publishes it when fn answers nil,
// as a store-side write with no Tx.
func (m *MemStore) write(ctx context.Context, fn func(*state) error) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.unlock()
	m.mu.Lock()
	s := m.cur.clone()
	m.mu.Unlock()
	if err := fn(s); err != nil {
		return err
	}
	m.mu.Lock()
	m.cur = s
	m.mu.Unlock()
	return nil
}

func (m *MemStore) lock(ctx context.Context) error {
	select {
	case m.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *MemStore) unlock() { <-m.sem }

type (
	deliveryKey  struct{ toast, subscription string }
	conditionKey struct{ kind, subject string }
	valueKey     struct {
		window string
		hash   [8]byte
	}
)

var tables = []string{
	tableToasts, tableDeliveries, tableConditions, tableWindows, tableValues, tableCursors,
	tablePreferences, tableInstallations, tableSubscriptions, tableCheckpoint, tableServerKey, tableForgotten,
}

// state is one version of the tables. Its rows are shared between versions,
// so no code writes into a stored row: a Put stores a copy and a read
// answers one.
type state struct {
	toasts        map[string]*toast.ToastRow
	deliveries    map[deliveryKey]*toast.DeliveryRow
	conditions    map[conditionKey]*toast.ConditionRow
	windows       map[string]*toast.WindowRow
	values        map[valueKey]struct{}
	preferences   map[string]*toast.PreferencesRow
	installations map[string]*toast.InstallationRow
	subscriptions map[string]*toast.SubscriptionRow
	forgotten     map[string]struct{}
	unopenable    map[string]struct{} // subscription ids whose rows no longer open
	serverKey     *toast.ServerKeyRow
	cursor        *toast.Cursor
	checkpoint    *uint64
	clears        []toast.Clear
}

func newState() *state {
	return &state{
		toasts:        map[string]*toast.ToastRow{},
		deliveries:    map[deliveryKey]*toast.DeliveryRow{},
		conditions:    map[conditionKey]*toast.ConditionRow{},
		windows:       map[string]*toast.WindowRow{},
		values:        map[valueKey]struct{}{},
		preferences:   map[string]*toast.PreferencesRow{},
		installations: map[string]*toast.InstallationRow{},
		subscriptions: map[string]*toast.SubscriptionRow{},
		forgotten:     map[string]struct{}{},
		unopenable:    map[string]struct{}{},
	}
}

func (s *state) clone() *state {
	c := *s
	c.toasts = maps.Clone(s.toasts)
	c.deliveries = maps.Clone(s.deliveries)
	c.conditions = maps.Clone(s.conditions)
	c.windows = maps.Clone(s.windows)
	c.values = maps.Clone(s.values)
	c.preferences = maps.Clone(s.preferences)
	c.installations = maps.Clone(s.installations)
	c.subscriptions = maps.Clone(s.subscriptions)
	c.forgotten = maps.Clone(s.forgotten)
	c.unopenable = maps.Clone(s.unopenable)
	c.clears = slices.Clone(s.clears)
	return &c
}

func (s *state) deleteToast(id string) {
	delete(s.toasts, id)
	maps.DeleteFunc(s.deliveries, func(k deliveryKey, _ *toast.DeliveryRow) bool { return k.toast == id })
}

func (s *state) deleteWindow(id string) {
	delete(s.windows, id)
	maps.DeleteFunc(s.values, func(k valueKey, _ struct{}) bool { return k.window == id })
}

func (s *state) deleteInstallation(id string) {
	delete(s.installations, id)
	maps.DeleteFunc(s.subscriptions, func(_ string, r *toast.SubscriptionRow) bool { return r.Installation == id })
}

func (s *state) empty(table string) {
	switch table {
	case tableToasts:
		clear(s.toasts)
	case tableDeliveries:
		clear(s.deliveries)
	case tableConditions:
		clear(s.conditions)
	case tableWindows:
		clear(s.windows)
	case tableValues:
		clear(s.values)
	case tablePreferences:
		clear(s.preferences)
	case tableInstallations:
		clear(s.installations)
	case tableSubscriptions:
		clear(s.subscriptions)
	case tableCursors:
		s.cursor = nil
	case tableCheckpoint:
		s.checkpoint = nil
	case tableServerKey:
		s.serverKey = nil
	case tableForgotten:
		clear(s.forgotten)
	}
}
