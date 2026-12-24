package webpush

import "strings"

// pushHosts is the push-host list, with no override. Each entry is named
// by its vendor's own documentation (docs/hosts.md has the sources). An
// entry with a leading dot matches any host with at least one label before
// it, never the bare name, the form ssrf's WithFixedHosts reads.
var pushHosts = []struct {
	name        string
	declarative bool
}{
	{name: "fcm.googleapis.com"},
	{name: "push.services.mozilla.com"},
	{name: ".push.services.mozilla.com"},
	{name: ".notify.windows.com"},
	{name: ".push.apple.com", declarative: true},
}

// lookupHost reports whether host, already lowered and of valid form, is
// on the list, and whether it takes the declarative envelope.
func lookupHost(host string) (declarative, ok bool) {
	for _, e := range pushHosts {
		if host == e.name || strings.HasPrefix(e.name, ".") && strings.HasSuffix(host, e.name) {
			return e.declarative, true
		}
	}
	return false, false
}

// fixedHosts is the list as WithFixedHosts entries.
func fixedHosts() []string {
	hosts := make([]string, len(pushHosts))
	for i, e := range pushHosts {
		hosts[i] = e.name
	}
	return hosts
}
