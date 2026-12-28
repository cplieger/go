package toast

import (
	"strconv"
	"testing"

	"github.com/cplieger/go/toast/internal/store"
)

// TestQueueStaysWithinABatch hands the senders no more than they lack.
func TestQueueStaysWithinABatch(t *testing.T) {
	rows := func(name string, n int) []store.Delivery {
		out := make([]store.Delivery, n)
		for i := range out {
			out[i] = store.Delivery{ToastID: name + strconv.Itoa(i), SubscriptionID: "sub"}
		}
		return out
	}
	for _, step := range []struct{ busy, want int }{{0, batch}, {batch - 10, 10}, {batch, 0}} {
		q := newSendQueue()
		q.add(rows("busy-", step.busy))
		if got := idle(rows("due-", batch), q.busy()); len(got) != step.want {
			t.Errorf("handed off beside %d = %d, want %d", step.busy, len(got), step.want)
		}
	}
	q := newSendQueue()
	q.add(rows("due-", 3))
	if got := idle(rows("due-", 5), q.busy()); len(got) != 2 || got[0].ToastID != "due-3" {
		t.Errorf("handed off = %+v, want the two no sender holds", got)
	}
}
