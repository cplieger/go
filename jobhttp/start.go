package jobhttp

import (
	"context"
	"errors"
	"net/http"
	"reflect"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Start answers an app's start row: an unkeyed POST answering 202 with the
// started Job. body is the row's Request type, nil for none.
func Start(name, path string, access httpwire.Access, body reflect.Type) httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: name, Method: http.MethodPost, Path: path, Access: access,
		Summary:     "Start a job",
		Description: "Queues the job the request asks for and answers it. A start whose scope already has a queued or running job of its kind, or that a queued job of a kind covering it takes in, is refused with job_running; jobs.list answers that job under its own kind and scope, when the caller may read that kind. A start inside the kind's window after its scope's job ended, or of a proposing kind's scope whose ended job still holds the owner's proposal, is refused with job_recent and a Retry-After at the end of that wait. A start whose answer was lost reads the jobs it may read for its scope, of every kind; a job found there may be an older one, another kind's or another request's, so the start's outcome stays unknown unless the client can tell which request the job answered.",
		Request:     body, Response: reflect.TypeFor[Job](),
		Status: http.StatusAccepted,
		Codes:  []errcode.Code{codeQueueFull, codeCapacity, codeRecent, codeRunning, codeInvalid, codeStoreDown},
	}
}

// StartFunc builds the job a start request asks for from its body; the
// binding sets its Kind, Trigger and Owner and clears its Key, since the row
// is unkeyed. An error carrying a scheduler sentinel or error type answers
// its code where the row declares it, through the owner of the Adapter the
// row's table lists; any other error answers internal_error, its text
// neither logged nor answered. A job whose scope is outside the
// scheduler's grammar, or whose items are more than the kind's MaxItems,
// answers job_invalid: its body asked for it.
type StartFunc[P, B any] func(ctx context.Context, body B) (scheduler.Job[P], error)

// BindStart binds the start row name to e for kind, which e must be
// configured with. The job's Owner is the request's credential. It refuses a
// kind e does not run.
func BindStart[P, B any](e *scheduler.Executor[P], name string, kind scheduler.Kind, trigger scheduler.Trigger, f StartFunc[P, B]) (httpwire.Binding, error) {
	if e == nil || f == nil {
		return httpwire.Binding{}, errors.New("jobhttp: BindStart needs an executor and a StartFunc")
	}
	if _, ok := e.Kind(kind); !ok {
		return httpwire.Binding{}, errors.New("jobhttp: BindStart needs a kind the executor was configured with")
	}
	return httpwire.Bind(name, func(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, B, httpwire.None]) (Job, error) {
		j, err := f(ctx, c.Body)
		if err != nil {
			return Job{}, startFuncError{err}
		}
		// The row is unkeyed, so a Key f set would make the scheduler
		// replay another request's job.
		j.Kind, j.Trigger, j.Owner, j.Key = kind, trigger, httpwire.PrincipalOf(ctx).Credential(), nil
		s, err := e.Start(ctx, j)
		switch {
		case err != nil:
			return Job{}, schedulerRefusal(err)
		case s.Joined:
			return Job{}, joinRefusal(&s)
		}
		return jobOf(&s.Record, e.Live(), nil), nil
	}), nil
}

// joinRefusal answers a start the scheduler joined to another job: job_recent
// until JoinUntil, which the scheduler sets only for an ended job holding a
// proposing kind's proposal, and job_running for any other join, a live job
// that ended before its record was read included.
func joinRefusal(s *scheduler.Started) error {
	if s.JoinUntil.IsZero() {
		return running()
	}
	return &scheduler.RecentError{Until: s.JoinUntil}
}
