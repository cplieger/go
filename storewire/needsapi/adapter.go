package needsapi

import (
	"context"
	"encoding/binary"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/storewire"
)

type none = httpwire.None

const (
	adapterName = "needsapi"
	area        = "needs"
)

// Adapter answers the calls, for the Adapters of a table.
func (n *Needs[C]) Adapter() *httpwire.Adapter {
	a := &httpwire.Adapter{
		Name: adapterName, Areas: []httpwire.Area{{Name: area, Description: "What waits for a person: what is wrong, and what somebody has to decide."}},
		Endpoints: []httpwire.Endpoint{
			{
				Name: area + ".mute", Method: http.MethodPost, Path: "/needs/mute", Access: n.c.Mute, Adapter: adapterName, MaxBody: maxBody,
				Request: reflect.TypeFor[muteRequest](), Response: reflect.TypeFor[Muted](), Codes: []errcode.Code{httpwire.CodeInvalidBody},
				Summary:     "Mute what waits",
				Description: "Takes entries out of the list, for everybody, until something new happens there or until a time. Send each with the mark that the list had. Each entry is judged by itself: refused names those that were not muted, because they are gone or something new has happened there, and the others are muted. A mute changes no metric and no alert.",
			},
			{
				Name: area + ".unmute", Method: http.MethodPost, Path: "/needs/unmute", Access: n.c.Mute, Adapter: adapterName, MaxBody: maxBody,
				Request: reflect.TypeFor[unmuteRequest](),
				Summary: "End a mute", Description: "Puts entries back into the list, for everybody. One that nobody has muted stays as it is.",
			},
			{
				Name: area + ".seen", Method: http.MethodPost, Path: "/needs/seen", Access: n.c.See, Adapter: adapterName,
				Request: reflect.TypeFor[seenRequest](),
				Summary: "Say that you have seen the list", Description: "Keeps when you have last seen what waits: only what comes up later is new for you then. The time never goes back, and one that has not come yet counts as now. A key cannot do this, so that an agent does not take the new away from a person.",
			},
		},
		Bindings: []httpwire.Binding{httpwire.Bind(area+".mute", n.callMute), httpwire.Bind(area+".unmute", n.callUnmute), httpwire.Bind(area+".seen", n.callSeen)},
	}
	if n.c.Entries == nil {
		a.Endpoints = append(a.Endpoints, httpwire.Endpoint{
			Name: area + ".list", Method: http.MethodGet, Path: "/needs", Access: n.c.Read, Adapter: adapterName, List: true, Personal: true,
			Query: reflect.TypeFor[query](), Response: reflect.TypeFor[List[C]](),
			Summary: "List what waits for you", Description: "Answers what is wrong first, then what somebody has to decide, then what has stood still for long, and in each the oldest first.",
		})
		a.Bindings = append(a.Bindings, httpwire.Bind(area+".list", n.list))
		if n.c.Changes != "" {
			a.Endpoints[len(a.Endpoints)-1].Changes = []string{n.c.Changes}
		}
	}
	for i := range a.Endpoints {
		a.Endpoints[i].Owners = []*httpwire.Owner{storewire.Owner()}
	}
	if n.c.Changes != "" {
		a.Watch = n.watch
	}
	return a
}

func (n *Needs[C]) watch(moved func(kind string, persons ...string)) (stop func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.telling++
	id := n.telling
	n.tell[id] = moved
	return func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.tell, id)
	}
}

func (n *Needs[C]) list(ctx context.Context, c httpwire.Call[none, query, none, none]) (List[C], error) {
	out := List[C]{At: time.Now().UTC()}
	found, _, err := n.Conditions(ctx)
	if err != nil {
		return out, err
	}
	all := make([]Entry, len(found))
	for i := range found {
		all[i] = OfCondition(&found[i])
	}
	person, _ := n.c.Caller(ctx)
	told, err := n.Judge(ctx, person, all)
	if err != nil {
		return out, err
	}
	rows := []Row[C]{}
	counts := map[string]map[string]int64{filterCode: {}, filterLevel: {}, filterNew: {}}
	for i := range told {
		t := &told[i]
		if c.Query.takes(t, "") {
			rows = append(rows, Row[C]{Need: *t, Facts: found[i].Facts})
		}
		for filter, value := range map[string]string{filterCode: string(t.Code), filterLevel: string(t.Level), filterNew: strconv.FormatBool(t.New)} {
			if c.Query.Counts && c.Query.takes(t, filter) {
				counts[filter][value]++
			}
		}
	}
	if c.Query.Counts {
		for filter, of := range counts {
			out.Count(filter, of)
		}
	}
	slices.SortFunc(rows, func(a, b Row[C]) int { return Compare(&a.Need, &b.Need) })
	out.List, err = page(&c, rows)
	return out, err
}

// page cuts the page out of a list that is worked out whole each time. A cursor is the
// place in it.
func page[T any](c *httpwire.Call[none, query, none, none], all []T) (l httpwire.List[T], err error) {
	pos, back, err := c.OpenCursor(nil)
	if err != nil {
		return l, err
	}
	at := 0
	if len(pos) == 4 {
		at = min(int(binary.BigEndian.Uint32(pos)), len(all))
	}
	if back {
		at = max(at-c.Limit, 0)
	}
	end := min(at+c.Limit, len(all))
	l.Items, l.Offset, l.Total = all[at:end], int64(at), int64(len(all))
	place := func(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) } //nolint:gosec // the conditions of one app
	if end < len(all) {
		if l.NextCursor, err = c.SealNext(place(end)); err != nil {
			return l, err
		}
	}
	if at > 0 {
		l.PrevCursor, err = c.SealPrev(place(at))
	}
	return l, err
}

func (n *Needs[C]) callMute(ctx context.Context, c httpwire.Call[none, none, muteRequest, none]) (Muted, error) {
	var until time.Time
	if c.Body.Until != nil {
		if until = *c.Body.Until; !until.After(time.Now()) {
			return Muted{}, &httpwire.Error{
				Code: httpwire.CodeInvalidBody, Message: "the mute would be over already",
				Fields: []errcode.Field{{Path: "until", Code: errcode.FieldRange}},
			}
		}
	}
	person, by := n.c.Caller(ctx)
	refused, others, err := n.mute(ctx, c.Body.Needs, until, person, by)
	switch {
	case err != nil || len(refused) == len(c.Body.Needs):
	case others:
		n.moved()
	default:
		n.moved(person)
	}
	return Muted{Refused: refused}, err
}

func (n *Needs[C]) callUnmute(ctx context.Context, c httpwire.Call[none, none, unmuteRequest, none]) (none, error) { //nolint:unparam // the form of a handler
	person, _ := n.c.Caller(ctx)
	others, err := n.unmute(ctx, c.Body.Needs, person)
	switch {
	case err != nil:
	case others:
		n.moved()
	default:
		n.moved(person)
	}
	return none{}, err
}

func (n *Needs[C]) callSeen(ctx context.Context, c httpwire.Call[none, none, seenRequest, none]) (none, error) { //nolint:unparam // the form of a handler
	person, _ := n.c.Caller(ctx)
	err := n.seen(ctx, person, c.Body.At)
	if err == nil {
		n.moved(person)
	}
	return none{}, err
}
