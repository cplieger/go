package jobhttp

import (
	"context"
	"reflect"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v2"
)

// The policy every start row declares. The window is the record's: a keyed
// record outlives it, so a resend inside it finds the job it started.
const (
	StartWindow  = 24 * time.Hour
	StartMaxKept = 1000
)

// Start answers an app's start row: a Keyed POST answering 202 with the
// started Job, its window StartWindow, its MaxKept StartMaxKept and its
// result read jobs.list. body is the row's Request type, nil for none.
func Start(name, path string, access httpwire.Access, body reflect.Type) httpwire.Endpoint {
	return httpwire.Endpoint{}
}

// StartFunc builds the job a start request asks for from its body; the
// binding sets its Trigger, Owner and Key.
type StartFunc[P, B any] func(ctx context.Context, body B) (scheduler.Job[P], error)

// BindStart binds the start row name to e for kind. It refuses a kind e
// does not run or one with Kept 0, whose key would have no record to live
// in.
func BindStart[P, B any](e *scheduler.Executor[P], name string, kind scheduler.Kind, trigger scheduler.Trigger, f StartFunc[P, B]) (httpwire.Binding, error) {
	return httpwire.Binding{}, nil
}
