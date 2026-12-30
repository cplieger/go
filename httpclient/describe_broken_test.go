package httpclient_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

// Each answer is what a broken server or a program that speaks no HTTP sends.
func TestDescribe_anAnswerThatIsNotHTTP(t *testing.T) {
	const notHTTP = "The server's answer is not valid HTTP."
	for name, c := range map[string]struct{ answer, want string }{
		"another protocol":       {"220 SECRET mail ready\r\n", notHTTP},
		"a status that is none":  {"HTTP/1.1 SECRET\r\n\r\n", notHTTP},
		"a version that is none": {"HTTP/SECRET 200 OK\r\n\r\n", notHTTP},
		"a broken header":        {"HTTP/1.1 200 OK\r\nSECRET\r\n\r\n", notHTTP},
		"a broken length":        {"HTTP/1.1 200 OK\r\nContent-Length: SECRET\r\n\r\n", notHTTP},
		"an unknown encoding":    {"HTTP/1.1 200 OK\r\nTransfer-Encoding: SECRET\r\n\r\n", notHTTP},
		"a broken chunk":         {"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nSECRET\r\n", notHTTP},
		"a chunk without an end": {"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n1\r\nabcd", notHTTP},
		"a redirect to nowhere":  {"HTTP/1.1 302 Found\r\nLocation: http://[SECRET\r\nContent-Length: 0\r\n\r\n", "The server points to an address that is not valid."},
		"a header over the limit": {
			"HTTP/1.1 200 OK\r\nX: " + strings.Repeat("SECRET", 2000) + "\r\n\r\n",
			httpclient.CauseTooLarge.Describe(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
					_, _ = io.WriteString(conn, c.answer)
				}
			}()
			client := &http.Client{Transport: &http.Transport{MaxResponseHeaderBytes: 4096}}
			defer client.CloseIdleConnections()
			resp, err := client.Get("http://" + ln.Addr().String()) //nolint:noctx // one call to a listener of this test
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
			if err == nil {
				t.Fatal("the call succeeded")
			}
			if got := httpclient.Describe(err); got != c.want {
				t.Errorf("Describe(%v) = %q, want %q", err, got, c.want)
			}
			if got := httpclient.Describe(httpclient.LogSafeError(err)); strings.Contains(got, "SECRET") {
				t.Errorf("Describe of the clean copy = %q", got)
			}
		})
	}
}
