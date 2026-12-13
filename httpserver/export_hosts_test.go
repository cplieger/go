package httpserver

// WireAuthority is wireAuthority, the strict parse of a request's Host.
var WireAuthority = wireAuthority

// WithLocalhost admits localhost by itself, as Authorities' policy does.
func WithLocalhost() HostAllowlistOption {
	return func(c *hostPolicyConfig) { c.localhost = true }
}

// ParseHostEntries is ParseHostSetting's parse of one list, with no setting
// name, returning the refused zero-based indexes.
func ParseHostEntries(entries []string, opts ...HostAllowlistOption) (*HostPolicy, []int) {
	p := newHostPolicy(hostOptions(opts))
	return p, p.admit(entries)
}
