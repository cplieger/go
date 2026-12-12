package toast

import (
	"context"
	"iter"
	"time"
)

// Txn is the caller's write transaction as the store package made it with
// WrapTxn. toast passes it back to its
// Store unchanged and calls no method on it, so it cannot commit, roll back
// or open one. WrapTxn and Unwrap are for Store implementations only.
type Txn struct{ tx any }

// WrapTxn wraps a store's transaction for toast's calls.
func WrapTxn(tx any) Txn { return Txn{tx: tx} }

// Unwrap answers the transaction WrapTxn was given; nil for the zero Txn.
func (t Txn) Unwrap() any { return t.tx }

// Store is toast's storage. Update and View open the store's own
// transactions; In opens the caller's. Every Tx method is a read or write
// inside one transaction and never blocks on the network. An iterator a Tx
// method returns is valid only inside the fn of its transaction, because the
// store's cursors belong to the transaction.
//
// In must also accept WrapTxn(tx) for a tx the store's own Update passed to
// fn, answering that same transaction.
type Store interface {
	Update(ctx context.Context, fn func(Tx) error) error
	View(ctx context.Context, fn func(Tx) error) error
	In(txn Txn) (Tx, error)
	// Wake is a one-slot channel the store sends on, without blocking, after
	// a commit whose transaction called PutToast or PutCursorAndCheckpoint.
	// A commit that called only PutPush sends nothing.
	Wake() <-chan struct{}
	// Changed answers, and forgets, the receivers whose toast rows a
	// committed PutToast wrote since the last call, each once. It is kept in
	// memory: a restart loses it, and every page re-reads on reconnect.
	Changed() []string
}

// Tx is one transaction over toast's tables. Reads on a View Tx write nothing.
// A write of a row with a key already stored replaces that row, and a delete
// of a key with no row answers nil.
type Tx interface {
	// toasts
	Toast(id string) (ToastRow, bool, error)
	OpenToast(receiver, subject string) (ToastRow, bool, error)
	LastToast(receiver, subject string) (ToastRow, bool, error) // the newest raise, open or closed
	ToastsBySubject(subject string) iter.Seq2[ToastRow, error]
	// OpenToastsByPrefix answers open rows of every receiver whose subject
	// starts with prefix, in subject then receiver order, after the position
	// from ("" for the first), and the next position, "" after the last.
	OpenToastsByPrefix(prefix, from string, limit int) ([]ToastRow, string, error)
	ToastsOf(receiver string, r Range) ([]ToastRow, string, error)  // newest raise first; the string is the next position, "" after the last
	Undecided(limit int) ([]ToastRow, error)                        // open rows whose push state is PushNew, oldest Rev first
	HeldDue(before time.Time, limit int) ([]ToastRow, error)        // open PushHeld rows with HoldUntil before it, earliest first
	CappedDue(before time.Time, limit int) ([]ToastRow, error)      // open PushCapped rows with HoldUntil before it, earliest first
	ExpiringToasts(before time.Time, limit int) ([]ToastRow, error) // open rows with a non-zero ExpiresAt before it, earliest first
	// PutToast writes the row, sets its Rev to the transaction's stamp, one
	// per transaction and above every earlier one, and adds its receiver to
	// Changed once the transaction commits. Before it writes anything it
	// answers an error matching ErrBound for a new unlocked row whose
	// receiver is at its bound, leaving the transaction usable; a Locked row
	// and a rewrite of a stored row are never refused.
	PutToast(ToastRow) error
	// PutPush writes only the row's Push, keeping Rev and adding nothing to
	// Changed. For an id with no row it answers an error matching ErrNoToast
	// before it writes anything, leaving the transaction usable.
	PutPush(id string, p Push) error

	// deliveries
	DeliveriesOf(toastID string) ([]DeliveryRow, error)               // in subscription id order
	DueDeliveries(before time.Time, limit int) ([]DeliveryRow, error) // pending rows with NextAt before it, earliest first
	PutDelivery(DeliveryRow) error
	DeleteDelivery(toastID, subscriptionID string) error

	// conditions
	Condition(kind, subject string) (ConditionRow, bool, error)
	ConditionsOf(kind string) iter.Seq2[ConditionRow, error] // in subject order, the kind's own row first
	PutCondition(ConditionRow) error                         // Subject "" is the kind's own row

	// windows of folds and digests
	Window(id string) (WindowRow, bool, error)
	LatestWindow(receiver, kind, group string) (WindowRow, bool, error) // the group's window with the latest Start
	DueWindows(before time.Time, limit int) ([]WindowRow, error)        // unsettled fold windows with End before it, earliest first
	OpenWindows(kind string) iter.Seq2[WindowRow, error]                // the kind's digest windows not yet delivered
	CarriedWindows(kind string) iter.Seq2[WindowRow, error]             // the kind's delivered windows with an open member
	Members(window string) iter.Seq2[ToastRow, error]                   // the toast rows whose Window is it
	// AddSeen records hash, the first 8 bytes of SHA-256 of a List value,
	// among the window's values and answers whether it was new; a hash
	// already recorded answers false and leaves the transaction usable.
	AddSeen(window string, hash [8]byte) (added bool, err error)
	PutWindow(WindowRow) error
	DeleteWindow(id string) error // takes the window's values with it

	// people
	Preferences(account string) (PreferencesRow, bool, error)
	PutPreferences(PreferencesRow) error
	PreferencesClearing(filter, value string) ([]string, error) // in account order, the accounts whose cleared values for filter hold value
	Installation(id string) (InstallationRow, bool, error)
	// Installations answers every account's installations in id order after
	// the position from ("" for the first), and the next position, "" after
	// the last, for the reconcile after a clear of the grants' group.
	Installations(from string, limit int) ([]InstallationRow, string, error)
	PutInstallation(InstallationRow) error
	DeleteInstallation(id string) error // takes its subscriptions with it
	Subscription(id string) (SubscriptionRow, bool, error)
	SubscriptionByEndpoint(endpoint string) (SubscriptionRow, bool, error)
	SubscriptionsOf(account string) ([]SubscriptionRow, error) // in id order
	// Subscriptions answers every account's subscriptions in id order after
	// the position from ("" for the first), and the next position, "" after
	// the last, for the key loss and the resets that end every grant.
	Subscriptions(from string, limit int) ([]SubscriptionRow, string, error)
	SubscriptionCount() (int64, error)     // every stored subscription, kept as a count and never scanned
	PutSubscription(SubscriptionRow) error // the store seals Endpoint, P256dh and Auth; one row per endpoint
	DeleteSubscription(id string) error
	// DeleteUnopenable deletes every subscription whose sealed fields no
	// longer open, as after the key file was replaced, and answers how many.
	// Until then every other subscription read answers no such row. toast
	// calls it at each key open.
	DeleteUnopenable() (int, error)
	// MarkForgotten records a deleted account whose rows wait for its owed
	// deliveries to settle.
	MarkForgotten(account string) error
	// Forgotten answers the marked accounts in account order after the
	// position from ("" for the first), and the next position, "" after
	// the last, so the forget pass reads past accounts that still owe a
	// locked delivery.
	Forgotten(from string, limit int) ([]string, string, error)
	// DeleteAccount deletes every row keyed to account: its toasts with
	// their deliveries, its windows with their values, its installations
	// with their subscriptions, its preferences and its forgotten mark.
	DeleteAccount(account string) error
	// DeletePeople deletes every toast, delivery, condition, window,
	// installation, subscription, preference and forgotten mark, and
	// reports no clear: it is toast's own write.
	DeletePeople() error

	// the grants' group
	ServerKey() (ServerKeyRow, bool, error)
	PutServerKey(ServerKeyRow) error
	Cursor() (Cursor, bool, error)
	Checkpoint() (uint64, bool, error)
	PutCursorAndCheckpoint(Cursor) error // writes the cursor and sets the checkpoint to its Seq

	// Clears answers the clears the store reported durably and toast has not
	// acknowledged; toast reads and acknowledges them in one Update and
	// never stores a token.
	Clears() ([]Clear, error)
	AckClear(token string) error
}

// Range selects a page of a receiver's toasts.
type Range struct {
	From     string // a position ToastsOf answered, "" for the first page
	Limit    int
	OpenOnly bool
}

// Push is a toast row's push state and the time the loop next acts on it.
type Push struct {
	HoldUntil time.Time // PushHeld: the away hold's end; PushCapped: the end of the hour, in the receiver's zone, that capped it; zero otherwise
	State     PushState
}

// PushState is where the delivery loop stands on a toast row.
type PushState uint8

// The push states.
const (
	PushNew    PushState = iota + 1 // written by a raise or a replace; the loop has not decided
	PushNone                        // no push: looking, a surface off, or no eligible subscription
	PushHeld                        // waiting out the away hold
	PushSent                        // deliveries written
	PushCapped                      // held for the browser past the hourly cap, until the end-of-hour fold counts it
)

// State is a toast's state.
type State uint8

// The states.
const (
	Open State = iota + 1
	Dismissed
	Seen
	Closed
	Expired
)

// CloseCause is why toast closed a row; the zero CloseCause is none, as for
// an open, dismissed or seen row.
type CloseCause uint8

// The close causes.
const (
	CauseResolved   CloseCause = iota + 1 // the app's Close or ClosePrefix with Resolved, or a Sync absence
	CauseMuted                            // the app's Close or ClosePrefix with Muted
	CauseKindOff                          // the person's preferences turned the kind off
	CauseFolded                           // a member that delivers only through its fold or digest, which ended
	CauseSuperseded                       // another row took its place
)

// DeviceFilter is how a toast row picks its receiver's eligible
// subscriptions.
type DeviceFilter uint8

// The device filters. The zero DeviceFilter is DevicesAll.
const (
	DevicesAll     DeviceFilter = iota // every live subscription
	DevicesAtSeq                       // the grants valid when security-log entry Seq committed
	DevicesCurrent                     // the subscriptions in Grants, live at the raise
)

// ToastRow is one toast for one receiver.
type ToastRow struct { //nolint:revive // exported: every row type names its table, and Row alone would not say which
	RaisedAt  time.Time
	UpdatedAt time.Time
	ClosedAt  time.Time
	// ExpiresAt is the open row's TTL end, RaisedAt plus its kind's TTL; zero
	// for a member that delivers only through its fold or digest.
	ExpiresAt time.Time
	Facts     map[string]any // string, int64, bool or time.Time, sanitized and capped at raise
	ID        string         // 16 random bytes, base64url
	Receiver  string         // the account id
	Kind      string
	Subject   string
	Route     string
	Fold      string // the fold or digest toast it lists under, "" for none
	Window    string // the window it joined, or a fold's or digest's the window it shows; "" for none
	Push      Push
	Grants    []string // DevicesCurrent: the receiver's live subscription ids at the raise
	Rev       uint64   // the store's stamp at the row's last PutToast
	Seq       uint64   // DevicesAtSeq: the security-log entry's Seq
	State     State
	Cause     CloseCause
	Devices   DeviceFilter
	Locked    bool // the kind is LockedBoth; the store's bound reads it
	Quiet     bool // a Sync reopen inside the reopen window: it pops on no surface
}

// DeliveryState is one delivery's state.
type DeliveryState uint8

// The delivery states.
const (
	DeliveryPending DeliveryState = iota + 1
	DeliveryAccepted
	DeliveryFailed
	DeliveryExpired
)

// DeliveryRow is one toast's delivery to one subscription.
type DeliveryRow struct {
	NextAt         time.Time // a pending delivery's next attempt
	SettledAt      time.Time // zero while pending
	FirstAt        time.Time // its first attempt, which its retry budget counts from; zero before it
	ToastID        string
	SubscriptionID string
	Attempts       int
	State          DeliveryState
	Locked         bool
	Replace        bool // the subscription already accepted this toast: the push is a silent replacement
}

// ConditionRow is one subject's presence for a condition-backed kind. The
// row with an empty Subject is the kind's own: Present once its baseline
// Sync ran, so the first Sync after a first start or a clear baselines.
type ConditionRow struct {
	Since     time.Time      // when the subject became present
	ClearedAt time.Time      // when it was last absent; zero while present
	Material  map[string]any // the kind's Material facts at the last Sync
	Kind      string
	Subject   string
	Toast     string // the open toast's id, "" for none
	Present   bool
}

// WindowRow is one window of a fold or digest for one receiver and group.
// It keeps the tallies the words render from, so a member joining never
// reads the other members. The hashes of its distinct List values are the
// window's values (Tx.AddSeen).
type WindowRow struct {
	Start     time.Time      // a fold window's start; a digest window's first member
	End       time.Time      // a fold window's end; zero on a digest window
	Last      time.Time      // a digest window: the group's previous delivery, zero for none
	Delivered time.Time      // when a digest window delivered; zero before
	Counts    map[string]int // count key to members
	ID        string         // 16 random bytes, base64url
	Receiver  string
	Kind      string   // the fold or digest kind
	Group     string   // the By fact's value; "" without By
	Label     string   // the Label fact's value of the member that opened the window; "" without Label
	Toast     string   // the fold's or digest's toast id once it formed
	Named     []string // the List fact's first Show distinct values
	Members   int      // members that joined
	Open      int      // of those, still open
	Distinct  int      // distinct List values that joined, counted when AddSeen answers true
	Settled   bool     // past its End, or delivered: it takes no new member
}

// PreferencesRow is one account's stored preference document.
type PreferencesRow struct {
	Custom   map[string]Switches // set only when Preset is "custom"
	Filters  map[string][]string // filter id to the values the person cleared
	Account  string
	Preset   string // a preset id, or "custom"
	TZ       string // IANA zone, "" for the app's
	Revision string // toast's opaque tag, new at each write
}

// InstallationRow is one device's enrolment, which its proof names.
type InstallationRow struct {
	StoppedAt time.Time // the stop marker; zero for none
	CreatedAt time.Time
	EndedAt   time.Time // when its last subscription ended; zero while one lives
	ID        string    // 32 lowercase hex characters
	Account   string
	Epoch     string   // the accounts epoch it was made under
	ProofHash [32]byte // SHA-256 over the purpose, the id and the proof; never the proof
}

// SubscriptionRow is one delivery grant: a browser's push subscription
// under one installation. Endpoint, P256dh and Auth are in clear here, and
// the store seals them at rest.
type SubscriptionRow struct {
	RenewedAt    time.Time
	CreatedAt    time.Time
	LastOKAt     time.Time // the last accepted send; zero for none
	LastPushAt   time.Time // the last send attempt; zero for none
	ExpiresAt    time.Time // the browser's expirationTime; zero for none
	ID           string    // 16 random bytes, base64url
	Account      string
	Epoch        string // the accounts epoch it was made under
	Endpoint     string
	P256dh       string // base64url of the 65-byte point
	Auth         string // base64url of the 16-byte secret
	Installation string // its installation's id
	PushHost     string
	Origin       string // the matched authority-list entry
	Lang         string
	Binding      string // 16 random bytes, base64url, new at each create
	RenewedBy    string // the access session that last renewed the grant
	Device       string // that session's browser and OS, for the /account list
	KeyID        string // the VAPID key it was made under
	CreatedSeq   uint64 // the security-log head read in its create's transaction; an entry appended after that read and before the commit counts as later
	EndSeq       uint64 // the entry that ended the grant; 0 while live
	Private      bool   // the person hides names
}

// ServerKeyRow is the VAPID key pair.
type ServerKeyRow struct {
	CreatedAt time.Time
	Private   string // the private key as toast sealed it at rest
	KeyID     string
	Epoch     string // the accounts epoch it was made under
	Public    []byte // the 65-byte uncompressed P-256 point
}

// Cursor is the reader's position: the highest Seq handled and the
// accounts epoch it was read under.
type Cursor struct {
	Epoch string
	Seq   uint64
}

// Clear is one durable clear report for one table, which a format change
// or the app's own clear emptied. Token is valid only in the store open
// that read it.
type Clear struct {
	Table string // "toasts", "deliveries", "conditions", "windows", "window_values", "cursors", "preferences", "installations", "subscriptions", "checkpoint", "server_key", "forgotten"
	Token string
}
