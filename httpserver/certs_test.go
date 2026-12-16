//go:build unix

package httpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
)

// fakeClock is a certClock whose time moves only by advance.
type fakeClock struct {
	t       time.Time
	waiters []*fakeTimer
	mu      sync.Mutex
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) timer(at time.Time) (<-chan time.Time, func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := &fakeTimer{at: at, ch: make(chan time.Time, 1)}
	if !at.After(f.t) {
		w.ch <- f.t
		return w.ch, func() bool { return false }
	}
	f.waiters = append(f.waiters, w)
	return w.ch, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		i := slices.Index(f.waiters, w)
		if i < 0 {
			return false
		}
		f.waiters = slices.Delete(f.waiters, i, i+1)
		return true
	}
}

func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
	keep := f.waiters[:0]
	for _, w := range f.waiters {
		if w.at.After(f.t) {
			keep = append(keep, w)
			continue
		}
		w.ch <- f.t
	}
	f.waiters = keep
}

// advanceTo moves the clock to at, which must not be before now.
func (f *fakeClock) advanceTo(at time.Time) { f.advance(at.Sub(f.now())) }

func (f *fakeClock) isArmed(at time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.waiters, func(w *fakeTimer) bool { return w.at.Equal(at) })
}

func (f *fakeClock) armedAll() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]time.Time, 0, len(f.waiters))
	for _, w := range f.waiters {
		out = append(out, w.at)
	}
	return out
}

// waitArmed blocks until the renewal loop has armed a timer for at.
func (f *fakeClock) waitArmed(t *testing.T, at time.Time) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f.isArmed(at) {
		if time.Now().After(deadline) {
			t.Fatalf("no timer armed for %v; armed: %v", at, f.armedAll())
		}
		time.Sleep(time.Millisecond)
	}
}

// lockedLogs is a text log the renewal loop and the test share.
type lockedLogs struct {
	b  bytes.Buffer
	mu sync.Mutex
}

func (l *lockedLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// count is the number of lines carrying msg.
func (l *lockedLogs) count(msg string) int { return l.countWith(msg, "") }

// countWith is the number of lines carrying msg and attr.
func (l *lockedLogs) countWith(msg, attr string) int {
	n := 0
	for line := range strings.Lines(l.String()) {
		if strings.Contains(line, "msg=\""+msg+"\"") && strings.Contains(line, attr) {
			n++
		}
	}
	return n
}

// certsFixture is a store's directory, bundle path, log and clock.
type certsFixture struct {
	clock             *fakeClock
	logs              *lockedLogs
	dir, keys, bundle string
}

var fixtureStart = time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

func newCertsFixture(t *testing.T) *certsFixture {
	t.Helper()
	dir := t.TempDir()
	return &certsFixture{
		clock: newFakeClock(fixtureStart), logs: &lockedLogs{},
		dir: dir, keys: filepath.Join(dir, "keys"), bundle: filepath.Join(dir, "bundle.pem"),
	}
}

func (f *certsFixture) config() CertConfig {
	return CertConfig{
		Dir: f.keys, TrustBundleFile: f.bundle, FixedName: "app.test",
		Logger: slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
}

func (f *certsFixture) open(t *testing.T, publicURLs ...string) (*Certs, error) {
	t.Helper()
	a, _ := NewAuthorities(publicURLs, nil)
	return openCerts(context.Background(), f.config(), a, certOptions{clock: f.clock})
}

// mustOpen opens the store and closes it at cleanup.
func (f *certsFixture) mustOpen(t *testing.T, publicURLs ...string) *Certs {
	t.Helper()
	c, err := f.open(t, publicURLs...)
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (f *certsFixture) read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.keys, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *certsFixture) pair(t *testing.T, name string) *certPair {
	t.Helper()
	p, err := decodePair(f.read(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return p
}

func (f *certsFixture) exists(name string) bool {
	_, err := os.Lstat(filepath.Join(f.keys, name))
	return err == nil
}

// bundleFPs is the fingerprint of each certificate in the bundle, in order.
func (f *certsFixture) bundleFPs(t *testing.T) [][sha256.Size]byte {
	t.Helper()
	b, err := os.ReadFile(f.bundle)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	var out [][sha256.Size]byte
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			return out
		}
		if blk.Type != "CERTIFICATE" {
			t.Fatalf("bundle holds a %s block", blk.Type)
		}
		out = append(out, fingerprint(blk.Bytes))
	}
}

// liveLeaf is the live generation's leaf, failing the test when the store
// has none.
func liveLeaf(t *testing.T, c *Certs) *x509.Certificate {
	t.Helper()
	g := c.gen.Load()
	if g == nil || g.leaf == nil {
		t.Fatal("the store has no live generation")
	}
	return g.leaf.cert
}

// leafDue is when the live leaf's renewal window opens.
func leafDue(t *testing.T, c *Certs) time.Time {
	t.Helper()
	return liveLeaf(t, c).NotAfter.Add(-leafRenewWindow)
}

func storeRunning() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "(*Certs).run(")
}

// waitStoresStopped waits until no renewal loop runs. run closes done in its
// deferred call, so its frame can still be on the stack just after Close.
func waitStoresStopped(t *testing.T) {
	t.Helper()
	waitFor(t, "every renewal loop to return", func() bool { return storeRunning() == 0 })
}

// replayRootWrite makes the next root-file write leave install(data) at the
// name (nothing when it returns nil) and report a rename error with errno.
func replayRootWrite(t *testing.T, dir string, install func(data []byte) []byte, errno syscall.Errno) {
	t.Helper()
	replayWrite(t, dir, rootFileName, install, errno)
}

// replayWrite is replayRootWrite for the key file target.
func replayWrite(t *testing.T, dir, target string, install func(data []byte) []byte, errno syscall.Errno) {
	t.Helper()
	prev := writeKeyFile
	t.Cleanup(func() { writeKeyFile = prev })
	fired := false
	writeKeyFile = func(ctx context.Context, root *os.Root, name string, data []byte) error {
		if name != target || fired {
			return prev(ctx, root, name, data)
		}
		fired = true
		if b := install(data); b != nil {
			putFile(t, dir, name, b, 0o600)
		}
		return writeFailure(filesafe.PhaseRename, &os.LinkError{Op: "rename", Old: "tmp", New: name, Err: errno})
	}
}

func TestOpenCertsCreatesTheRootOnceAndKeepsIt(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t, "https://app.example")
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	root := f.pair(t, rootFileName)
	if c.RootFingerprint() != fingerprint(root.cert.Raw) {
		t.Error("RootFingerprint is not the root file's certificate")
	}
	if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{fingerprint(root.cert.Raw)}) {
		t.Errorf("bundle %x, want the root alone", got)
	}
	leaf := f.pair(t, leafFileName)
	if c.ServingFingerprint() != fingerprint(leaf.cert.Raw) {
		t.Error("ServingFingerprint is not the leaf file's certificate")
	}
	if !c.RootExpiry().Equal(root.cert.NotAfter) {
		t.Errorf("RootExpiry %v, want %v", c.RootExpiry(), root.cert.NotAfter)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c2 := f.mustOpen(t, "https://app.example")
	if c2.RootFingerprint() != c.RootFingerprint() {
		t.Error("a second start created another root")
	}
	if c2.ServingFingerprint() != c.ServingFingerprint() {
		t.Error("a second start re-issued a current leaf")
	}
}

func TestOpenCertsCreationWriteThatTookEffect(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.ENOENT} {
		t.Run(errno.Error(), func(t *testing.T) {
			f := newCertsFixture(t)
			replayRootWrite(t, f.keys, func(data []byte) []byte { return data }, errno)
			c := f.mustOpen(t)
			root := f.pair(t, rootFileName)
			if c.RootFingerprint() != fingerprint(root.cert.Raw) {
				t.Error("the store's root is not the one on disk")
			}
			if got := f.bundleFPs(t); len(got) != 1 || got[0] != c.RootFingerprint() {
				t.Errorf("bundle %x, want the root alone", got)
			}
			if leaf := f.pair(t, leafFileName); leaf.cert.CheckSignatureFrom(root.cert) != nil {
				t.Error("the leaf file is not signed by the root")
			}
			if n := f.logs.count("httpserver: a key file write reported an error after it took effect"); n != 1 {
				t.Errorf("%d Warn lines, want 1:\n%s", n, f.logs)
			}
		})
	}
}

func TestOpenCertsCreationWriteThatInstalledNothing(t *testing.T) {
	f := newCertsFixture(t)
	replayRootWrite(t, f.keys, func([]byte) []byte { return nil }, syscall.EIO)
	if _, err := f.open(t); !errors.Is(err, syscall.EIO) {
		t.Fatalf("OpenCerts: %v, want the rename error", err)
	}
	if f.exists(rootFileName) {
		t.Error("a root file is left behind")
	}
	c := f.mustOpen(t)
	if c.RootFingerprint() != fingerprint(f.pair(t, rootFileName).cert.Raw) {
		t.Error("the next start did not create a root")
	}
}

func TestOpenCertsCreationWriteThatFoundAnotherRoot(t *testing.T) {
	f := newCertsFixture(t)
	other, otherBytes := encodedRoot(t)
	otherFP := fingerprint(other.cert.Raw)
	replayRootWrite(t, f.keys, func([]byte) []byte { return otherBytes }, syscall.EIO)
	_, err := f.open(t)
	rr := refusal(t, err, RootKeyFileMovedAside)
	if rr.Intended == ([sha256.Size]byte{}) || rr.Intended == otherFP {
		t.Errorf("Intended %x, want the minted root's fingerprint", rr.Intended)
	}
	if rr.Found != otherFP {
		t.Errorf("Found %x, want %x", rr.Found, otherFP)
	}
	if want := rootFileName + ".refused-" + hex.EncodeToString(otherFP[:]); rr.Sibling() != want {
		t.Errorf("Sibling %q, want %q", rr.Sibling(), want)
	}
	if !bytes.Equal(f.read(t, rr.Sibling()), otherBytes) {
		t.Error("the moved file's bytes changed")
	}
	if f.exists(rootFileName) {
		t.Error("the surprise is still at the root file's name")
	}
	c := f.mustOpen(t)
	if c.RootFingerprint() == otherFP {
		t.Error("the next start adopted the surprise as its root")
	}
	if slices.Contains(f.bundleFPs(t), otherFP) {
		t.Error("the bundle names the surprise")
	}
}

func TestOpenCertsRefusesAnUnusableRootFile(t *testing.T) {
	_, good := encodedRoot(t)
	for _, tc := range []struct {
		name string
		b    []byte
		mode os.FileMode
	}{
		{name: "garbage", b: []byte("not a pair"), mode: 0o600},
		{name: "group readable", b: good, mode: 0o640},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCertsFixture(t)
			if err := os.Mkdir(f.keys, 0o700); err != nil {
				t.Fatal(err)
			}
			putFile(t, f.keys, rootFileName, tc.b, tc.mode)
			_, err := f.open(t)
			if rr := refusal(t, err, RootFileUnreadable); rr.File() != rootFileName {
				t.Fatalf("OpenCerts: %v, want a refusal naming %s", err, rootFileName)
			}
			if !bytes.Equal(f.read(t, rootFileName), tc.b) {
				t.Error("the root file changed")
			}
			if f.exists(leafFileName) {
				t.Error("a leaf was written under an unusable root")
			}
		})
	}
}

func TestOpenCertsRefusesACandidateWithoutARoot(t *testing.T) {
	f := newCertsFixture(t)
	if err := os.Mkdir(f.keys, 0o700); err != nil {
		t.Fatal(err)
	}
	_, cand := encodedRoot(t)
	putFile(t, f.keys, candidateFileName, cand, 0o600)
	_, err := f.open(t)
	if err == nil {
		t.Fatal("OpenCerts created a root beside a staged candidate")
	}
	if rr := refusal(t, fmt.Errorf("start: %w", err), RootCandidateWithoutRoot); rr.File() != candidateFileName {
		t.Errorf("File() = %q, want %q", rr.File(), candidateFileName)
	}
	if f.exists(rootFileName) {
		t.Error("a root file was created")
	}
}

func TestOpenCertsRefusesItsInputs(t *testing.T) {
	f := newCertsFixture(t)
	a, _ := NewAuthorities(nil, nil)
	for _, tc := range []struct {
		mod  func(*CertConfig)
		a    *Authorities
		name string
	}{
		{name: "fixed name of 65 octets", mod: func(c *CertConfig) { c.FixedName = strings.Repeat("a", 65) }, a: a},
		{name: "fixed name with a trailing dot", mod: func(c *CertConfig) { c.FixedName = "app.test." }, a: a},
		{name: "no trust bundle", mod: func(c *CertConfig) { c.TrustBundleFile = "" }, a: a},
		{name: "no directory", mod: func(c *CertConfig) { c.Dir = "" }, a: a},
		{name: "nil authorities", mod: func(*CertConfig) {}, a: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := f.config()
			tc.mod(&cfg)
			if _, err := openCerts(t.Context(), cfg, tc.a, certOptions{clock: f.clock}); err == nil {
				t.Fatal("OpenCerts accepted it")
			}
			if f.exists(rootFileName) {
				t.Error("a root was created")
			}
		})
	}
}

func TestOpenCertsProjectsTheBundleFromTheRootFiles(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r := c.RootFingerprint()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	cand, candBytes := encodedRoot(t)
	putFile(t, f.keys, candidateFileName, candBytes, 0o600)

	t.Run("a loading candidate follows the root", func(t *testing.T) {
		c := f.mustOpen(t)
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{r, fingerprint(cand.cert.Raw)}) {
			t.Errorf("bundle %x, want R then C", got)
		}
		if !c.Facts().CandidateInvalidSince.IsZero() {
			t.Error("a loading candidate reads as invalid")
		}
		_ = c.Close()
	})
	t.Run("an unloadable candidate leaves the root alone", func(t *testing.T) {
		putFile(t, f.keys, candidateFileName, []byte("corrupt"), 0o600)
		c := f.mustOpen(t)
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{r}) {
			t.Errorf("bundle %x, want R alone", got)
		}
		since := c.Facts().CandidateInvalidSince
		if since.IsZero() || since.Location() != time.UTC || since.Nanosecond() != 0 {
			t.Errorf("CandidateInvalidSince %v, want a UTC whole second", since)
		}
		if !f.exists(candidateFileName) {
			t.Error("the unloadable candidate was removed")
		}
		if err := os.Remove(filepath.Join(f.keys, candidateFileName)); err != nil {
			t.Fatal(err)
		}
		if got := c.Facts().CandidateInvalidSince; !got.IsZero() {
			t.Errorf("CandidateInvalidSince %v after the operator removed the candidate, want zero", got)
		}
		putFile(t, f.keys, candidateFileName, []byte("corrupt"), 0o600)
		_ = c.Close()
	})
	t.Run("a copy of the root is removed", func(t *testing.T) {
		putFile(t, f.keys, candidateFileName, f.read(t, rootFileName), 0o600)
		c := f.mustOpen(t)
		if f.exists(candidateFileName) {
			t.Error("the copy of the live root is still staged")
		}
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{r}) {
			t.Errorf("bundle %x, want R alone", got)
		}
		_ = c.Close()
	})
}

func TestOpenCertsReconcilesTheStoredLeaf(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t, "https://app.example")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	root := f.pair(t, rootFileName)
	a, _ := NewAuthorities([]string{"https://app.example"}, nil)
	other, _ := NewAuthorities([]string{"https://other.example"}, nil)
	stranger, _ := encodedRoot(t)
	issue := func(at time.Time, by *certPair, list *Authorities) []byte {
		p, err := newLeaf(rand.Reader, at, by, "app.test", list)
		if err != nil {
			t.Fatal(err)
		}
		b, err := p.encode()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	now := f.clock.now()
	for _, tc := range []struct {
		name    string
		leaf    []byte
		reissue bool
	}{
		{name: "current", leaf: issue(now, root, a)},
		{name: "absent", reissue: true},
		{name: "unloadable", leaf: []byte("torn"), reissue: true},
		{name: "expired", leaf: issue(now.Add(-50*24*time.Hour), root, a), reissue: true},
		{name: "inside its renewal window", leaf: issue(now.Add(-31*24*time.Hour), root, a), reissue: true},
		{name: "other names", leaf: issue(now, root, other), reissue: true},
		{name: "not signed by the live root", leaf: issue(now, stranger, a), reissue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(filepath.Join(f.keys, leafFileName))
			if tc.leaf != nil {
				putFile(t, f.keys, leafFileName, tc.leaf, 0o600)
			}
			c := f.mustOpen(t, "https://app.example")
			got := f.pair(t, leafFileName)
			if c.ServingFingerprint() != fingerprint(got.cert.Raw) {
				t.Error("the served leaf is not the leaf file's")
			}
			if reissued := !bytes.Equal(f.read(t, leafFileName), tc.leaf); reissued != tc.reissue {
				t.Errorf("re-issued %v, want %v", reissued, tc.reissue)
			}
			if err := got.cert.CheckSignatureFrom(root.cert); err != nil {
				t.Errorf("the served leaf is not signed by the root: %v", err)
			}
			if !slices.Contains(got.cert.DNSNames, "app.example") {
				t.Errorf("the served leaf names %v", got.cert.DNSNames)
			}
			_ = c.Close()
		})
	}
}

func TestCertsCloseStopsTheRenewalLoop(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	root := c.RootFingerprint()
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitStoresStopped(t)
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v, want nil", err)
	}
	called := false
	a, _ := NewAuthorities([]string{"https://app.example"}, nil)
	if err := c.Save(a, func() error { called = true; return nil }); err == nil || called {
		t.Errorf("Save after Close: %v, persist called %v; want an error and no call", err, called)
	}
	if c.RootFingerprint() != root || c.Authorities() == nil {
		t.Error("the readers stopped answering after Close")
	}
	if err := os.RemoveAll(f.dir); err != nil {
		t.Errorf("remove the key directory: %v", err)
	}
}

func TestCertsCloseWaitsForASaveAndTheLoopPublishesNothing(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	due := leafDue(t, c)
	f.clock.waitArmed(t, due)
	entered, release := make(chan struct{}), make(chan struct{})
	saved := make(chan error, 1)
	a, _ := NewAuthorities([]string{"https://app.example"}, nil)
	go func() {
		saved <- c.Save(a, func() error { close(entered); <-release; return nil })
	}()
	<-entered
	f.clock.advanceTo(due)
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	for !c.closing.Load() {
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned %v while a Save held the lock", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-saved; err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
	if c.Authorities() != a {
		t.Error("the Save was not published")
	}
	if n := f.logs.countWith(msgReissued, "reason=renewal_window"); n != 0 {
		t.Errorf("the loop published %d renewals after Close began:\n%s", n, f.logs)
	}
	waitStoresStopped(t)
}

func TestCertsFactsAreUTCWholeSeconds(t *testing.T) {
	f := newCertsFixture(t)
	f.clock = newFakeClock(time.Date(2026, time.March, 1, 13, 0, 0, 123456789, time.FixedZone("x", 3600)))
	c := f.mustOpen(t)
	failLeafWrites(t)
	a, _ := NewAuthorities([]string{"https://app.example"}, nil)
	if err := c.Save(a, func() error { return nil }); err == nil {
		t.Fatal("Save: nil, want the leaf-file error")
	}
	got := c.Facts()
	for name, at := range map[string]time.Time{"LeafFileUnwrittenSince": got.LeafFileUnwrittenSince, "RootNotAfter": got.RootNotAfter} {
		if at.IsZero() || at.Location() != time.UTC || at.Nanosecond() != 0 {
			t.Errorf("%s %v, want a UTC whole second", name, at)
		}
	}
	if got.RootFingerprint != c.RootFingerprint() {
		t.Error("Facts' RootFingerprint is not the live root's")
	}
	if !got.RootFinalWindowSince.IsZero() || !got.ReissueFailedSince.IsZero() || !got.CandidateInvalidSince.IsZero() {
		t.Errorf("Facts %+v raise a condition that does not hold", got)
	}
}

// failLeafWrites makes every leaf-file write fail before its rename.
func failLeafWrites(t *testing.T) {
	t.Helper()
	prev := writeKeyFile
	t.Cleanup(func() { writeKeyFile = prev })
	writeKeyFile = func(ctx context.Context, root *os.Root, name string, data []byte) error {
		if name == leafFileName {
			return writeFailure(filesafe.PhaseTempSync, syscall.ENOSPC)
		}
		return prev(ctx, root, name, data)
	}
}
