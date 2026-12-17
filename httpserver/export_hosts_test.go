package httpserver

// WireAuthority is wireAuthority, the strict parse of a request's Host.
var WireAuthority = wireAuthority

// ParseHostEntries is ParseHostSetting's parse of one list, with no setting
// name, returning the refused zero-based indexes.
func ParseHostEntries(entries []string, opts ...HostAllowlistOption) (*HostPolicy, []int) {
	p := newHostPolicy(hostOptions(opts))
	return p, p.admit(entries)
}
