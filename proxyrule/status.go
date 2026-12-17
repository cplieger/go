package proxyrule

// RetryableConnectStatus reports whether a retry may get another answer than
// code, a proxy's answer to CONNECT or a server's to any request: true for
// 500 to 599 except 501, 505, 506, 508, 510 and 511, and false for every
// other status, 600 and above included. Whether the request is safe to send
// again stays the caller's call.
func RetryableConnectStatus(code int) bool {
	switch code {
	// Left out of the rule: each reports a fault of the request or the
	// server's set-up that a retry alone does not fix (RFC 9110 sections
	// 15.6.2 and 15.6.6, RFC 2295 section 8.1, RFC 5842 section 7.2, RFC 2774
	// section 7, RFC 6585 section 6).
	case 501, 505, 506, 508, 510, 511:
		return false
	}
	return code >= 500 && code <= 599
}
