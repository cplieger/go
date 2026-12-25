package health

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/process/command"
)

func TestHandler(t *testing.T) {
	var ready, scans atomic.Bool
	h := Handler(Check{"starting", ready.Load}, Check{"no scan for an hour", scans.Load})
	ask := func() (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, Path, http.NoBody))
		return w.Code, w.Body.String()
	}
	if code, body := ask(); code != 503 || body != "starting\nno scan for an hour\n" {
		t.Errorf("both wrong: %d %q", code, body)
	}
	ready.Store(true)
	if code, body := ask(); code != 503 || body != "no scan for an hour\n" {
		t.Errorf("one wrong: %d %q", code, body)
	}
	scans.Store(true)
	if code, body := ask(); code != 200 || body != "ok\n" {
		t.Errorf("all right: %d %q", code, body)
	}
}

func TestPulse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewPulse(time.Minute)
		time.Sleep(time.Minute)
		if !p.OK() {
			t.Error("wrong before the first minute was over")
		}
		time.Sleep(time.Second)
		if p.OK() {
			t.Error("right although nothing happened for longer than a minute")
		}
		p.Beat()
		time.Sleep(time.Minute)
		if !p.OK() {
			t.Error("wrong a minute after a beat")
		}
		if off := NewPulse(0); !NewPulse(-time.Minute).OK() || !off.OK() {
			t.Error("what is switched off is wrong from the start")
		}
	})
}

func command1(address string) (int, string) {
	var errs bytes.Buffer
	code := Command(context.Background(), &errs, address)
	return code, errs.String()
}

func TestCommand(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://192.0.2.1:1") // must not be asked
	var ok atomic.Bool
	h := Handler(Check{"starting", ok.Load})
	for name, listen := range map[string]string{"everywhere": ":0", "every IPv4": "0.0.0.0:0", "every IPv6": "[::]:0", "one address": "127.0.0.1:0"} {
		t.Run(name, func(t *testing.T) {
			ok.Store(false)
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", listen)
			if err != nil {
				t.Skip(err)
			}
			s := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
			go func() { _ = s.Serve(l) }()
			defer s.Close()
			_, port, _ := net.SplitHostPort(l.Addr().String())
			address := strings.TrimSuffix(listen, "0") + port
			if code, errs := command1(address); code != 1 || errs != "the app answered 503: starting\n" {
				t.Errorf("not ready: %d %q", code, errs)
			}
			ok.Store(true)
			if code, errs := command1(address); code != 0 || errs != "" {
				t.Errorf("ready: %d %q", code, errs)
			}
		})
	}
	for _, bad := range []string{"", "9090", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:1"} {
		if code, errs := command1(bad); code != 1 || errs == "" {
			t.Errorf("%q: %d %q, want 1 and why", bad, code, errs)
		}
	}
	// Docker keeps what the command says.
	for _, secret := range []string{"hunter2", "hunter2:x:y", "hunter2.invalid:80", "hun ter2:80", "hunter2%:80", "me:hunter2@127.0.0.1:80", "hunter2@127.0.0.1:1", "/hunter2/x="} {
		if code, errs := command1(secret); code != 1 || errs == "" || strings.Contains(errs, "ter2") {
			t.Errorf("%q: %d %q, want 1 and why, without the setting", secret, code, errs)
		}
	}
}

// An app without a port is asked over its socket.
func TestCommandOverSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "health")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "run", "app.sock")
	if code, errs := command1(path); code != 1 || errs == "" {
		t.Errorf("no app: %d %q", code, errs)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error, 1)
	go func() {
		over <- command.Serve(ctx, path, Handler(), slog.New(slog.DiscardHandler))
	}()
	code := 1
	for range 200 {
		if code, _ = command1(path); code == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code != 0 {
		t.Error("the app never answered on its socket")
	}
	stop()
	if err := <-over; err != nil {
		t.Error(err)
	}
}

// A redirect is no "it works": the port may belong to something else.
func TestAskRedirect(t *testing.T) {
	s := httptest.NewServer(http.RedirectHandler("/", http.StatusFound))
	defer s.Close()
	if err := Ask(t.Context(), s.Listener.Addr().String()); err == nil {
		t.Error("a redirect counted as healthy")
	}
}
