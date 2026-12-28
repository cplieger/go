package store

import "time"

// State is a toast's state.
type State uint8

// The states. The tables' indexes and checks name them by number.
const (
	Open      State = 1
	Dismissed State = 2
	Seen      State = 3
	Closed    State = 4
	Expired   State = 5
)

// CloseCause is why toast closed a row; the zero CloseCause is none, as for
// an open, dismissed or seen row.
type CloseCause uint8

// The close causes.
const (
	CauseResolved   CloseCause = 1 // the app's Close or ClosePrefix with Resolved, or a Sync absence
	CauseMuted      CloseCause = 2 // the app's Close or ClosePrefix with Muted
	CauseKindOff    CloseCause = 3 // the person's preferences turned the kind off
	CauseFolded     CloseCause = 4 // a member that delivers only through its fold or digest, which ended
	CauseSuperseded CloseCause = 5 // another row took its place
)

// PushState is where the delivery loop stands on a toast.
type PushState uint8

// The push states.
const (
	PushNew     PushState = 1 // written by a raise or a replace; the loop has not decided
	PushNone    PushState = 2 // no push: shown on a page, a surface off, or no eligible subscription
	PushHeld    PushState = 3 // waiting out the kind's Hold
	PushSent    PushState = 4 // deliveries written
	PushCapped  PushState = 5 // held for the browser past the hourly cap, until the end-of-hour fold counts it
	PushOffered PushState = 6 // waiting for an open page to show it
)

// Push is a toast's push state and the time the loop next acts on it.
type Push struct {
	HoldUntil time.Time // PushHeld: the end of the kind's Hold; PushOffered: the end of the offer; PushCapped: the end of the hour, in the receiver's zone, that capped it; zero otherwise
	State     PushState
}

// DeviceFilter is how a toast picks its receiver's eligible subscriptions.
type DeviceFilter uint8

// The device filters. The zero DeviceFilter is DevicesAll.
const (
	DevicesAll     DeviceFilter = 0 // every live subscription
	DevicesAtSeq   DeviceFilter = 1 // the grants valid when security-log entry Seq committed
	DevicesCurrent DeviceFilter = 2 // the subscriptions in Grants, live at the raise
)

// Toast is one toast for one receiver.
type Toast struct {
	RaisedAt  time.Time
	UpdatedAt time.Time
	ClosedAt  time.Time
	// ExpiresAt is the open row's TTL end, RaisedAt plus its kind's TTL; zero
	// for a member that delivers only through its fold or digest.
	ExpiresAt time.Time
	Facts     map[string]any // string, int64, bool or time.Time
	ID        string         // 16 random bytes, base64url
	Receiver  string         // the account id
	Kind      string
	Subject   string
	Route     string
	Fold      string // the fold or digest toast it lists under, "" for none
	Window    string // the window it joined, or a fold's or digest's the window it shows; "" for none
	Push      Push
	Grants    []string // DevicesCurrent: the receiver's live subscription ids at the raise
	Rev       uint64   // a new and higher number at each PutToast
	Seq       uint64   // DevicesAtSeq: the security-log entry's Seq
	State     State
	Cause     CloseCause
	Devices   DeviceFilter
	Locked    bool // the kind is LockedBoth; the bound reads it
	Quiet     bool // a Sync reopen inside the reopen window: it pops on no surface
}

// DeliveryState is one delivery's state.
type DeliveryState uint8

// The delivery states.
const (
	DeliveryPending  DeliveryState = 1
	DeliveryAccepted DeliveryState = 2
	DeliveryFailed   DeliveryState = 3
	DeliveryExpired  DeliveryState = 4
)

// Delivery is one toast's delivery to one subscription. It goes with either.
type Delivery struct {
	NextAt         time.Time // a pending delivery's next attempt
	SettledAt      time.Time // zero while pending
	FirstAt        time.Time // its first attempt, which its retry budget counts from; zero before it
	HasAt          time.Time // when the subscription last accepted this toast, in any state of the row; zero for never
	ToastID        string
	SubscriptionID string
	Attempts       int
	Turn           int // rises with each decision to send, so an answer to older words settles nothing
	State          DeliveryState
	Locked         bool
}

// Condition is one subject's presence for a condition-backed kind. The row
// with an empty Subject is the kind's own: Present once its baseline Sync ran,
// so the first Sync after a first start or a restore baselines.
type Condition struct {
	Since     time.Time      // when the subject became present
	ClearedAt time.Time      // when it was last absent; zero while present
	Material  map[string]any // the kind's Material facts at the last Sync
	Kind      string
	Subject   string
	Present   bool
}

// Window is one window of a fold or digest for one receiver and group. It
// keeps the tallies the words render from, so a member joining never reads the
// other members.
type Window struct {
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

// Switches are one kind's two switches in a person's own choice.
type Switches struct {
	InApp   bool `json:"in_app"`
	Browser bool `json:"browser"`
}

// Preferences is one account's stored preference document.
type Preferences struct {
	Custom   map[string]Switches // set only when Preset is "custom"
	Account  string
	Preset   string // a preset id, or "custom"
	TZ       string // IANA zone, "" for the app's
	Revision string // toast's opaque tag, new at each write
}

// Installation is one device's enrolment, which its proof names.
type Installation struct {
	StoppedAt time.Time // the stop marker; zero for none
	CreatedAt time.Time
	EndedAt   time.Time // when its last live grant ended; zero while it has one
	ID        string    // 32 lowercase hex characters
	Account   string
	Epoch     string   // the accounts epoch it was made under
	ProofHash [32]byte // SHA-256 over the purpose, the id and the proof; never the proof
}

// Subscription is one delivery grant: a browser's push subscription under one
// installation. Its address and keys stay sealed until Open.
type Subscription struct {
	RenewedAt    time.Time
	CreatedAt    time.Time
	LastOKAt     time.Time // the last accepted send; zero for none
	LastPushAt   time.Time // the last send attempt; zero for none
	ExpiresAt    time.Time // the browser's expirationTime; zero for none
	ID           string    // 16 random bytes, base64url
	Account      string
	Epoch        string // the accounts epoch it was made under
	Installation string // its installation's id
	PushHost     string
	Origin       string // the matched authority-list entry
	Lang         string
	Binding      string // 16 random bytes, base64url, new at each create
	RenewedBy    string // the access session that last renewed the grant
	Device       string // that session's browser and OS, for the /account list
	KeyID        string // the VAPID key it was made under
	sealed       sealedKeys
	CreatedSeq   uint64 // the security-log head read in its create's save; an entry after it counts as later
	EndSeq       uint64 // the entry that ended the grant; 0 while live
	Private      bool   // the person hides names
}

// ServerKey is the VAPID key pair.
type ServerKey struct {
	CreatedAt time.Time
	Private   string // sealed
	KeyID     string
	Epoch     string // the accounts epoch it was made under
	Public    []byte // the 65-byte uncompressed P-256 point
}

// Cursor is the reader's position in the security log: the highest Seq
// handled and the accounts epoch it was read under.
type Cursor struct {
	Epoch string
	Seq   uint64
}
