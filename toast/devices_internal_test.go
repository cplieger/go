package toast

import (
	"testing"

	"github.com/cplieger/go/toast/internal/store"
)

func TestEligible(t *testing.T) {
	cases := []struct {
		name string
		sub  store.Subscription
		row  store.Toast
		want bool
	}{
		{name: "AllDevices takes a live grant", sub: store.Subscription{ID: "s"}, row: store.Toast{}, want: true},
		{name: "AllDevices skips an ended grant", sub: store.Subscription{ID: "s", EndSeq: 3}, row: store.Toast{}, want: false},
		{name: "AtSeq skips a grant made at the entry", sub: store.Subscription{CreatedSeq: 5}, row: store.Toast{Devices: store.DevicesAtSeq, Seq: 5}, want: false},
		{name: "AtSeq takes a grant made before it", sub: store.Subscription{CreatedSeq: 4}, row: store.Toast{Devices: store.DevicesAtSeq, Seq: 5}, want: true},
		{name: "unlocked AtSeq skips a grant the entry ended", sub: store.Subscription{CreatedSeq: 1, EndSeq: 5}, row: store.Toast{Devices: store.DevicesAtSeq, Seq: 5}, want: false},
		{name: "locked AtSeq takes a grant the entry ended", sub: store.Subscription{CreatedSeq: 1, EndSeq: 5}, row: store.Toast{Devices: store.DevicesAtSeq, Seq: 5, Locked: true}, want: true},
		{name: "unlocked AtSeq skips a grant a later entry ended", sub: store.Subscription{CreatedSeq: 1, EndSeq: 6}, row: store.Toast{Devices: store.DevicesAtSeq, Seq: 5}, want: false},
		{name: "locked AtSeq skips a grant ended before it", sub: store.Subscription{CreatedSeq: 1, EndSeq: 4}, row: store.Toast{Devices: store.DevicesAtSeq, Seq: 5, Locked: true}, want: false},
		{name: "CurrentGrants takes a live grant in the snapshot", sub: store.Subscription{ID: "s"}, row: store.Toast{Devices: store.DevicesCurrent, Grants: []string{"s"}}, want: true},
		{name: "CurrentGrants skips a grant outside it", sub: store.Subscription{ID: "t"}, row: store.Toast{Devices: store.DevicesCurrent, Grants: []string{"s"}}, want: false},
		{name: "CurrentGrants skips a snapshot grant since ended", sub: store.Subscription{ID: "s", EndSeq: 2}, row: store.Toast{Devices: store.DevicesCurrent, Grants: []string{"s"}}, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := eligible(&c.sub, &c.row); got != c.want {
				t.Errorf("eligible = %v, want %v", got, c.want)
			}
		})
	}
}
