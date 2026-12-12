package httpserver

import (
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestRouteGroupsAreTheFiveOfRtnetlink(t *testing.T) {
	// RTMGRP_LINK, RTMGRP_IPV4_IFADDR, RTMGRP_IPV4_ROUTE, RTMGRP_IPV6_IFADDR
	// and RTMGRP_IPV6_ROUTE in linux/rtnetlink.h.
	if routeGroups != 0x1|0x10|0x40|0x100|0x400 {
		t.Errorf("routeGroups = %#x, want %#x", routeGroups, 0x1|0x10|0x40|0x100|0x400)
	}
}

func TestNewTrustedProxiesWatchesARealRouteSocket(t *testing.T) {
	before := watchesRunning()
	tp, positions := NewTrustedProxies(t.Context(), []string{"192.0.2.1"}, nil)
	if positions != nil {
		t.Errorf("positions = %v, want none", positions)
	}
	if r := tp.Refused(); r.RoutesUnreadable {
		t.Fatalf("Refused() = %+v, want the routes and the socket readable", r)
	}
	if live, want := tp.Live(), []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")}; !slices.Equal(live, want) {
		t.Errorf("Live() = %v, want %v", live, want)
	}
	closed := make(chan error, 1)
	go func() { closed <- tp.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return while the watch blocked in a read")
	}
	if n := watchesRunning(); n != before {
		t.Errorf("%d watches running after Close, want %d", n, before)
	}
}
