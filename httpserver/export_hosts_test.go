package httpserver

// WireAuthority is wireAuthority, the strict parse of a request's Host.
var WireAuthority = wireAuthority

// WithLocalhost admits localhost by itself, as Authorities' policy does.
func WithLocalhost() HostAllowlistOption {
	return func(c *hostPolicyConfig) { c.localhost = true }
}

// ParseHostEntries is ParseHostSetting's parse with the refused zero-based
// indexes returned beside the policy in place of its error.
func ParseHostEntries(entries []string, opts ...HostAllowlistOption) (*HostPolicy, []int) {
	p := newHostPolicy(hostOptions(opts))
	return p, p.admit(entries)
}
