package httpwire

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sse/v3"
)

// Adapter is everything an HTTP adapter library hands an app: its rows
// with their bindings, the codes and owners they answer, what moves and
// events, and the stream topic families it grants. The app lists it in
// each table that serves its rows; Derive folds it into that table.
type Adapter struct {
	// SessionTopics answers the stream topics a session principal is
	// granted; nil is none. API.SessionTopics keeps only the answers one of
	// Topics grants, for sessions only.
	SessionTopics func(Principal) []string
	// Specs are the codes the adapter answers, folded into each derived
	// table's catalog that lists the adapter.
	Specs map[errcode.Code]Spec
	// Name is ^[a-z][a-z0-9_]{0,31}$, unique in a table: each row's and
	// code's provenance.
	Name string
	// Endpoints are every row the adapter serves, each with Adapter set to
	// Name; each table selects the ones it mounts by name.
	Endpoints []Endpoint
	// Bindings bind each of Endpoints, one per row.
	Bindings []Binding
	// Owners are added to the table's Owners.
	Owners []*Owner
	// Areas describe the areas of the adapter's rows; Derive adds those a
	// mounted row is in, an app's own row included. An area has one
	// describer, so a table listing the adapter does not describe them.
	Areas []Area
	// Topics are every stream topic family the adapter grants, through
	// SessionTopics or any other grant it makes; each Name is unique in a
	// table across its adapters.
	Topics []Topic
	// Events are app events, folded into the table's one Stream row. A table
	// with no Stream row of its own leaves them out, and one with several is
	// refused.
	Events []Event
	// Watch hands the adapter API.Moved, for the lists its reads name, and
	// answers how to end that. New calls it once and API.Shutdown ends it. nil is
	// none.
	Watch func(moved func(kind string, persons ...string)) (stop func())
	// PageOpen is called when a page opens the line of the live lists, and what
	// it answers when that ends. A page that can hold no line asks every few
	// seconds, and each time both come at once. person is what
	// ListGuard.PersonOf gives, "" where nobody signs in. A key is no page.
	PageOpen func(person string) (end func())
}

// AdapterUse lists one adapter in a table, naming every one of its rows as
// mounted or skipped, so a row an adapter adds is a Derive refusal until
// the app decides.
type AdapterUse struct {
	Adapter *Adapter
	// Mount names the adapter's rows the table serves.
	Mount []string
	// Skip names the adapter's rows the table does not serve.
	Skip []string
	// Admits says that the adapter's own handlers decide who may call its
	// rows (BindHandler), and the table's Guard does not. It is set exactly
	// where they do, so an adapter that begins to is a Derive refusal until
	// the app agrees.
	Admits bool
}

// Topic is one family of stream topics an adapter grants. A fixed topic is
// exactly Name; a per-receiver topic is Name, a colon and a receiver id,
// such as toasts:<account id>.
type Topic struct {
	// Name is a topic sse.ValidTopic accepts, holding no ':'.
	Name string
	// PerReceiver marks a family of Name + ":" + id topics, one per receiver.
	PerReceiver bool
}

// Grants reports whether t grants topic: a fixed t grants exactly its Name,
// and a per-receiver t grants Name + ":" + id for a non-empty id when the
// whole topic passes sse.ValidTopic. A t whose Name is invalid grants
// nothing. Every grant an adapter makes filters with it.
func (t Topic) Grants(topic string) bool {
	if !isTopicName(t.Name) || !sse.ValidTopic(topic) {
		return false
	}
	if !t.PerReceiver {
		return topic == t.Name
	}
	id, ok := strings.CutPrefix(topic, t.Name+":")
	return ok && id != ""
}

// isTopicName reports whether name may name a family: a topic holding no
// ':', so the text of a granted topic before its first ':' is the Name of
// the one family granting it.
func isTopicName(name string) bool {
	return sse.ValidTopic(name) && !strings.Contains(name, ":")
}

// SessionTopics answers the stream topics every adapter of the table grants
// p, in adapter order with each topic once, or nil when p is not a session.
// An answer none of its adapter's Topics grants is dropped and logged at
// Error.
func (a *API) SessionTopics(p Principal) []string {
	if p.Kind() != ShapeSession {
		return nil
	}
	var out []string
	for _, u := range a.table.Adapters {
		ad := u.Adapter
		if ad.SessionTopics == nil {
			continue
		}
		kept := map[string]bool{}
		for _, topic := range ad.SessionTopics(p) {
			switch {
			case kept[topic]:
			case slices.ContainsFunc(ad.Topics, func(t Topic) bool { return t.Grants(topic) }):
				kept[topic] = true
				out = append(out, topic)
			default:
				// The answer may hold an account id, so only its family is named.
				args := []any{attrDetail, "The SessionTopics of an adapter answered a topic that none of its Topics grants, so the session does not get it: this is a fault of the adapter.", "adapter", ad.Name}
				family, _, _ := strings.Cut(topic, ":")
				if slices.ContainsFunc(ad.Topics, func(t Topic) bool { return t.Name == family }) {
					args = append(args, "family", family)
				}
				a.log().Error("httpwire.adapter.topic_ungranted", args...)
			}
		}
	}
	return out
}

// Adapter names the adapter whose Specs gave code, or "" for a code of
// httpwire, httpserver or a set NewCatalog took.
func (c *Catalog) Adapter(code errcode.Code) string {
	return c.adapters[code]
}

// foldCatalog answers base with each adapter's Specs added, recording each
// code's adapter, under NewCatalog's rules; base itself when no adapter
// gives a code.
func foldCatalog(base *Catalog, uses []AdapterUse) (*Catalog, []error) {
	if !slices.ContainsFunc(uses, func(u AdapterUse) bool { return u.Adapter != nil && len(u.Adapter.Specs) > 0 }) {
		return base, nil
	}
	c := &Catalog{specs: maps.Clone(base.specs), given: base.given, adapters: map[errcode.Code]string{}}
	var errs []error
	for _, u := range uses {
		if u.Adapter == nil {
			continue
		}
		name := u.Adapter.Name
		for _, code := range slices.Sorted(maps.Keys(u.Adapter.Specs)) {
			switch by, ok := c.adapters[code]; {
			case base.given[code]:
				errs = append(errs, fmt.Errorf("httpwire: code %q is given by NewCatalog's sets and adapter %q", code, name))
			case ok:
				errs = append(errs, fmt.Errorf("httpwire: code %q is given by adapters %q and %q", code, by, name))
			default:
				c.adapters[code] = name
				if err := c.add(code, u.Adapter.Specs[code]); err != nil {
					errs = append(errs, fmt.Errorf("httpwire: adapter %q: %s", name, strings.TrimPrefix(err.Error(), "httpwire: ")))
				}
			}
		}
	}
	return c, errs
}

type adapterChecker struct {
	*tableChecker
	// mounted holds each mounted row as its adapter's name and the row's,
	// so two adapters mounting one name both reach the duplicate-name check.
	mounted map[[2]string]bool
}

// adapters checks every AdapterUse of c.t and folds the valid ones: rows,
// owners, then events, and the catalog. It refuses a catalog
// that already holds a fold, since a second fold would double every part.
func (c *tableChecker) adapters() {
	c.adapterRows()
	if !c.unfolded() {
		return
	}
	ac := &adapterChecker{tableChecker: c, mounted: map[[2]string]bool{}}
	names := map[string]bool{}
	topics := map[string]string{}
	for i, u := range c.t.Adapters {
		a := u.Adapter
		switch {
		case a == nil:
			c.fail("Adapters[%d] has no Adapter", i)
			continue
		case !isSourceName(a.Name):
			c.fail("adapter %q: the name is not ^[a-z][a-z0-9_]{0,31}$", a.Name)
		case names[a.Name]:
			c.fail("adapter %q is listed twice", a.Name)
			continue
		}
		names[a.Name] = true
		ac.selection(u)
		ac.ownRows(a)
		ac.bindings(a)
		ac.admits(&u)
		ac.topics(a, topics)
	}
	if c.t.Catalog != nil {
		folded, errs := foldCatalog(c.t.Catalog, c.t.Adapters)
		c.errs = append(c.errs, errs...)
		c.t.Catalog = folded
	}
	ac.fold()
}

// adapterRows refuses a table row naming an adapter, before the fold adds
// any: an adapter's rows reach a table only through its AdapterUse, so its
// owners, codes and selection come with them.
func (c *tableChecker) adapterRows() {
	for i := range c.t.Endpoints {
		ep := &c.t.Endpoints[i]
		switch {
		case ep.Adapter == "":
		case slices.ContainsFunc(c.t.Adapters, func(u AdapterUse) bool { return u.Adapter != nil && u.Adapter.Name == ep.Adapter }):
			c.fail("row %q of adapter %q is already among the table's rows: an adapter's rows come only from its AdapterUse", ep.Name, ep.Adapter)
		default:
			c.fail("row %q carries adapter %q, which the table's Adapters do not list: mount the adapter's rows through an AdapterUse", ep.Name, ep.Adapter)
		}
	}
}

// unfolded refuses a table whose catalog already holds an adapter's code,
// the mark of a table Derive returned, reporting whether it is free of one.
func (c *tableChecker) unfolded() bool {
	if c.t.Catalog == nil || len(c.t.Catalog.adapters) == 0 {
		return true
	}
	code := slices.Sorted(maps.Keys(c.t.Catalog.adapters))[0]
	c.fail("the catalog already holds code %q of adapter %q: pass the table Derive was given, not its result", code, c.t.Catalog.adapters[code])
	return false
}

// selection holds Mount and Skip to the adapter's rows, each named once
// across both.
func (ac *adapterChecker) selection(u AdapterUse) {
	a := u.Adapter
	at := fmt.Sprintf("adapter %q", a.Name)
	rows := map[string]bool{}
	for i := range a.Endpoints {
		rows[a.Endpoints[i].Name] = true
	}
	classed := map[string]string{}
	for _, list := range []struct {
		field string
		names []string
	}{{"Mount", u.Mount}, {"Skip", u.Skip}} {
		for _, name := range list.names {
			switch prev, seen := classed[name]; {
			case !rows[name]:
				ac.fail("%s: %s names %q, which is not one of its rows", at, list.field, name)
			case seen && prev == list.field:
				ac.fail("%s: %s lists %q twice", at, list.field, name)
			case seen:
				ac.fail("%s: row %q is in both Mount and Skip", at, name)
			default:
				classed[name] = list.field
				if list.field == "Mount" {
					ac.mounted[[2]string{a.Name, name}] = true
				}
			}
		}
	}
	for i := range a.Endpoints {
		if name := a.Endpoints[i].Name; classed[name] == "" {
			ac.fail("%s: row %q is neither mounted nor skipped", at, name)
		}
	}
}

// ownRows refuses a row of a naming another adapter than a.
func (ac *adapterChecker) ownRows(a *Adapter) {
	for i := range a.Endpoints {
		if ep := &a.Endpoints[i]; ep.Adapter != a.Name {
			ac.fail("adapter %q: row %q carries Adapter %q, not the adapter's name", a.Name, ep.Name, ep.Adapter)
		}
	}
}

// bindings holds the adapter's Bindings to its rows, one each.
func (ac *adapterChecker) bindings(a *Adapter) {
	at := fmt.Sprintf("adapter %q", a.Name)
	bound := map[string]bool{}
	var rows []string
	for i := range a.Endpoints {
		rows = append(rows, a.Endpoints[i].Name)
		if a.Endpoints[i].Check {
			rows = append(rows, a.Endpoints[i].Name+"."+checkVerb)
		}
	}
	for i := range a.Bindings {
		name := a.Bindings[i].name
		switch {
		case !slices.Contains(rows, name):
			ac.fail("%s: binding %q names no row of the adapter", at, name)
		case bound[name]:
			ac.fail("%s: row %q is bound twice", at, name)
		}
		bound[name] = true
	}
	for _, name := range rows {
		if !bound[name] {
			ac.fail("%s: row %q has no binding", at, name)
		}
	}
}

// admits holds an adapter that binds rows with BindHandler to binding all of
// them so, and AdapterUse.Admits to saying whether it does.
func (ac *adapterChecker) admits(u *AdapterUse) {
	a, own := u.Adapter, 0
	for i := range a.Bindings {
		if a.Bindings[i].kind == bindHandler {
			own++
		}
	}
	switch {
	case own > 0 && own < len(a.Bindings):
		ac.fail("adapter %q: BindHandler binds %d of its %d rows; an adapter admits all its rows itself or none", a.Name, own, len(a.Bindings))
	case own > 0 && !u.Admits:
		ac.fail("adapter %q: its handlers decide themselves who may call its rows, and the table's Guard is not asked; set AdapterUse.Admits to agree", a.Name)
	case own > 0 && len(a.Specs) > 0:
		ac.fail("adapter %q: Specs is set, and its handlers write refusals with a catalog built before Derive folds them in; give its codes to NewCatalog", a.Name)
	case own == 0 && u.Admits:
		ac.fail("adapter %q: AdapterUse.Admits is set, and none of its rows is bound with BindHandler, so nobody would decide who may call them", a.Name)
	}
}

// topics holds the adapter's families to valid names, each declared once in
// the table; owner maps each Name to the adapter declaring it first.
func (ac *adapterChecker) topics(a *Adapter, owner map[string]string) {
	at := fmt.Sprintf("adapter %q", a.Name)
	if a.SessionTopics != nil && len(a.Topics) == 0 {
		ac.fail("%s: SessionTopics is set and Topics declares no topic, so every topic it answers would be dropped", at)
	}
	declared := map[string]bool{}
	for i, t := range a.Topics {
		switch first, taken := owner[t.Name]; {
		case !isTopicName(t.Name):
			ac.fail("%s: Topics[%d] is %q, which is not a topic name: sse.ValidTopic refuses it or it holds ':'", at, i, t.Name)
		case declared[t.Name]:
			ac.fail("%s: topic %q is declared twice", at, t.Name)
		case taken:
			ac.fail("topic %q is declared by adapters %q and %q", t.Name, first, a.Name)
		default:
			owner[t.Name] = a.Name
		}
		declared[t.Name] = true
	}
}

// fold appends each adapter's mounted rows and owners to the
// table in Adapters order, then its events.
func (ac *adapterChecker) fold() {
	t := ac.t
	for _, u := range t.Adapters {
		a := u.Adapter
		if a == nil {
			continue
		}
		for i := range a.Endpoints {
			if ac.mounted[[2]string{a.Name, a.Endpoints[i].Name}] {
				t.Endpoints = append(t.Endpoints, a.Endpoints[i])
			}
		}
		for _, o := range a.Owners {
			if !slices.Contains(t.Owners, o) {
				t.Owners = append(t.Owners, o)
			}
		}
	}
	ac.foldEvents()
}

// foldEvents appends every adapter's Events to the table's one Stream row but
// lists.live, which listRows adds later; several leave no row to send them.
func (ac *adapterChecker) foldEvents() {
	t := ac.t
	var streams []*Endpoint
	for i := range t.Endpoints {
		if ep := &t.Endpoints[i]; ep.Kind == Stream {
			streams = append(streams, ep)
		}
	}
	for _, u := range t.Adapters {
		switch a := u.Adapter; {
		case a == nil || len(a.Events) == 0:
		case len(streams) == 1:
			for i := range a.Events {
				ac.eventAdapters[eventAt{streams[0], len(streams[0].Events) + i}] = a.Name
			}
			streams[0].Events = append(streams[0].Events, a.Events...)
		case len(streams) > 1:
			ac.fail("adapter %q declares Events, and the table has several Stream rows that could send them", a.Name)
			return
		}
	}
}
