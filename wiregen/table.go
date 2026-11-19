package wiregen

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/httpwire"
)

// tableKinds maps an httpwire row kind to the endpoint kind it generates as.
var tableKinds = map[httpwire.Kind]Kind{
	httpwire.JSON:     KindJSON,
	httpwire.Raw:      KindRaw,
	httpwire.Stream:   KindEventStream,
	httpwire.Redirect: KindRedirect,
}

// fromTable fills g's endpoints, events and error envelope from g.Table, one
// endpoint per row, mount rows included, so every check a hand-filled
// registry gets runs on the table's rows.
func (g *generator) fromTable() error {
	t := g.Table
	if t == nil {
		return nil
	}
	if err := g.checkTableRegistry(); err != nil {
		return err
	}
	g.streamEvents = map[string][]Event{}
	eventRows := map[string]*httpwire.Endpoint{}
	for _, row := range tableRows(t) {
		e, err := tableEndpoint(t, row)
		if err != nil {
			return err
		}
		g.Endpoints = append(g.Endpoints, e)
		if err := g.addRowEvents(row, eventRows); err != nil {
			return err
		}
	}
	g.ErrorEnvelope = TypeRef[httpwire.Envelope]()
	for _, wt := range []Type{TypeRef[httpwire.FieldError](), TypeRef[httpwire.Upstream]()} {
		if !slices.Contains(g.Types, wt) {
			g.Types = append(g.Types, wt)
		}
	}
	return nil
}

// checkTableRegistry refuses a second route list beside the Table, and a
// run writing no document.
func (g *generator) checkTableRegistry() error {
	var set []string
	for _, f := range []struct {
		name string
		set  bool
	}{{"Endpoints", len(g.Endpoints) > 0}, {"Events", len(g.Events) > 0}, {"ErrorEnvelope", g.ErrorEnvelope != (Type{})}} {
		if f.set {
			set = append(set, f.name)
		}
	}
	switch {
	case len(set) > 0:
		return fmt.Errorf("wiregen: a Registry's routes come from its Table alone, but it sets Table, %s", strings.Join(set, ", "))
	case len(g.o.openAPIFiles) == 0:
		return errors.New("wiregen: a Table needs WithOpenAPIFiles: the binder starts from the table's document")
	case g.Table.Catalog == nil:
		return errors.New("wiregen: the Table has no Catalog; pass the table through httpwire.Derive")
	}
	return nil
}

// tableRows is every row of t, mount rows last.
func tableRows(t *httpwire.Table) []*httpwire.Endpoint {
	rows := make([]*httpwire.Endpoint, 0, len(t.Endpoints))
	for i := range t.Endpoints {
		rows = append(rows, &t.Endpoints[i])
	}
	for m := range t.Mounts {
		for i := range t.Mounts[m].Rows {
			rows = append(rows, &t.Mounts[m].Rows[i])
		}
	}
	return rows
}

// addRowEvents records row's events as its stream's own and, the first time
// a name appears, as a registered event; eventRows holds that first row.
func (g *generator) addRowEvents(row *httpwire.Endpoint, eventRows map[string]*httpwire.Endpoint) error {
	for _, ev := range row.Events {
		ge := Event{Name: ev.Name, Data: TypeOf(ev.Data)}
		g.streamEvents[row.Name] = append(g.streamEvents[row.Name], ge)
		prev, ok := eventRows[ev.Name]
		if !ok {
			eventRows[ev.Name] = row
			g.Events = append(g.Events, ge)
			continue
		}
		if pd := eventData(prev, ev.Name); pd != ev.Data {
			return fmt.Errorf("wiregen: event %q is %s's %s and %s's %s; an event name has one data type", ev.Name, prev.Name, typeName(pd), row.Name, typeName(ev.Data))
		}
	}
	return nil
}

func eventData(row *httpwire.Endpoint, name string) reflect.Type {
	for _, ev := range row.Events {
		if ev.Name == name {
			return ev.Data
		}
	}
	return nil
}

func typeName(t reflect.Type) string {
	if t == nil {
		return "nil"
	}
	return t.Name()
}

// tableEndpoint converts one derived row. Its errors are the row's union in
// Derive's order, each with the catalog's entry.
func tableEndpoint(t *httpwire.Table, row *httpwire.Endpoint) (Endpoint, error) {
	if len(row.Errors) == 0 {
		return Endpoint{}, fmt.Errorf("wiregen: row %s has no Errors; pass the table through httpwire.Derive, which fills each row's union", row.Name)
	}
	kind, ok := tableKinds[row.Kind]
	if !ok {
		return Endpoint{}, fmt.Errorf("wiregen: row %s has Kind %d, which httpwire does not define", row.Name, row.Kind)
	}
	e := Endpoint{
		Name: row.Name, Method: row.Method, Path: row.Path, ContentType: row.ContentType,
		Summary: row.Summary, Description: row.Description, Kind: kind,
		Params: TypeOf(row.Params), Query: TypeOf(row.Query), Request: TypeOf(row.Request),
		Successes: []Success{tableSuccess(row.Status, row.Response)},
	}
	for _, s := range row.Successes {
		e.Successes = append(e.Successes, tableSuccess(s.Status, s.Response))
	}
	for _, code := range row.Errors {
		spec, ok := t.Catalog.Lookup(code)
		if !ok {
			return Endpoint{}, fmt.Errorf("wiregen: row %s: code %q is not in the table's Catalog", row.Name, code)
		}
		e.Errors = append(e.Errors, ErrorRef{Code: code, Status: spec.Status, entry: map[string]any{
			"status": spec.Status, "no_effect": spec.NoEffect, "remediation": spec.Remediation,
		}})
	}
	return e, nil
}

// tableSuccess is one success of a row: a slice body is an array of its
// element, the shape encoding/json writes.
func tableSuccess(status int, body reflect.Type) Success {
	if body != nil && body.Kind() == reflect.Slice {
		return Success{Status: status, Response: TypeOf(body.Elem()), Array: true}
	}
	return Success{Status: status, Response: TypeOf(body)}
}

// eventsOf is the events a stream endpoint's document lists: a table row's
// own, else every registered event.
func (g *generator) eventsOf(e *Endpoint) []Event {
	if g.streamEvents != nil {
		return g.streamEvents[e.Name]
	}
	return g.Events
}
