package jobhttp

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// StartWindow is every start row's idempotency window, the record's key's:
// BindStart refuses a kind kept for less, so a resend inside it finds the
// job it started. A start row sets no MaxKept: its keys live and die with
// their records, which the executor's queue and the kind's Kept bound.
const StartWindow = 24 * time.Hour

// Start answers an app's start row: a Keyed POST answering 202 with the
// started Job and its window StartWindow. A resend with the same key is
// the result lookup: it answers the job the first one started. body is the
// row's Request type, nil for none.
func Start(name, path string, access httpwire.Access, body reflect.Type) httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: name, Method: http.MethodPost, Path: path, Access: access,
		Summary:     "Start a job",
		Description: "Queues the job the request asks for and answers it; a resend with the same Idempotency-Key answers the job the first one started. A start whose scope already has a queued or running job is refused with job_running; jobs.list?kind= answers that job. A start inside the kind's window after its scope's job ended, or of a proposing kind's scope whose ended job still holds the owner's proposal, is refused with job_recent and a Retry-After, which for a held proposal outside the kind's window may be a one-second fallback until the scheduler says when the hold ends.",
		Request:     body, Response: reflect.TypeFor[Job](),
		Status: http.StatusAccepted, Keyed: true, Window: StartWindow,
		Codes: []httpserver.ErrorCode{codeQueueFull, codeCapacity, codeRecent, codeRunning},
	}
}

// StartFunc builds the job a start request asks for from its body; the
// binding sets its Kind, Trigger, Owner and Key. An error answers
// internal_error, and its text is neither logged nor answered. A job whose
// scope is outside the scheduler's grammar, or whose items are more than
// the kind's MaxItems, answers bad_body: its body asked for it.
type StartFunc[P, B any] func(ctx context.Context, body B) (scheduler.Job[P], error)

// BindStart binds the start row name to e for kind, which e must be
// configured with, answering the started job from e's Records. The job's
// Owner is the request's credential, and its Key the request's idempotency
// slot, which the record holds so Keys answers a resend from it after a
// restart. It refuses a kind e does not run, and one whose Kept is under
// StartWindow, whose store could drop the key's record inside its window.
func BindStart[P, B any](e *scheduler.Executor[P], name string, kind scheduler.Kind, trigger scheduler.Trigger, f StartFunc[P, B]) (httpwire.Binding, error) {
	if e == nil || f == nil {
		return httpwire.Binding{}, errors.New("jobhttp: BindStart needs an executor and a StartFunc")
	}
	spec, ok := e.Kind(kind)
	switch {
	case !ok:
		return httpwire.Binding{}, errors.New("jobhttp: BindStart needs a kind the executor was configured with")
	case spec.Kept < StartWindow:
		return httpwire.Binding{}, errors.New("jobhttp: BindStart needs a kind whose Kept is at least StartWindow")
	}
	// A Kept of StartWindow or more is a kept kind, which NewExecutor
	// refuses without Records, so r is never nil here.
	r := e.Records()
	return httpwire.Bind(name, func(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, B, httpwire.None]) (Job, error) {
		j, err := f(ctx, c.Body)
		if err != nil {
			return Job{}, refusal(err)
		}
		j.Kind, j.Trigger, j.Owner = kind, trigger, httpwire.CredentialOf(ctx)
		j.Key = nil
		if k, fp, ok := httpwire.Idempotency(ctx); ok {
			j.Key = &scheduler.Key{Credential: k.Credential, Row: k.Row, Key: k.Key, Fingerprint: fp, Window: StartWindow}
		}
		s, err := e.Start(ctx, j)
		if err != nil {
			return Job{}, startRefusal(err)
		}
		// Joined is the scheduler's join of another job, which a start
		// refuses, or its replay of the record this request's own key wrote,
		// which answers that job: only the replayed record holds the key.
		rec, ok, err := r.Get(ctx, s.Job)
		switch {
		case err != nil:
			return Job{}, storeRefusal(err)
		case s.Joined && (!ok || !sameSlot(rec.Key, j.Key)):
			return Job{}, joinRefusal(&rec, spec.Fresh)
		case !ok:
			return Job{}, unavailable()
		}
		return jobOf(&rec, e.Live()), nil
	}), nil
}

// joinRefusal answers a start the scheduler joined to rec's job: job_running
// for a queued or running job, job_recent for an ended one, which a proposing
// kind's job is joined as while it holds its owner's proposal. The scheduler
// does not say when that join stops, so Retry-After is the end of fresh's
// window while it is open, else the shortest one.
func joinRefusal(rec *scheduler.Record, fresh func(scope string) time.Duration) error {
	if rec.State != scheduler.StateEnded {
		return running()
	}
	var until time.Time
	if fresh != nil {
		until = rec.EndedAt.Add(fresh(rec.Scope))
	}
	return refusal(&scheduler.RecentError{Until: until})
}

func sameSlot(a, b *scheduler.Key) bool {
	return a != nil && b != nil && a.Credential == b.Credential && a.Row == b.Row && a.Key == b.Key
}
