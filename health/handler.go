package health

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

// The health body's status values.
const (
	statusOK        = "ok"
	statusUnhealthy = "unhealthy"
)

// reasonUnhealthy is the reason an empty Check.Reason reads as.
const reasonUnhealthy = "the app reports itself unhealthy"

// Check is one condition a health endpoint reports.
type Check struct {
	// Signal decides the check. A nil Signal is unhealthy.
	Signal Signal
	// Reason is one plain sentence, written where the app wires the check,
	// that "reasons" lists while Signal reports unhealthy. Never build it from
	// error text: the endpoint answers without authentication. An empty Reason
	// reads as "the app reports itself unhealthy".
	Reason string
}

// body is the JSON a health endpoint writes.
type body struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
}

// CheckHandler returns a handler that answers 200 {"status":"ok"} while every
// check is healthy, and 503 {"status":"unhealthy","reasons":[...]} listing the
// Reason of each failing check in order. It sets Content-Type:
// application/json, Cache-Control: no-store and X-Content-Type-Options:
// nosniff, and reads each Signal on every request. One response reads one
// snapshot of this package's own signals, a *Status, the Signal Fresh returns
// and a *Loop: it loads each one's state once, then reads the clock once, so
// a Status and its Fresh answer from one verdict and every lease is measured
// at one time. Any other Signal, one that embeds a *Status included, is read
// through its Healthy. With no checks it answers 200. Register it as
// "GET /healthz": an http.ServeMux then also answers HEAD, and 405 to every
// other method.
func CheckHandler(checks ...Check) http.Handler {
	checks = slices.Clone(checks)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var r reading
		for _, c := range checks {
			r.load(c.Signal)
		}
		r.at = now()
		var reasons []string
		for _, c := range checks {
			if !r.healthy(c.Signal) {
				reasons = append(reasons, cmp.Or(c.Reason, reasonUnhealthy))
			}
		}
		b, code := body{Status: statusOK}, http.StatusOK
		if len(reasons) > 0 {
			b, code = body{Status: statusUnhealthy, Reasons: reasons}, http.StatusServiceUnavailable
		}
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(b)
	})
}

// reading is one response's snapshot: each Status's verdict and each Loop's
// last beat, loaded once, and the clock, read after them.
type reading struct {
	at       time.Time
	verdicts []readVerdict
	beats    []readBeat
}

type readVerdict struct {
	s *Status
	v *verdict
}

type readBeat struct {
	lp   *Loop
	last *time.Time
}

// load records the state sig reads, when sig is one of this package's own
// signals. The switch names the exact types, so a type that embeds one and
// overrides Healthy is read through its own Healthy.
func (r *reading) load(sig Signal) {
	switch s := sig.(type) {
	case *Status:
		r.verdict(s)
	case fresh:
		r.verdict(s.s)
	case *Loop:
		r.beat(s)
	}
}

// healthy reads sig from r: a nil Signal is unhealthy, one of this package's
// own reads the snapshot, and any other its own Healthy.
func (r *reading) healthy(sig Signal) bool {
	switch s := sig.(type) {
	case nil:
		return false
	case *Status:
		return s != nil && r.verdict(s).isHealthy()
	case fresh:
		return s.s == nil || r.verdict(s.s).freshAt(r.at, s.d)
	case *Loop:
		return s.heldAt(r.beat(s), r.at)
	}
	return sig.Healthy()
}

// verdict is s's verdict in r, loaded on first use; nil for a nil s.
func (r *reading) verdict(s *Status) *verdict {
	if s == nil {
		return nil
	}
	for _, rv := range r.verdicts {
		if rv.s == s {
			return rv.v
		}
	}
	v := s.verdict.Load()
	r.verdicts = append(r.verdicts, readVerdict{s: s, v: v})
	return v
}

// beat is lp's last beat in r, loaded on first use; nil for a nil lp.
func (r *reading) beat(lp *Loop) *time.Time {
	if lp == nil {
		return nil
	}
	for _, rb := range r.beats {
		if rb.lp == lp {
			return rb.last
		}
	}
	last := lp.last.Load()
	r.beats = append(r.beats, readBeat{lp: lp, last: last})
	return last
}
