package toast

import "testing"

func TestEligible(t *testing.T) {
	cases := []struct {
		name string
		sub  SubscriptionRow
		row  ToastRow
		want bool
	}{
		{name: "AllDevices takes a live grant", sub: SubscriptionRow{ID: "s"}, row: ToastRow{}, want: true},
		{name: "AllDevices skips an ended grant", sub: SubscriptionRow{ID: "s", EndSeq: 3}, row: ToastRow{}, want: false},
		{name: "AtSeq skips a grant made at the entry", sub: SubscriptionRow{CreatedSeq: 5}, row: ToastRow{Devices: DevicesAtSeq, Seq: 5}, want: false},
		{name: "AtSeq takes a grant made before it", sub: SubscriptionRow{CreatedSeq: 4}, row: ToastRow{Devices: DevicesAtSeq, Seq: 5}, want: true},
		{name: "unlocked AtSeq skips a grant the entry ended", sub: SubscriptionRow{CreatedSeq: 1, EndSeq: 5}, row: ToastRow{Devices: DevicesAtSeq, Seq: 5}, want: false},
		{name: "locked AtSeq takes a grant the entry ended", sub: SubscriptionRow{CreatedSeq: 1, EndSeq: 5}, row: ToastRow{Devices: DevicesAtSeq, Seq: 5, Locked: true}, want: true},
		{name: "unlocked AtSeq takes a grant a later entry ended", sub: SubscriptionRow{CreatedSeq: 1, EndSeq: 6}, row: ToastRow{Devices: DevicesAtSeq, Seq: 5}, want: true},
		{name: "locked AtSeq skips a grant ended before it", sub: SubscriptionRow{CreatedSeq: 1, EndSeq: 4}, row: ToastRow{Devices: DevicesAtSeq, Seq: 5, Locked: true}, want: false},
		{name: "CurrentGrants takes a live grant in the snapshot", sub: SubscriptionRow{ID: "s"}, row: ToastRow{Devices: DevicesCurrent, Grants: []string{"s"}}, want: true},
		{name: "CurrentGrants skips a grant outside it", sub: SubscriptionRow{ID: "t"}, row: ToastRow{Devices: DevicesCurrent, Grants: []string{"s"}}, want: false},
		{name: "CurrentGrants skips a snapshot grant since ended", sub: SubscriptionRow{ID: "s", EndSeq: 2}, row: ToastRow{Devices: DevicesCurrent, Grants: []string{"s"}}, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := eligible(&c.sub, &c.row); got != c.want {
				t.Errorf("eligible = %v, want %v", got, c.want)
			}
		})
	}
}
