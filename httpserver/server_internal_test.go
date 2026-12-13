package httpserver

import "testing"

// The lines are net/http's formats (net/http/server.go conn.serve and
// net/http/internal/http2/server.go readPreface) with addresses real
// listeners report.
func TestRedactPeerBytes(t *testing.T) {
	for _, tc := range []struct{ name, line, want string }{
		{
			name: "greeting from an IPv6 peer",
			line: `http2: server: error reading preface from client [::1]:5000: bogus greeting "a:b c"`,
			want: "http2: server: error reading preface from client [::1]:5000: bogus greeting of 7 bytes (redacted)",
		},
		{
			name: "handshake reason from an IPv6 peer",
			line: "http: TLS handshake error from [::1]:5000: EOF",
			want: "http: TLS handshake error from [::1]:5000: reason of 3 bytes (redacted)",
		},
		{
			name: "preface read failure",
			line: "http2: server: error reading preface from client 192.0.2.1:5000: read tcp 192.0.2.2:443->192.0.2.1:5000: read: connection reset by peer",
			want: "http2: server: error reading preface from client 192.0.2.1:5000: reason of 70 bytes (redacted)",
		},
		{
			name: "preface timeout",
			line: "http2: server: error reading preface from client 192.0.2.1:5000: timeout waiting for client preface",
			want: "http2: server: error reading preface from client 192.0.2.1:5000: reason of 34 bytes (redacted)",
		},
		{
			name: "accept failure on a listener Run does not serve",
			line: "http: Accept error: accept tcp [::]:8080: accept4: too many open files; retrying in 5ms",
			want: "http: Accept error: accept tcp [::]:8080: accept4: too many open files; retrying in 5ms",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactPeerBytes(tc.line); got != tc.want {
				t.Errorf("redactPeerBytes(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}
