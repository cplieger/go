//go:build unix

package httpserver_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"golang.org/x/net/websocket"
)

// chromeEnv names the Chromium binary the two browser tests drive. They skip
// without it, so no CI runner starts a browser by accident.
const chromeEnv = "HTTPSERVER_CHROME"

// devtoolsOrigin is the Origin the test's DevTools client sends, the one
// origin Chromium is told to accept.
const devtoolsOrigin = "http://127.0.0.1"

// devtools is one Chromium driven over the DevTools protocol, with one page
// attached in flat mode.
type devtools struct {
	ws      *websocket.Conn
	session string
	next    int
}

type cdpMessage struct {
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
	Method    string `json:"method,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	ID        int    `json:"id,omitempty"`
}

// call sends method on the page session (or the browser's, before one is
// attached) and returns its result, skipping events.
func (d *devtools) call(t *testing.T, method string, params, result any) {
	t.Helper()
	d.next++
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if err := websocket.JSON.Send(d.ws, cdpMessage{ID: d.next, Method: method, Params: raw, SessionID: d.session}); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	for {
		var m cdpMessage
		if err := websocket.JSON.Receive(d.ws, &m); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		if m.ID != d.next {
			continue
		}
		if m.Error != nil {
			t.Fatalf("%s: %s", method, m.Error.Message)
		}
		if result != nil {
			if err := json.Unmarshal(m.Result, result); err != nil {
				t.Fatalf("%s result: %v", method, err)
			}
		}
		return
	}
}

// startChrome runs headless Chromium with a fresh profile and home, and
// attaches to a blank page.
func startChrome(t *testing.T, home string) *devtools {
	t.Helper()
	bin := os.Getenv(chromeEnv)
	profile := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run",
		"--remote-debugging-port=0", "--remote-allow-origins="+devtoolsOrigin, "--user-data-dir="+profile, "about:blank")
	cmd.Env = append(os.Environ(), "HOME="+home)
	// Chromium's children write into the profile after the browser dies, so
	// the whole process group is killed before TempDir removes it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start %s: %v", bin, err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	// Chromium writes its port and browser path once it listens.
	var port, path string
	deadline := time.Now().Add(30 * time.Second)
	for port == "" {
		if time.Now().After(deadline) {
			t.Fatal("Chromium wrote no DevToolsActivePort")
		}
		if f, err := os.Open(filepath.Join(profile, "DevToolsActivePort")); err == nil {
			s := bufio.NewScanner(f)
			if s.Scan() {
				port = s.Text()
			}
			if s.Scan() {
				path = s.Text()
			}
			_ = f.Close()
		}
		if path == "" {
			port = ""
			time.Sleep(50 * time.Millisecond)
		}
	}
	ws, err := websocket.Dial("ws://127.0.0.1:"+port+path, "", devtoolsOrigin)
	if err != nil {
		t.Fatalf("DevTools: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	d := &devtools{ws: ws}
	var target struct {
		TargetID string `json:"targetId"`
	}
	d.call(t, "Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	d.call(t, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached)
	d.session = attached.SessionID
	d.call(t, "Page.enable", map[string]any{}, nil)
	d.call(t, "Network.enable", map[string]any{}, nil)
	return d
}

// navigate loads url and returns the navigation's error text, empty when the
// page loaded.
func (d *devtools) navigate(t *testing.T, url string) string {
	t.Helper()
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	d.call(t, "Page.navigate", map[string]any{"url": url}, &nav)
	return nav.ErrorText
}

// bodyText waits for the page's body to read want.
func (d *devtools) bodyText(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	got := ""
	for time.Now().Before(deadline) {
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		d.call(t, "Runtime.evaluate", map[string]any{"expression": "document.body ? document.body.innerText : ''", "returnByValue": true}, &r)
		if got = r.Result.Value; got == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("page body %q, want %q", got, want)
}

// serveChromePage serves "listener ok" over ListenTLS until cleanup and
// returns its https://localhost origin.
func serveChromePage(t *testing.T, c *testCerts) string {
	t.Helper()
	ln, err := httpserver.ListenTLS(t.Context(), httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: "127.0.0.1:0"}, c.Certs)
	if err != nil {
		t.Fatalf("ListenTLS: %v", err)
	}
	serveUntilCleanup(t, ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "listener ok")
	}))
	_, port, _ := strings.Cut(ln.Addr().String(), ":")
	return "https://localhost:" + port
}

func chromeOrSkip(t *testing.T) {
	t.Helper()
	if os.Getenv(chromeEnv) == "" {
		t.Skip(chromeEnv + " names no Chromium binary")
	}
}

// A browser that does not trust the root sees only the unknown-authority
// error, and once past it is served the leaf whose fingerprint the host verb
// prints.
func TestChromeBreakGlassSeesOnlyTheAuthorityError(t *testing.T) {
	chromeOrSkip(t)
	c := newTestCerts(t)
	origin := serveChromePage(t, c)
	d := startChrome(t, t.TempDir())
	if got := d.navigate(t, origin+"/"); got != "net::ERR_CERT_AUTHORITY_INVALID" {
		t.Fatalf("navigation error %q, want net::ERR_CERT_AUTHORITY_INVALID alone", got)
	}
	d.call(t, "Security.setIgnoreCertificateErrors", map[string]any{"ignore": true}, nil)
	if got := d.navigate(t, origin+"/"); got != "" {
		t.Fatalf("navigation past the warning: %q", got)
	}
	d.bodyText(t, "listener ok")
	var cert struct {
		TableNames []string `json:"tableNames"`
	}
	d.call(t, "Network.getCertificate", map[string]any{"origin": origin}, &cert)
	if len(cert.TableNames) == 0 {
		t.Fatal("Network.getCertificate returned no certificate")
	}
	der, err := base64.StdEncoding.DecodeString(cert.TableNames[0])
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sha256.Sum256(der), c.ServingFingerprint(); got != want {
		t.Errorf("the served leaf's fingerprint %x, want ServingFingerprint %x", got, want)
	}
}

// A browser whose NSS store trusts the bundle's root loads the page with no
// certificate error, so the root and leaf profile pass Chromium's checks.
func TestChromeTrustsTheRootFromTheBundle(t *testing.T) {
	chromeOrSkip(t)
	certutil, err := exec.LookPath("certutil")
	if err != nil {
		t.Skip("certutil (libnss3-tools) is not installed")
	}
	c := newTestCerts(t)
	origin := serveChromePage(t, c)
	home := t.TempDir()
	db := filepath.Join(home, ".pki", "nssdb")
	if err := os.MkdirAll(db, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-d", "sql:" + db, "-N", "--empty-password"},
		{"-d", "sql:" + db, "-A", "-t", "C,,", "-n", "root", "-i", c.Bundle},
	} {
		if out, err := exec.CommandContext(t.Context(), certutil, args...).CombinedOutput(); err != nil {
			t.Fatalf("certutil %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	d := startChrome(t, home)
	if got := d.navigate(t, origin+"/"); got != "" {
		t.Fatalf("navigation error %q, want none", got)
	}
	d.bodyText(t, "listener ok")
}
