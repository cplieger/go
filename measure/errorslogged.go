package measure

import (
	"context"
	"maps"
	"sync"
)

// otherEvent counts the lines that have no name.
const otherEvent = "other"

// ErrorsLogged is the counter errors_logged_total with the label event, for the lines an app
// logs at ERROR. Unlike the other metrics it registers in any number of registries, and each
// serves the same counts: an app that starts anew inside its process, or that serves a page of its
// own while its database does not open, makes a registry a second time, and the log is one.
type ErrorsLogged struct {
	counts map[string]uint64
	mu     sync.Mutex
}

// NewErrorsLogged returns the counter. slogx tells [ErrorsLogged.Inc] the name of each line, as
// its Options.Errors. It has the same name in every app, so one alert rule fits all. The names
// are constants of the code, and a line without one counts as "other", which is on the page at 0
// from the start.
func NewErrorsLogged() *ErrorsLogged {
	return &ErrorsLogged{counts: map[string]uint64{otherEvent: 0}}
}

// Inc counts one line.
func (l *ErrorsLogged) Inc(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts[event]++
}

func (l *ErrorsLogged) registerInto(r *Registry) error {
	if l == nil || l.counts == nil {
		return errNilMetric
	}
	desc := NewCounterDesc("errors_logged_total", "Lines the app logged at ERROR, by the name of the line.", UnitCount, []string{"event"})
	return NewCollector(func(_ context.Context, e *Emitter) error {
		l.mu.Lock()
		now := maps.Clone(l.counts)
		l.mu.Unlock()
		for event, n := range now {
			e.Emit(desc, float64(n), event)
		}
		return nil
	}, desc).registerInto(r)
}
