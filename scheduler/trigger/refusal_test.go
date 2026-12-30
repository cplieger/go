package trigger

import (
	"encoding/json"
	"testing"
)

// The words another program reads. A run that was accepted has no such field.
func TestEvent_refusalOnTheWire(t *testing.T) {
	t.Parallel()
	for r, want := range map[Refusal]string{
		RefusalQueueFull:    `{"event":"done","refusal":"queue_full","ok":false}`,
		RefusalShuttingDown: `{"event":"done","refusal":"shutting_down","ok":false}`,
		RefusalUndecodable:  `{"event":"done","refusal":"undecodable_request","ok":false}`,
		"":                  `{"event":"done","ok":false}`,
	} {
		if b, err := json.Marshal(Event{Kind: EventDone, Refusal: r}); string(b) != want || err != nil {
			t.Errorf("the event of %q is %s (%v), want %s", r, b, err, want)
		}
	}
}
