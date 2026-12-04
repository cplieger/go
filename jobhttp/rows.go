package jobhttp

import (
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Endpoints answers the job rows for a table: jobs.list, jobs.get and
// jobs.history take read, jobs.cancel and jobs.dismiss take write.
func Endpoints(read, write httpwire.Access) []httpwire.Endpoint {
	return nil
}

// Bindings answers the handlers of the rows Endpoints declares, bound by
// their names, over e and the records r it writes.
func Bindings[P any](e *scheduler.Executor[P], r scheduler.Records) []httpwire.Binding {
	return nil
}
