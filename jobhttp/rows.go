package jobhttp

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/errcode"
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
// jobs.history take read, jobs.cancel, jobs.dismiss and jobs.wake take
// write. yields reports whether a kind the app binds calls Run.Yield: only
// then is jobs.wake among the rows, since with no yielding kind it could
// only answer job_not_yielded. Bindings must be given the same yields.
func Endpoints(read, write httpwire.Access, yields bool) []httpwire.Endpoint {
	eps := []httpwire.Endpoint{
		{
			Name: RowList, Method: http.MethodGet, Path: "/jobs", Access: read, List: true,
			Summary:     "List the live jobs",
			Description: "Answers the queued and running jobs and the recently ended ones, oldest queued first, one page at a time, with each live job's queue position and progress. With no kind named it answers every kind the caller may read; kind, repeated, names a set of kinds, whose order and repeats change nothing, and a set naming a kind the caller may not read is refused whole with auth_forbidden. A page read after the jobs moved can repeat or skip a job; the change feed's jobs kind says when to read again.",
			Query:       reflect.TypeFor[ListQuery](), Response: reflect.TypeFor[httpwire.List[Job]](),
			Codes:   []errcode.Code{codeForbidden, codeStoreDown},
			Changes: []string{ChangeJobs, ChangeJobCounts},
		},
		{
			Name: RowGet, Method: http.MethodGet, Path: "/jobs/{id}", Access: read,
			Summary:     "Read one job",
			Description: "Answers one job with its batch lines, the times it reached each phase and its end's facts.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Detail](),
			Codes:   []errcode.Code{codeUnknownJob, codeStoreDown},
			Changes: []string{ChangeJobs, ChangeJobCounts},
		},
		{
			Name: RowHistory, Method: http.MethodGet, Path: "/jobs/ended/history", Access: read, List: true,
			Summary:     "Page through the ended jobs",
			Description: "Answers the ended jobs newest first, one page at a time, with their phase times and facts. A caller who may read only some kinds' jobs names kinds, else is refused with bad_query; kind, repeated, names a set of kinds, whose order and repeats change nothing, with one cursor and an exact total over the set, and a set naming a kind the caller may not read is refused whole with auth_forbidden.",
			Query:       reflect.TypeFor[HistoryQuery](), Response: reflect.TypeFor[httpwire.List[Ended]](),
			Codes:   []errcode.Code{"bad_query", codeForbidden, codeCursorStale, codeStoreDown},
			Changes: []string{ChangeJobs},
		},
		{
			Name: RowCancel, Method: http.MethodPost, Path: "/jobs/{id}/cancel", Access: write,
			Summary:     "Cancel a job",
			Description: "Ends a queued job without running it, or stops a running one at the phase it reached; stopping is true while the job has still to return. Only the job's starter or an admin may cancel it, and a scheduled job or a proposing kind's job only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Stopping](),
			Codes: []errcode.Code{codeUnknownJob, codeNotOwned, codeNotCancellable, codeCommitting, codeStoreDown},
		},
		{
			Name: RowDismiss, Method: http.MethodPost, Path: "/jobs/{id}/lines/{n}/dismiss", Access: write,
			Summary:     "Dismiss a batch line",
			Description: "Moves a batch line from review to skipped, keeping its reason; a line not in review is left as it is. Only the job's starter or an admin may dismiss its lines, and a scheduled job's only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[LineParams](),
			Codes:       []errcode.Code{codeUnknownJob, codeNotOwned, codeUnknownLine, codeStoreDown},
		},
	}
	if yields {
		eps = append(eps, httpwire.Endpoint{
			Name: RowWake, Method: http.MethodPost, Path: "/jobs/{id}/wake", Access: write,
			Summary:     "Wake a yielded job",
			Description: "Brings a yielded job's return to its slot forward to now and answers the job; a job that is not yielded is left as it is. Only the job's starter or an admin may wake it, and a scheduled job only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Job](),
			Codes: []errcode.Code{codeUnknownJob, codeNotOwned, codeNotYielded, codeStoreDown},
		})
	}
	return eps
}

// Bindings answers the handlers of the rows Endpoints declares over e and
// its Records, which e must be configured with. read reports whether the
// caller may read jobs of kind, and of every kind for ""; a job of a kind it
// refuses is absent from every row, its id answers job_unknown and a read
// naming the kind answers auth_forbidden. admin,
// whether the caller may act on any job, is asked only of a caller the
// job's Owner does not let act, once per row call; its false is
// job_not_owned, so the app records it there. yields is Endpoints': only
// with it is jobs.wake bound.
// It refuses a nil admin or read.
func Bindings[P any](e *scheduler.Executor[P], admin func(ctx context.Context) bool, read func(ctx context.Context, kind string) bool, yields bool) ([]httpwire.Binding, error) {
	if e == nil || admin == nil || read == nil {
		return nil, errors.New("jobhttp: Bindings needs an executor, an admin predicate and a read check")
	}
	r := e.Records()
	rows := []httpwire.Binding{
		httpwire.Bind(RowList, func(ctx context.Context, c httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None]) (httpwire.List[Job], error) {
			return list(ctx, e, read, &c)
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
		httpwire.Bind(RowDismiss, func(ctx context.Context, c httpwire.Call[LineParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, dismiss(ctx, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID), int(c.Params.N))
		}),
	}
	if yields {
		rows = append(rows, httpwire.Bind(RowWake, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Job, error) {
			return wake(ctx, e, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID))
		}))
	}
	return rows, nil
}

// list answers one jobs.list page of the live jobs read lets the caller
// see, errKindHidden for a named set holding a kind read refuses.
func list[P any](ctx context.Context, e *scheduler.Executor[P], read func(context.Context, string) bool, c *httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None]) (httpwire.List[Job], error) {
	readable := readableKinds(ctx, read)
	kinds, err := namedKinds(c.Query.Kind, readable)
	if err != nil {
		return httpwire.List[Job]{}, err
	}
	keep := readable
	if kinds != nil {
		keep = func(k scheduler.Kind) bool { _, ok := slices.BinarySearch(kinds, k); return ok }
	}
	recs, err := e.Records().Live(ctx, time.Now())
	if err != nil {
		return httpwire.List[Job]{}, storeRefusal(err)
	}
	kept := recs[:0]
	for i := range recs {
		if keep(recs[i].Kind) {
			kept = append(kept, recs[i])
		}
	}
	return livePage(c, kept, e.Live())
}

// livePage answers the page of recs c asks for. Records.Live answers the
// whole live view, bounded by the store's newest ends and the queue, so
// the page is cut from it in memory and its cursors seal an offset into it,
// in QueuedAt then id order so two reads agree while no job moves.
func livePage(c *httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None], recs []scheduler.Record, live map[scheduler.ID]scheduler.LiveJob) (httpwire.List[Job], error) {
	slices.SortFunc(recs, func(a, b scheduler.Record) int {
		return cmp.Or(a.QueuedAt.Compare(b.QueuedAt), cmp.Compare(a.ID, b.ID))
	})
	at := 0
	if c.Position != nil {
		n, err := strconv.Atoi(string(c.Position))
		if err != nil || n < 0 {
			return httpwire.List[Job]{}, errUnnamed
		}
		at = min(n, len(recs))
	}
	start, end := at, min(at+c.Limit, len(recs))
	if c.Backward {
		start, end = max(at-c.Limit, 0), at
	}
	out := httpwire.List[Job]{Items: make([]Job, 0, end-start), Offset: int64(start), Total: int64(len(recs))}
	for i := start; i < end; i++ {
		out.Items = append(out.Items, jobOf(&recs[i], live))
	}
	var err error
	if end < len(recs) {
		if out.NextCursor, err = c.SealNext([]byte(strconv.Itoa(end))); err != nil {
			return httpwire.List[Job]{}, err
		}
	}
	if start > 0 {
		if out.PrevCursor, err = c.SealPrev([]byte(strconv.Itoa(start))); err != nil {
			return httpwire.List[Job]{}, err
		}
	}
	return out, nil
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

// namedKinds answers set's kinds sorted, each once, nil for an empty set,
// or errKindHidden when readable refuses one: a set is never cut down to
// its readable kinds, since an emptied set reads every kind.
func namedKinds(set KindSet, readable func(scheduler.Kind) bool) ([]scheduler.Kind, error) {
	if len(set) == 0 {
		return nil, nil
	}
	kinds := make([]scheduler.Kind, 0, len(set))
	for _, k := range set {
		kinds = append(kinds, scheduler.Kind(k))
	}
	slices.Sort(kinds)
	kinds = slices.Compact(kinds)
	for _, k := range kinds {
		if !readable(k) {
			return nil, errKindHidden
		}
	}
	return kinds, nil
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
	case (rec.Owner == "" || rec.Owner != httpwire.PrincipalOf(ctx).Credential() || adminOnly != nil && adminOnly(&rec)) && !g.admin(ctx):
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

// errKindHidden answers a jobs.list or jobs.history query naming a kind
// the caller may not read.
var errKindHidden = &httpwire.Error{Code: codeForbidden, Message: "the caller may not read a kind the query names"}

// history answers one jobs.history page, errKindHidden for a named set
// holding a kind read refuses. A page of every kind asks read of "": the store counts every
// kind's records, so a caller who may not read them all is answered
// bad_query and names kinds. The store's cursor is the sealed position, so
// httpwire binds it to the row, the query and the owner; a position the store
// no longer holds answers job_cursor_stale.
func history(ctx context.Context, r scheduler.Records, read func(context.Context, string) bool, c *httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[Ended], error) {
	readable := readableKinds(ctx, read)
	kinds, err := namedKinds(c.Query.Kind, readable)
	switch {
	case err != nil:
		return httpwire.List[Ended]{}, err
	case kinds == nil && !readable(""):
		return httpwire.List[Ended]{}, &httpwire.Error{
			Code: "bad_query", Message: "the caller may read only some kinds' jobs",
			Fields: []errcode.Field{{Path: "kind", Code: errcode.FieldRequired}},
		}
	}
	l, err := r.History(ctx, kinds, scheduler.Page{Cursor: string(c.Position), Limit: c.Limit, Backward: c.Backward})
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
