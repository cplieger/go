package toast

import (
	"strconv"
	"testing"
	"time"
)

// dueTx answers as many due deliveries as it is asked for.
type dueTx struct{ Tx }

func (dueTx) DueDeliveries(_ time.Time, limit int) ([]DeliveryRow, error) {
	rows := make([]DeliveryRow, limit)
	for i := range rows {
		rows[i] = DeliveryRow{ToastID: strconv.Itoa(i), SubscriptionID: "sub", NextAt: time.Unix(1, 0), State: DeliveryPending}
	}
	return rows, nil
}

// TestQueueStaysWithinABatch hands the senders no more than they lack, and
// arms the loop for no delivery while they lack none: the next send recorded
// wakes it.
func TestQueueStaysWithinABatch(t *testing.T) {
	s := &Service{queue: newSendQueue()}
	now := time.Unix(2, 0)
	for _, step := range []struct{ busy, want int }{{0, batch}, {batch - 10, 10}, {batch, 0}} {
		s.queue = newSendQueue()
		busy := make([]DeliveryRow, step.busy)
		for i := range busy {
			busy[i] = DeliveryRow{ToastID: "busy-" + strconv.Itoa(i), SubscriptionID: "sub"}
		}
		s.queue.add(busy)
		got, err := s.dueSends(dueTx{}, now)
		if err != nil || len(got) != step.want {
			t.Errorf("handed off beside %d = %d, %v; want %d", step.busy, len(got), err, step.want)
		}
	}
}
