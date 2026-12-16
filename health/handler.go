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
// snapshot of this package's signals: each Status's verdict once, so a Status
// and its Fresh answer from the same verdict, and one clock reading for every
// Fresh and Loop lease. With no checks it answers 200. Register it as
// "GET /healthz": an http.ServeMux then also answers HEAD, and 405 to every
// other method.
func CheckHandler(checks ...Check) http.Handler {
	checks = slices.Clone(checks)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r := &reading{at: now()}
		var reasons []string
		for _, c := range checks {
			if !healthyIn(c.Signal, r) {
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

// reading is one response's snapshot: the clock read once, and each Status's
// verdict read the first time a check asks for it and kept for the rest.
type reading struct {
	at       time.Time
	verdicts []readVerdict
}

type readVerdict struct {
	s *Status
	v *verdict
}

// verdict is s's verdict in r, loaded on first use.
func (r *reading) verdict(s *Status) *verdict {
	for _, rv := range r.verdicts {
		if rv.s == s {
			return rv.v
		}
	}
	v := s.verdict.Load()
	r.verdicts = append(r.verdicts, readVerdict{s: s, v: v})
	return v
}

// snapshotSignal is a Signal of this package, which a response reads from
// its reading.
type snapshotSignal interface {
	healthyIn(r *reading) bool
}

var (
	_ snapshotSignal = (*Status)(nil)
	_ snapshotSignal = fresh{}
	_ snapshotSignal = (*Loop)(nil)
)

// healthyIn reads sig in r: a nil Signal is unhealthy, one of this package's
// reads the snapshot, and any other its own Healthy.
func healthyIn(sig Signal, r *reading) bool {
	switch s := sig.(type) {
	case nil:
		return false
	case snapshotSignal:
		return s.healthyIn(r)
	}
	return sig.Healthy()
}
