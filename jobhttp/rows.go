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

// Access is the job rows' access: Read on jobs.list, jobs.get and
// jobs.history, Write on jobs.cancel, jobs.dismiss and jobs.wake.
type Access struct {
	Read, Write httpwire.Access
}

// Adapter answers the job rows as one httpwire adapter, with CodeSpecs as
// its codes, scheduler's sentinels and error types mapped to them as its
// owner, and no stream topic. canRead reports whether the caller may read a
// kind's jobs, and every kind's for "": a job it may not read is absent and
// its id answers job_unknown. admin is asked once per write, only of a
// caller the job's Owner does not let act; its false is job_not_owned. It
// refuses a nil e, admin or canRead, and an e with no record store, nil or
// a nil pointer, since every row reads it.
func Adapter[P any](e *scheduler.Executor[P], access Access, admin func(ctx context.Context) bool, canRead func(ctx context.Context, kind string) bool) (*httpwire.Adapter, error) { //nolint:gocritic // hugeParam: read once at construction, and a value keeps the caller's access unshared
	if e == nil || admin == nil || canRead == nil {
		return nil, errors.New("jobhttp: Adapter needs an executor, an admin predicate and a read check")
	}
	if r := reflect.ValueOf(e.Records()); !r.IsValid() || r.Kind() == reflect.Pointer && r.IsNil() {
		return nil, errors.New("jobhttp: Adapter needs an executor with a record store: every job row reads it")
	}
	return &httpwire.Adapter{
		Name:      adapterName,
		Endpoints: endpoints(access.Read, access.Write),
		Bindings:  bindings(e, admin, canRead),
		Specs:     CodeSpecs(),
		Owners:    []*httpwire.Owner{owner()},
		Areas:     []httpwire.Area{{Name: "jobs", Description: jobsArea}},
	}, nil
}

// adapterName is the adapter's name, which each of its rows carries.
const adapterName = "jobhttp"

// jobsArea describes the jobs area in the API reference.
const jobsArea = "The scheduler's jobs: the live ones, the ended ones in its history, and the lines of a batch job. " +
	"A caller sees only the jobs of the kinds it may read, and changes a job only when the job's owner lets it or it is an admin."

func endpoints(read, write httpwire.Access) []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: RowList, Method: http.MethodGet, Path: "/jobs", Access: read, Adapter: adapterName, List: true,
			Summary:     "List the live jobs",
			Description: "Answers the queued and running jobs and the recently ended ones, oldest queued first, one page at a time, with each live job's queue position and progress. With no kind named it answers every kind the caller may read; kind, repeated, names a set of kinds, whose order and repeats change nothing, and a set naming a kind the caller may not read is refused whole with auth_forbidden. A page read after the jobs moved can repeat or skip a job; the change feed's jobs kind says when to read again.",
			Query:       reflect.TypeFor[ListQuery](), Response: reflect.TypeFor[httpwire.List[Job]](),
			Codes:   []errcode.Code{codeForbidden, codeStoreDown},
			Changes: []string{ChangeJobs, ChangeJobCounts},
		},
		{
			Name: RowGet, Method: http.MethodGet, Path: "/jobs/{id}", Access: read, Adapter: adapterName,
			Summary:     "Read one job",
			Description: "Answers one job with its batch lines, the times it reached each phase and its end's facts.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Detail](),
			Codes:   []errcode.Code{codeUnknownJob, codeStoreDown},
			Changes: []string{ChangeJobs, ChangeJobCounts},
		},
		{
			Name: RowHistory, Method: http.MethodGet, Path: "/jobs/ended/history", Access: read, Adapter: adapterName, List: true,
			Summary:     "Page through the ended jobs",
			Description: "Answers the ended jobs newest first, one page at a time, with their phase times and facts. With no kind named it answers every kind the caller may read; kind, repeated, names a set of kinds, whose order and repeats change nothing, with one cursor and an exact total over the set, and a set naming a kind the caller may not read is refused whole with auth_forbidden.",
			Query:       reflect.TypeFor[HistoryQuery](), Response: reflect.TypeFor[httpwire.List[Ended]](),
			Codes:   []errcode.Code{codeForbidden, codeCursorStale, codeStoreDown},
			Changes: []string{ChangeJobs},
		},
		{
			Name: RowCancel, Method: http.MethodPost, Path: "/jobs/{id}/cancel", Access: write, Adapter: adapterName,
			Summary:     "Cancel a job",
			Description: "Ends a queued job without running it, or stops a running one at the phase it reached; stopping is true while the job has still to return. Only the job's starter or an admin may cancel it, and a scheduled job or a proposing kind's job only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Stopping](),
			Codes: []errcode.Code{codeUnknownJob, codeNotOwned, codeNotCancellable, codeCommitting, codeStoreDown},
		},
		{
			Name: RowDismiss, Method: http.MethodPost, Path: "/jobs/{id}/lines/{n}/dismiss", Access: write, Adapter: adapterName,
			Summary:     "Dismiss a batch line",
			Description: "Moves a batch line from review to skipped, keeping its reason; a line not in review is left as it is. Only the job's starter or an admin may dismiss its lines, and a scheduled job's only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[LineParams](),
			Codes:       []errcode.Code{codeUnknownJob, codeNotOwned, codeUnknownLine, codeStoreDown},
		},
		{
			Name: RowWake, Method: http.MethodPost, Path: "/jobs/{id}/wake", Access: write, Adapter: adapterName,
			Summary:     "Wake a yielded job",
			Description: "Brings a yielded job's return to its slot forward to now and answers the job; a job that is not yielded is left as it is. Only the job's starter or an admin may wake it, and a scheduled job only an admin; any other caller is refused with job_not_owned.",
			Params:      reflect.TypeFor[JobParams](), Response: reflect.TypeFor[Job](),
			Codes: []errcode.Code{codeUnknownJob, codeNotOwned, codeNotYielded, codeStoreDown},
		},
	}
}

// bindings answers the handlers of endpoints' rows over e, read and admin
// as Adapter takes them.
func bindings[P any](e *scheduler.Executor[P], admin func(ctx context.Context) bool, read func(ctx context.Context, kind string) bool) []httpwire.Binding {
	r := e.Records()
	return []httpwire.Binding{
		httpwire.Bind(RowList, func(ctx context.Context, c httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None]) (httpwire.List[Job], error) {
			pos, back, err := c.OpenCursor(nil)
			if err != nil {
				return httpwire.List[Job]{}, err
			}
			return list(ctx, e, read, &c, pos, back)
		}),
		httpwire.Bind(RowGet, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Detail, error) {
			rec, err := find(ctx, r, read, scheduler.ID(c.Params.ID))
			if err != nil {
				return Detail{}, err
			}
			return detailOf(&rec, e.Live(), func() bool { return read(ctx, "") }), nil
		}),
		httpwire.Bind(RowHistory, func(ctx context.Context, c httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[Ended], error) {
			pos, back, err := c.OpenCursor(nil)
			if err != nil {
				return httpwire.List[Ended]{}, err
			}
			return history(ctx, e, read, &c, pos, back)
		}),
		httpwire.Bind(RowCancel, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Stopping, error) {
			return cancel(ctx, e, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID))
		}),
		httpwire.Bind(RowDismiss, func(ctx context.Context, c httpwire.Call[LineParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, dismiss(ctx, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID), int(c.Params.N))
		}),
		httpwire.Bind(RowWake, func(ctx context.Context, c httpwire.Call[JobParams, httpwire.None, httpwire.None, httpwire.None]) (Job, error) {
			return wake(ctx, e, &guard{r: r, admin: admin, read: read}, scheduler.ID(c.Params.ID))
		}),
	}
}

// list answers one jobs.list page of the live jobs read lets the caller
// see, at pos, the position c's cursor opened at, backward on a
// prev_cursor; errKindHidden for a named set holding a kind read refuses.
func list[P any](ctx context.Context, e *scheduler.Executor[P], read func(context.Context, string) bool, c *httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None], pos []byte, back bool) (httpwire.List[Job], error) {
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
	return livePage(c, pos, back, kept, e.Live(), func() bool { return readable("") })
}

// livePage answers the page of recs c asks for at pos and back, as list
// takes them, and cover as coreOf takes it. Records.Live answers the whole
// live view, bounded by the store's newest ends and the queue, so the page
// is cut from it in memory and its cursors seal an offset into it, in
// QueuedAt then id order: two reads of an unchanged view agree, and a job
// that moves or a recent end that ages out shifts the offsets. A backward
// page with fewer than Limit jobs before pos answers the first page, as
// SealPrev's cursor promises.
func livePage(c *httpwire.Call[httpwire.None, ListQuery, httpwire.None, httpwire.None], pos []byte, back bool, recs []scheduler.Record, live map[scheduler.ID]scheduler.LiveJob, cover func() bool) (httpwire.List[Job], error) {
	slices.SortFunc(recs, func(a, b scheduler.Record) int {
		return cmp.Or(a.QueuedAt.Compare(b.QueuedAt), cmp.Compare(a.ID, b.ID))
	})
	at := 0
	if pos != nil {
		n, err := strconv.Atoi(string(pos))
		if err != nil || n < 0 {
			return httpwire.List[Job]{}, errUnnamed
		}
		at = min(n, len(recs))
	}
	if back {
		at = max(at-c.Limit, 0)
	}
	start, end := at, min(at+c.Limit, len(recs))
	out := httpwire.List[Job]{Items: make([]Job, 0, end-start), Offset: int64(start), Total: int64(len(recs))}
	for i := start; i < end; i++ {
		out.Items = append(out.Items, jobOf(&recs[i], live, cover))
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
		return scheduler.Record{}, scheduler.ErrUnknownJob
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

// namedKinds answers set's kinds, nil for an empty set, or errKindHidden
// when readable refuses one: a set is never cut down to its readable kinds,
// since an emptied set reads every kind. httpwire hands set over sorted with
// its repeats dropped, as KindSet's Set marks it.
func namedKinds(set KindSet, readable func(scheduler.Kind) bool) ([]scheduler.Kind, error) {
	if len(set) == 0 {
		return nil, nil
	}
	kinds := make([]scheduler.Kind, 0, len(set))
	for _, k := range set {
		kinds = append(kinds, scheduler.Kind(k))
	}
	for _, k := range kinds {
		if !readable(k) {
			return nil, errKindHidden
		}
	}
	return kinds, nil
}

// guard is the write rows' authorization: the records, the admin predicate
// and the read check Adapter was given.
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
// admin alone for any job of a proposing kind, whether or not it holds a
// proposal.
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
		return Stopping{}, schedulerRefusal(err)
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
	return jobOf(&rec, e.Live(), nil), nil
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
// holding a kind read refuses. With no kind named, a caller read lets read
// every kind ("") reads every kind, and any other the kinds e is configured
// with that read lets it read. A caller who may read none of them, or an e serving no
// kind, is answered an empty page with no store read, since an empty kind
// list reads every kind. pos and back are where c's cursor opened, which
// its binding opens before history runs, so a sent cursor is opened on
// every path, that empty page's included.
// The store's cursor is the sealed position, so httpwire binds it to the
// row, the query and the owner; a position the store no longer holds
// answers job_cursor_stale.
func history[P any](ctx context.Context, e *scheduler.Executor[P], read func(context.Context, string) bool, c *httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None], pos []byte, back bool) (httpwire.List[Ended], error) {
	readable := readableKinds(ctx, read)
	kinds, err := namedKinds(c.Query.Kind, readable)
	if err != nil {
		return httpwire.List[Ended]{}, err
	}
	if kinds == nil {
		served := e.Kinds()
		if !readable("") {
			served = slices.DeleteFunc(served, func(k scheduler.Kind) bool { return !readable(k) })
			kinds = served
		}
		if len(served) == 0 {
			return httpwire.List[Ended]{Items: []Ended{}}, nil
		}
	}
	l, err := e.Records().History(ctx, kinds, scheduler.Page{Cursor: string(pos), Limit: c.Limit, Backward: back})
	if err != nil {
		return httpwire.List[Ended]{}, storeRefusal(err)
	}
	out := httpwire.List[Ended]{Items: make([]Ended, 0, len(l.Items)), Offset: l.Offset, Total: l.Total}
	cover := func() bool { return readable("") }
	for i := range l.Items {
		out.Items = append(out.Items, endedOf(&l.Items[i], cover))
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
