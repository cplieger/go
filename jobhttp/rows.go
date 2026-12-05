package jobhttp

import (
	"context"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// The job rows' names; start rows name RowList as their Result.
const (
	RowList    = "jobs.list"
	RowGet     = "jobs.get"
	RowHistory = "jobs.history"
	RowCancel  = "jobs.cancel"
	RowWake    = "jobs.wake"
	RowDismiss = "jobs.dismiss"
)

// The feed kinds the reads serve: the record store's jobs, and the live
// counts an app bumps from Observer.Moved.
const (
	ChangeJobs      = "jobs"
	ChangeJobCounts = "job_counts"
)

// Endpoints answers the job rows for a table: jobs.list, jobs.get and
// jobs.history take read, jobs.cancel, jobs.wake and jobs.dismiss take
// write. jobs.wake is Keyed, so the table needs WithHold and an
// IdempotencyStore for it.
func Endpoints(read, write httpwire.Access) []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: RowList, Method: http.MethodGet, Path: "/jobs", Access: read,
			Summary:     "List the live jobs",
			Description: "Answers the queued and running jobs and the recently ended ones, with each live job's queue position and progress.",
			Query:       reflect.TypeFor[ListQuery](), Response: reflect.TypeFor[JobList](),
			Changes: []string{ChangeJobs, ChangeJobCounts},
		},
		{
			Name: RowGet, Method: http.MethodGet, Path: "/jobs/{id}", Access: read,
			Summary:     "Read one job",
			Description: "Answers one job with its batch lines, the times it reached each phase and its end's facts.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Detail](),
			Codes:   []httpserver.ErrorCode{codeUnknownJob},
			Changes: []string{ChangeJobs, ChangeJobCounts},
		},
		{
			Name: RowHistory, Method: http.MethodGet, Path: "/jobs/history", Access: read, List: true,
			Summary:     "Page through the ended jobs",
			Description: "Answers the ended jobs newest first, one page at a time, with their phase times and facts.",
			Query:       reflect.TypeFor[HistoryQuery](), Response: reflect.TypeFor[httpwire.List[Ended]](),
			Changes: []string{ChangeJobs},
		},
		{
			Name: RowCancel, Method: http.MethodPost, Path: "/jobs/{id}/cancel", Access: write,
			Summary:     "Cancel a job",
			Description: "Ends a queued job without running it, or stops a running one at the phase it reached; stopping is true while the job has still to return.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Stopping](),
			Codes: []httpserver.ErrorCode{codeUnknownJob, codeNotCancellable, codeCommitting},
		},
		{
			Name: RowWake, Method: http.MethodPost, Path: "/jobs/{id}/wake", Access: write,
			Summary:     "Wake a yielded job",
			Description: "Brings a yielded job's return to its slot forward to now and answers the job; a job that is not yielded is left as it is.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Job](),
			Keyed: true, Result: RowGet,
			Codes: []httpserver.ErrorCode{codeUnknownJob, codeNotYielded},
		},
		{
			Name: RowDismiss, Method: http.MethodPost, Path: "/jobs/{id}/lines/{n}/dismiss", Access: write,
			Summary:     "Dismiss a batch line",
			Description: "Moves a batch line from review to skipped, keeping its reason; a line not in review is left as it is.",
			Params:      reflect.TypeFor[LineParams](),
			Codes:       []httpserver.ErrorCode{codeUnknownJob, codeUnknownLine},
		},
	}
}

// Bindings answers the handlers of the rows Endpoints declares, bound by
// their names, over e and r, the Records e was configured with.
func Bindings[P any](e *scheduler.Executor[P], r scheduler.Records) []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind(RowList, func(ctx context.Context, c httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None]) (JobList, error) {
			recs, err := r.Live(ctx, time.Now())
			if err != nil {
				return JobList{}, storeRefusal(err)
			}
			live := e.Live()
			out := JobList{Jobs: []Job{}}
			for i := range recs {
				rec := &recs[i]
				if !listed(ctx, rec, c.Query) {
					continue
				}
				out.Jobs = append(out.Jobs, jobOf(rec, live))
			}
			return out, nil
		}),
		httpwire.Bind(RowGet, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Detail, error) {
			rec, ok, err := r.Get(ctx, scheduler.ID(c.Params.ID))
			switch {
			case err != nil:
				return Detail{}, storeRefusal(err)
			case !ok:
				return Detail{}, refusal(scheduler.ErrUnknownJob)
			}
			return detailOf(&rec, e.Live()), nil
		}),
		httpwire.Bind(RowHistory, func(ctx context.Context, c httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[Ended], error) {
			return history(ctx, r, &c)
		}),
		httpwire.Bind(RowCancel, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Stopping, error) {
			id := scheduler.ID(c.Params.ID)
			stopping, err := e.Cancel(ctx, id)
			if err != nil {
				return Stopping{}, refusal(err)
			}
			return Stopping{Stopping: stopping}, nil
		}),
		httpwire.Bind(RowWake, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Job, error) {
			return wake(ctx, e, r, scheduler.ID(c.Params.ID))
		}),
		httpwire.Bind(RowDismiss, func(ctx context.Context, c httpwire.Call[LineParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			if err := r.Dismiss(ctx, scheduler.ID(c.Params.ID), int(c.Params.N)); err != nil {
				return httpwire.None{}, storeRefusal(err)
			}
			return httpwire.None{}, nil
		}),
	}
}

// wake answers jobs.wake: the woken job from its record, job_not_yielded
// for a recorded job Wake refused, and job_unknown for an id no record holds.
// It reads the record before it wakes, so a refusal leaves the job as it was.
func wake[P any](ctx context.Context, e *scheduler.Executor[P], r scheduler.Records, id scheduler.ID) (Job, error) {
	rec, ok, err := r.Get(ctx, id)
	switch {
	case err != nil:
		return Job{}, storeRefusal(err)
	case !ok:
		return Job{}, refusal(scheduler.ErrUnknownJob)
	case !e.Wake(id):
		return Job{}, &httpwire.Error{Code: codeNotYielded, Message: "the job is not yielded"}
	}
	return jobOf(&rec, e.Live()), nil
}

// listed reports whether rec passes jobs.list's filters; a key filter
// matches only the request's own credential's keys.
func listed(ctx context.Context, rec *scheduler.Record, q ListQuery) bool {
	if q.Kind != "" && string(rec.Kind) != string(q.Kind) {
		return false
	}
	if q.IdempotencyKey == "" {
		return true
	}
	return rec.Key != nil && rec.Key.Key == string(q.IdempotencyKey) && rec.Key.Credential == httpwire.CredentialOf(ctx)
}

// history answers one jobs.history page. The store's cursor is the sealed
// position, so httpwire binds it to the row, the query and the owner, and
// the store still checks its own kind and direction.
func history(ctx context.Context, r scheduler.Records, c *httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[Ended], error) {
	l, err := r.History(ctx, scheduler.Kind(c.Query.Kind), scheduler.Page{Cursor: string(c.Position), Limit: c.Limit, Backward: c.Backward})
	if err != nil {
		return httpwire.List[Ended]{}, storeRefusal(err)
	}
	out := httpwire.List[Ended]{Items: make([]Ended, 0, len(l.Items)), Offset: l.Offset, Total: l.Total}
	for i := range l.Items {
		out.Items = append(out.Items, endedOf(&l.Items[i]))
	}
	if l.NextCursor != "" {
		if out.NextCursor, err = c.SealNext([]byte(l.NextCursor)); err != nil {
			return httpwire.List[Ended]{}, err
		}
	}
	if l.PrevCursor != "" {
		if out.PrevCursor, err = c.SealPrev([]byte(l.PrevCursor)); err != nil {
			return httpwire.List[Ended]{}, err
		}
	}
	return out, nil
}
