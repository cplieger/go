package reachapi

import (
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// While the machine's addresses cannot be read, only a proxy that is new is refused.
func TestJudge_withoutTheAddressesOfTheMachine(t *testing.T) {
	c := &httpserver.PortsCheck{Proxies: httpserver.ProxyRefusals{RoutesUnreadable: true}}
	was := Proxies{"192.0.2.9", "192.0.2.10"}
	for about, x := range map[string]struct {
		now  Proxies
		want int
	}{
		"nothing changed": {was, 0},
		"one goes":        {was[:1], 0},
		"one is new":      {Proxies{"192.0.2.9", "192.0.2.11"}, 1},
		"none":            {nil, 0},
	} {
		var got refusals
		judge(&got, c, was, &Reach{TrustedProxies: x.now})
		if len(got) != x.want || x.want > 0 && (got[0].code != CodeAddressesUnread || got[0].path != atProxies) {
			t.Errorf("%s: refused %v, want %d", about, got, x.want)
		}
	}
}
