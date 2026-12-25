// Package health answers "does the app work?" for Docker's HEALTHCHECK and
// for whatever restarts or watches a container:
//
//	scans := health.NewPulse(3 * time.Hour) // each finished scan beats it
//	mux.Handle("GET /healthz", health.Handler(
//		health.Check{Name: "starting", OK: ready.Load},
//		health.Check{Name: "no scan has finished for three hours", OK: scans.OK},
//	))
//
// and in the image, where the same program asks itself:
//
//	HEALTHCHECK CMD ["/app", "health"] // health.Command(ctx, os.Stderr, listenAddress)
//
// Only what a restart can repair belongs here. A service elsewhere that is
// away, a refused key or a full disk are problems to show, not reasons to
// restart.
package health

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cplieger/go/process/ownersock"
)

// Path is where an app answers and where Ask asks.
const Path = "/healthz"

// Check is one thing that must be right. Name says what is wrong when it is
// not; who can reach the port can read it.
type Check struct {
	Name string
	OK   func() bool
}

// Handler answers 200 when all checks are right, else 503 with the names of
// the others, one on each line.
func Handler(checks ...Check) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var wrong []string
		for _, c := range checks {
			if !c.OK() {
				wrong = append(wrong, c.Name)
			}
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if wrong != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, strings.Join(wrong, "\n")+"\n")
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
}

// Pulse tells whether something that should happen again and again still
// does, such as a loop that could hang.
type Pulse struct {
	limit time.Duration
	start time.Time
	last  atomic.Int64 // since start, which a wrong clock does not change
}

// NewPulse returns one that is right until limit has passed without a Beat, and
// always when limit is 0 or less, as for something that is switched off.
func NewPulse(limit time.Duration) *Pulse {
	return &Pulse{limit: limit, start: time.Now()}
}

// Beat says that it happened.
func (p *Pulse) Beat() { p.last.Store(int64(time.Since(p.start))) }

// OK reports whether the last Beat is not older than the limit.
func (p *Pulse) OK() bool {
	return p.limit <= 0 || time.Since(p.start)-time.Duration(p.last.Load()) <= p.limit
}

// Command is the app's command "health". It asks the running app and returns
// the exit code Docker wants, 0 or 1; what is wrong goes to errs. address is
// the setting the app listens with, such as ":9090", or the path of the
// socket it serves with command.Serve.
func Command(ctx context.Context, errs io.Writer, address string) int {
	ctx, stop := context.WithTimeout(ctx, 4*time.Second) // Docker gives five
	defer stop()
	if err := Ask(ctx, address); err != nil {
		fmt.Fprintln(errs, err)
		return 1
	}
	return 0
}

// Ask returns nil when the app at address says that it works. Its error does
// not show the address: Docker keeps what a check says, and somebody may have
// put a password into the wrong setting.
func Ask(ctx context.Context, address string) error {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}} // never over a proxy
	host := "app"
	if filepath.IsAbs(address) {
		client = ownersock.Client(address)
	} else {
		var err error
		if host, err = local(address); err != nil {
			return err
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+Path, http.NoBody)
	if err != nil {
		return errNoAddress
	}
	resp, err := client.Do(req)
	if err != nil {
		return silent(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	why, _ := io.ReadAll(io.LimitReader(resp.Body, 1000)) // Docker keeps 4096 bytes
	return fmt.Errorf("the app answered %d: %s", resp.StatusCode, strings.TrimSpace(string(why)))
}

var errNoAddress = errors.New("the setting the app listens with is no address with a port, such as :8080")

// silent is why the app does not answer, without the address.
func silent(err error) error {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return fmt.Errorf("the app does not answer: %w", errno)
	}
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		return errors.New("the app does not answer in time")
	}
	if errors.Is(err, ownersock.ErrNotReached) {
		return err // it says as whom to run this
	}
	return errors.New("the app does not answer where its setting says that it listens")
}

// local is where an app that listens at address can be asked from the same
// machine: one that listens everywhere is asked at the loopback address.
func local(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port == "" || port == "0" || strings.ContainsAny(host, `@/\?#`) { // user:password@host would be sent as a sign-in
		return "", errNoAddress
	}
	ip, err := netip.ParseAddr(host)
	switch {
	case host == "":
		host = "localhost"
	case err == nil && ip.IsUnspecified() && ip.Is4():
		host = "127.0.0.1"
	case err == nil && ip.IsUnspecified():
		host = "::1"
	}
	return net.JoinHostPort(host, port), nil
}
