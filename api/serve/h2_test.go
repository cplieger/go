package serve

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

type big struct {
	Body struct {
		Text string `json:"text"`
	}
}

// slow is a body that never ends.
type slow struct{}

func (slow) Read(b []byte) (int, error) { time.Sleep(20 * time.Millisecond); b[0] = ' '; return 1, nil }

// Browsers speak HTTP/2 to the encrypted port, where one connection carries
// everything and Connection: close means nothing.
func TestHTTP2(t *testing.T) {
	over, end := context.WithCancel(t.Context())
	defer end()
	r := servingCalls(t, atHome, feed, func(who *api.Who) { who.Context = over },
		api.Call{Name: "x.save", Method: "POST", Path: "/api/save", Needs: api.SignedIn, About: "x", Handle: api.Do(func(context.Context, big) (api.None, error) { return api.None{}, nil })},
		api.Call{Name: "x.watch", Method: "GET", Path: "/api/watch", Needs: api.SignedIn, About: "x", Handle: api.Do(func(context.Context, none) (api.Stream[int], error) {
			return func(ctx context.Context, send func(string, int) error) error {
				for i := 0; ; i++ {
					if err := send("", i); err != nil {
						return err
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(10 * time.Millisecond):
					}
				}
			}, nil
		})},
		api.Call{Name: "x.shell", Method: "GET", Path: "/api/shell", Needs: api.SignedIn, About: "x", Handle: api.Do(func(context.Context, none) (api.Socket, error) {
			return func(w http.ResponseWriter, _ *http.Request) {
				if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
					c.Close()
				}
			}, nil
		})},
	)
	dials := 0
	var mu sync.Mutex
	tr := r.client.Transport.(*http.Transport)
	tr.ForceAttemptHTTP2 = true
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dials++
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	enc := "https://" + r.s.HTTPS.String()
	send := func(method, path string, body io.Reader, heads ...string) (int, io.Reader) {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(stop)
		req, _ := http.NewRequestWithContext(ctx, method, enc+path, body)
		for _, h := range heads {
			k, v, _ := strings.Cut(h, ": ")
			req.Header.Set(k, v)
		}
		res, err := r.client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.ProtoMajor != 2 {
			t.Fatal("this is not HTTP/2, so the test proves nothing")
		}
		return res.StatusCode, res.Body
	}
	said := func(body io.Reader) string { b, _ := io.ReadAll(body); return string(b) }

	if status, _ := send("GET", "/api/me", nil, small); status != http.StatusOK {
		t.Error("a call:", status)
	}
	// A refusal comes at once although the body never ends, and the
	// connection serves on.
	began := time.Now()
	status, body := send("POST", "/api/save", slow{}, "Content-Type: application/json")
	if s := said(body); status != http.StatusUnauthorized || !strings.Contains(s, "sign_in_needed") || time.Since(began) > time.Second {
		t.Errorf("a stranger's endless body: %d %s after %v", status, s, time.Since(began))
	}
	if status, body := send("POST", "/api/save", strings.NewReader(`{"text":"a"}`), small, "Content-Type: application/json"); status != http.StatusNoContent {
		t.Error("the next write:", status, said(body))
	}
	if status, _ := send("POST", "/api/save", strings.NewReader(`{"text":"a"}`), ann, "Content-Type: application/json", "Origin: https://evil.example", "Sec-Fetch-Site: cross-site"); status != http.StatusForbidden {
		t.Error("another site's write:", status)
	}
	if status, body := send("GET", "/api/shell", nil, small); status != http.StatusUpgradeRequired || !strings.Contains(said(body), "upgrade_needed") {
		t.Error("a two-way connection over HTTP/2:", status)
	}
	_, body = send("GET", "/nyaa/api", strings.NewReader("a body"))
	if s := said(body); !strings.Contains(s, "wrong_method") {
		t.Error("a body for a feed:", s)
	}
	// Ten streams on one connection end with the credential.
	var lines []*bufio.Scanner
	for range 10 {
		_, body := send("GET", "/api/watch", nil, small)
		lines = append(lines, bufio.NewScanner(body))
	}
	for _, l := range lines {
		if !l.Scan() {
			t.Fatal("a stream without a first line:", l.Err())
		}
	}
	end()
	began = time.Now()
	for _, l := range slices.Backward(lines) {
		for l.Scan() {
		}
	}
	if took := time.Since(began); took > time.Second {
		t.Error("the streams outlived the credential by", took)
	}
	mu.Lock()
	defer mu.Unlock()
	if dials != 1 {
		t.Error(dials, "connections; a refusal ended the first one")
	}
}
