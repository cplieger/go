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

// The job rows' names.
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
			Description: "Answers the ended jobs newest first, one page at a time, with their phase times and facts. A caller who may read only some kinds' jobs names a kind, else is refused with bad_query.",
			Query:       reflect.TypeFor[HistoryQuery](), Response: reflect.TypeFor[httpwire.List[Ended]](),
			Changes: []string{ChangeJobs},
		},
		{
			Name: RowCancel, Method: http.MethodPost, Path: "/jobs/{id}/cancel", Access: write,
			Summary:     "Cancel a job",
			Description: "Ends a queued job without running it, or stops a running one at the phase it reached; stopping is true while the job has still to return. Only the job's starter or an admin may cancel it, and a scheduled job or a proposing kind's job only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Stopping](),
			Codes: []httpserver.ErrorCode{codeUnknownJob, codeNotOwned, codeNotCancellable, codeCommitting},
		},
		{
			Name: RowWake, Method: http.MethodPost, Path: "/jobs/{id}/wake", Access: write,
			Summary:     "Wake a yielded job",
			Description: "Brings a yielded job's return to its slot forward to now and answers the job; a job that is not yielded is left as it is. Only the job's starter or an admin may wake it, and a scheduled job only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Job](),
			Keyed: true,
			Codes: []httpserver.ErrorCode{codeUnknownJob, codeNotOwned, codeNotYielded},
		},
		{
			Name: RowDismiss, Method: http.MethodPost, Path: "/jobs/{id}/lines/{n}/dismiss", Access: write,
			Summary:     "Dismiss a batch line",
			Description: "Moves a batch line from review to skipped, keeping its reason; a line not in review is left as it is. Only the job's starter or an admin may dismiss its lines, and a scheduled job's only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[LineParams](),
			Codes:       []httpserver.ErrorCode{codeUnknownJob, codeNotOwned, codeUnknownLine},
		},
	}
}

// Bindings answers the handlers of the rows Endpoints declares, bound by
// their names, over e and its Records, which e must be configured with.
// read reports whether the request's caller may read jobs of kind, and of
// every kind for ""; every row asks it before it counts or answers a job,
// and a job of a kind it refuses is absent: the reads leave it out of their
// items and totals, and jobs.get and the write rows answer job_unknown, as
// for an id no record holds.
// admin reports whether the request's caller may act on any job;
// jobs.cancel, jobs.wake and jobs.dismiss let every other caller act only on
// a job whose Owner is its credential, and jobs.cancel lets only an admin
// cancel a proposing kind's job. They call admin only for a caller the job's
// Owner does not let act, once per request, and its false is the
// job_not_owned refusal, so admin is where the app records each refused
// authorization.
// It refuses a nil admin or read.
func Bindings[P any](e *scheduler.Executor[P], admin func(ctx context.Context) bool, read func(ctx context.Context, kind string) bool) ([]httpwire.Binding, error) {
	if e == nil || admin == nil || read == nil {
		return nil, errors.New("jobhttp: Bindings needs an executor, an admin predicate and a read check")
	}
	r := e.Records()
	return []httpwire.Binding{
		httpwire.Bind(RowList, func(ctx context.Context, c httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None]) (JobList, error) {
			recs, err := r.Live(ctx, time.Now())
			if err != nil {
				return JobList{}, storeRefusal(err)
			}
			live := e.Live()
			readable := readableKinds(ctx, read)
			out := JobList{Jobs: []Job{}}
			for i := range recs {
				rec := &recs[i]
				if c.Query.Kind != "" && string(rec.Kind) != string(c.Query.Kind) || !readable(rec.Kind) {
					continue
				}
				out.Jobs = append(out.Jobs, jobOf(rec, live))
			}
			return out, nil
		}),
		httpwire.Bind(RowGet, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Detail, error) {
			rec, err := find(ctx, r, read, scheduler.ID(c.Params.ID))
			if err != nil {
				return Detail{}, err
			}
			return detailOf(&rec, e.Live()), nil
		}),
		httpwire.Bind(RowHistory, func(ctx context.Context, c httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[Ended], error) {
			return history(ctx, r, read, &c)
		}),
		httpwire.Bind(RowCancel, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Stopping, error) {
			return cancel(ctx, e, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID))
		}),
		httpwire.Bind(RowWake, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Job, error) {
			return wake(ctx, e, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID))
		}),
		httpwire.Bind(RowDismiss, func(ctx context.Context, c httpwire.Call[LineParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, dismiss(ctx, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID), int(c.Params.N))
		}),
	}, nil
}

// find answers id's record when the request's caller may read its kind,
// else job_unknown, as for an id no record holds, so the answer never tells
// a hidden job exists.
func find(ctx context.Context, r scheduler.Records, read func(context.Context, string) bool, id scheduler.ID) (scheduler.Record, error) {
	rec, ok, err := r.Get(ctx, id)
	switch {
	case err != nil:
		return scheduler.Record{}, storeRefusal(err)
	case !ok || !read(ctx, string(rec.Kind)):
		return scheduler.Record{}, refusal(scheduler.ErrUnknownJob)
	}
	return rec, nil
}

// readableKinds answers read for each kind, asking it once per kind within
// the request, so an app that records each refused read records it once.
func readableKinds(ctx context.Context, read func(context.Context, string) bool) func(scheduler.Kind) bool {
	asked := map[scheduler.Kind]bool{}
	return func(k scheduler.Kind) bool {
		ok, seen := asked[k]
		if !seen {
			ok = read(ctx, string(k))
			asked[k] = ok
		}
		return ok
	}
}

// guard is the write rows' authorization: the records, the admin predicate
// and the read check Bindings was given.
type guard struct {
	r     scheduler.Records
	admin func(context.Context) bool
	read  func(context.Context, string) bool
}

// owned answers id's record when the request's caller may act on the job:
// find's for a job of a kind it may read, then an admin on any job, every
// other caller only on one whose Owner is its credential and that
// adminOnly, when given, does not mark as an admin's, so a job with no
// person owner is an admin's alone.
func (g *guard) owned(ctx context.Context, id scheduler.ID, adminOnly func(*scheduler.Record) bool) (scheduler.Record, error) {
	rec, err := find(ctx, g.r, g.read, id)
	switch {
	case err != nil:
		return scheduler.Record{}, err
	case (rec.Owner == "" || rec.Owner != httpwire.CredentialOf(ctx) || adminOnly != nil && adminOnly(&rec)) && !g.admin(ctx):
		return scheduler.Record{}, &httpwire.Error{Code: codeNotOwned, Message: "the caller may not act on this job"}
	}
	return rec, nil
}

// cancel answers jobs.cancel for a caller owned lets act on the job, an
// admin alone for a proposing kind's job, which holds its starter's proposal.
func cancel[P any](ctx context.Context, e *scheduler.Executor[P], g *guard, id scheduler.ID) (Stopping, error) {
	proposing := func(rec *scheduler.Record) bool {
		spec, ok := e.Kind(rec.Kind)
		return ok && spec.Proposes
	}
	if _, err := g.owned(ctx, id, proposing); err != nil {
		return Stopping{}, err
	}
	stopping, err := e.Cancel(ctx, id)
	if err != nil {
		return Stopping{}, refusal(err)
	}
	return Stopping{Stopping: stopping}, nil
}

// wake answers jobs.wake for a caller owned lets act on the job: the woken
// job from its record, or job_not_yielded for a job Wake refused. It reads
// the record before it wakes, so a refusal leaves the job as it was.
func wake[P any](ctx context.Context, e *scheduler.Executor[P], g *guard, id scheduler.ID) (Job, error) {
	rec, err := g.owned(ctx, id, nil)
	if err != nil {
		return Job{}, err
	}
	if !e.Wake(id) {
		return Job{}, &httpwire.Error{Code: codeNotYielded, Message: "the job is not yielded"}
	}
	return jobOf(&rec, e.Live()), nil
}

// dismiss answers jobs.dismiss for a caller owned lets act on the job.
func dismiss(ctx context.Context, g *guard, id scheduler.ID, n int) error {
	if _, err := g.owned(ctx, id, nil); err != nil {
		return err
	}
	if err := g.r.Dismiss(ctx, id, n); err != nil {
		return storeRefusal(err)
	}
	return nil
}

// history answers one jobs.history page, an empty one for a kind read
// refuses. A page of every kind asks read of "": the store counts every
// kind's records, so a caller who may not read them all is answered
// bad_query and names a kind. The store's cursor is the sealed position, so
// httpwire binds it to the row, the query and the owner, and the store still
// checks its own kind and direction.
func history(ctx context.Context, r scheduler.Records, read func(context.Context, string) bool, c *httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[Ended], error) {
	switch {
	case c.Query.Kind == "" && !read(ctx, ""):
		return httpwire.List[Ended]{}, &httpwire.Error{
			Code: "bad_query", Message: "the caller may read only some kinds' jobs",
			Fields: []httpwire.FieldError{{Path: "kind", Code: "required", Message: "name a kind the caller may read"}},
		}
	case c.Query.Kind != "" && !read(ctx, string(c.Query.Kind)):
		return httpwire.List[Ended]{Items: []Ended{}}, nil
	}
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
