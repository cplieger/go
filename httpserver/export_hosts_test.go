package httpserver

// WireAuthority is wireAuthority, the strict parse of a request's Host.
var WireAuthority = wireAuthority

// WithLocalhost is the unexported option that admits localhost by itself.
func WithLocalhost() HostAllowlistOption { return withLocalhost() }
