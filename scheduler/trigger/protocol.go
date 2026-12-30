package trigger

// A connection carries one request and its lifecycle: the client sends a single
// JSON-encoded payload line, then reads Event lines until the final done. A
// field added to a payload later must stay optional, or an older client's frame
// stops decoding.

// Event is one status line the daemon streams back. The client receives
// EventQueued on acceptance, EventStarted when the executor picks the request
// up (the gap between the two is queue wait behind an in-flight run), and
// exactly one EventDone as the final line.
type Event struct {
	// Kind is the event discriminator: EventQueued, EventStarted, EventDone.
	Kind EventKind `json:"event"`
	// Reason explains a not-OK outcome that isn't a plain job failure (queue
	// full, cancelled by shutdown), or annotates an OK outcome that carries a
	// caveat (an app-defined skip tolerance).
	Reason string `json:"reason,omitempty"`
	// Refusal names why the daemon took no job, with EventDone; Reason then says it
	// in words. It is empty for a run that was accepted, however it ended.
	Refusal Refusal `json:"refusal,omitempty"`
	// DurationMs is the elapsed execution time on EventDone. Zero when the
	// request was rejected or cancelled before running.
	DurationMs int64 `json:"duration_ms,omitempty"`
	// OK is meaningful only on EventDone: the run's outcome (never omitted,
	// so a failed run is explicit on the wire).
	OK bool `json:"ok"`
}

// Refusal names why a request made no job, one of the constants below. The set
// only grows.
type Refusal string

// The refusals.
const (
	// RefusalQueueFull means that the queue holds as many runs as it may.
	RefusalQueueFull Refusal = "queue_full"
	// RefusalShuttingDown means that the daemon is stopping.
	RefusalShuttingDown Refusal = "shutting_down"
	// RefusalUndecodable means that the request could not be read.
	RefusalUndecodable Refusal = "undecodable_request"
)

// EventKind names one event on the wire, one of the constants below.
type EventKind string

// Event kinds, in wire order.
const (
	EventQueued  EventKind = "queued"
	EventStarted EventKind = "started"
	EventDone    EventKind = "done"
)
