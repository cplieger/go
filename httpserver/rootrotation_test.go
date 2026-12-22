//go:build unix

package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const (
	msgStaged    = "httpserver: TLS root staged"
	msgActivated = "httpserver: TLS root activated"
)

// peerChain is the chain a fresh TLS handshake against c is sent, verified
// against the bundle.
func peerChain(t *testing.T, f *certsFixture, c *Certs) []*x509.Certificate {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", c.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.(*tls.Conn).Handshake()
		_ = conn.Close()
	}()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(f.read(t, "../bundle.pem")) {
		t.Fatal("the bundle holds no certificate")
	}
	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS12, Time: f.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	return conn.ConnectionState().PeerCertificates
}

// verifiesUnder reports whether leaf chains to root.
func verifiesUnder(leaf, root *x509.Certificate) bool {
	pool := x509.NewCertPool()
	pool.AddCert(root)
	_, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "localhost", CurrentTime: leaf.NotBefore.Add(2 * time.Hour)})
	return err == nil
}

func failBundleWrites(t *testing.T) {
	t.Helper()
	prev := writeBundle
	t.Cleanup(func() { writeBundle = prev })
	writeBundle = func(context.Context, *bundleDir, []byte, *slog.Logger) error { return syscall.ENOSPC }
}

// stopAfterCommit puts the store in row 5: ActivateRoot(C) writes C over the
// root file and publishes nothing.
func stopAfterCommit(t *testing.T, c *Certs) (r, g [sha256.Size]byte) {
	t.Helper()
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatal(err)
	}
	stopAfterRootCommit = true
	t.Cleanup(func() { stopAfterRootCommit = false })
	g = c.RootFingerprint()
	if err := c.ActivateRoot(cand); err != nil {
		t.Fatal(err)
	}
	stopAfterRootCommit = false
	return cand, g
}

// refusal is err's *RootRefusalError, read with errors.As as an app reads it,
// failing the test unless its Reason is want.
func refusal(t *testing.T, err error, want RootRefusalReason) *RootRefusalError {
	t.Helper()
	rr, ok := errors.AsType[*RootRefusalError](err)
	if !ok {
		t.Fatalf("error %v, want a *RootRefusalError", err)
	}
	if got := rr.Reason(); got != want {
		t.Errorf("Reason() = %v, want %v", got, want)
	}
	return rr
}

// snapshot is every file a refused call must leave as it was.
func snapshot(t *testing.T, f *certsFixture) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range []string{rootFileName, candidateFileName, leafFileName} {
		if b, err := os.ReadFile(filepath.Join(f.keys, name)); err == nil {
			out[name] = b
		}
	}
	b, err := os.ReadFile(f.bundle)
	if err != nil {
		t.Fatal(err)
	}
	out["bundle"] = b
	return out
}

func sameFiles(t *testing.T, f *certsFixture, before map[string][]byte) {
	t.Helper()
	after := snapshot(t, f)
	for name, b := range before {
		if !bytes.Equal(after[name], b) {
			t.Errorf("%s changed", name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("%s was written", name)
		}
	}
}

func TestStageRootStagesBesideTheLiveRoot(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r := c.RootFingerprint()
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatalf("StageRoot: %v", err)
	}
	if got := fingerprint(f.pair(t, candidateFileName).cert.Raw); got != cand || cand == r {
		t.Errorf("StageRoot returned %x, the candidate file holds %x", cand, got)
	}
	if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{r, cand}) {
		t.Errorf("bundle %x, want R then C", got)
	}
	chain := peerChain(t, f, c)
	if sha256.Sum256(chain[1].Raw) != r || c.RootFingerprint() != r {
		t.Error("the live root changed at the stage")
	}
	if verifiesUnder(chain[0], f.pair(t, candidateFileName).cert) {
		t.Error("the served leaf verifies against the candidate")
	}
	if n := f.logs.count(msgStaged); n != 1 {
		t.Errorf("%d staged lines, want 1", n)
	}

	t.Run("a second call returns the same candidate and writes nothing", func(t *testing.T) {
		before := snapshot(t, f)
		bfi, _ := os.Stat(f.bundle)
		again, err := c.StageRoot()
		if err != nil || again != cand {
			t.Fatalf("StageRoot: %x, %v; want %x", again, err, cand)
		}
		sameFiles(t, f, before)
		if afi, _ := os.Stat(f.bundle); !os.SameFile(bfi, afi) {
			t.Error("the bundle was rewritten though it matched")
		}
	})
}

func TestStageRootRepairsAFailedBundleWrite(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	restore := writeBundle
	failBundleWrites(t)
	if _, err := c.StageRoot(); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("StageRoot: %v, want the bundle error", err)
	}
	key := f.read(t, candidateFileName)
	writeBundle = restore
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatalf("StageRoot: %v", err)
	}
	if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{c.RootFingerprint(), cand}) {
		t.Errorf("bundle %x, want R then C", got)
	}
	if !bytes.Equal(f.read(t, candidateFileName), key) {
		t.Error("the second call replaced the staged candidate")
	}
}

func TestRotationRefusesAnUnloadableCandidate(t *testing.T) {
	t.Run("unloadable from the start", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		putFile(t, f.keys, candidateFileName, []byte("corrupt"), 0o600)
		before := snapshot(t, f)
		if _, err := c.StageRoot(); refusal(t, err, RootCandidateUnreadable).File() != candidateFileName {
			t.Errorf("StageRoot: %v, want a refusal naming %s", err, candidateFileName)
		}
		sameFiles(t, f, before)
	})
	t.Run("corrupted after the stage", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		putFile(t, f.keys, candidateFileName, []byte("corrupt"), 0o600)
		before := snapshot(t, f)
		if _, err := c.StageRoot(); refusal(t, err, RootCandidateUnreadable).File() != candidateFileName {
			t.Errorf("StageRoot: %v, want a refusal naming the file", err)
		}
		if err := c.ActivateRoot(cand); refusal(t, err, RootCandidateUnreadable).File() != candidateFileName {
			t.Errorf("ActivateRoot: %v, want a refusal naming the file", err)
		}
		sameFiles(t, f, before)
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{c.RootFingerprint(), cand}) {
			t.Errorf("bundle %x, want R then the candidate still", got)
		}
		if c.Facts().CandidateInvalidSince.IsZero() {
			t.Error("CandidateInvalidSince is zero")
		}
		r := c.RootFingerprint()
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		f.mustOpen(t)
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{r}) {
			t.Errorf("bundle after the restart %x, want R alone", got)
		}
	})
}

func TestStageRootReplacesACopyOfTheRoot(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	putFile(t, f.keys, candidateFileName, f.read(t, rootFileName), 0o600)
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatalf("StageRoot: %v", err)
	}
	if cand == c.RootFingerprint() || fingerprint(f.pair(t, candidateFileName).cert.Raw) != cand {
		t.Error("the copy of the live root was not replaced by a new candidate")
	}
}

func TestStartRemovesAReencodedCopyOfTheRoot(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r := c.RootFingerprint()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	b := f.read(t, rootFileName)
	key, rest := pem.Decode(b)
	cert, _ := pem.Decode(rest)
	reencoded := append(pem.EncodeToMemory(cert), pem.EncodeToMemory(key)...)
	putFile(t, f.keys, candidateFileName, reencoded, 0o600)
	if bytes.Equal(reencoded, b) {
		t.Fatal("the copy is not re-encoded")
	}
	c = f.mustOpen(t)
	if f.exists(candidateFileName) || c.RootFingerprint() != r {
		t.Error("a re-encoded copy of the root was not recognised and removed")
	}
}

func TestStageRootInRow5Refuses(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r, g := stopAfterCommit(t, c)
	before := snapshot(t, f)
	_, err := c.StageRoot()
	if rr := refusal(t, err, RootFileNotLive); rr.RootFile != r || rr.Live != g {
		t.Errorf("refusal carries R %x and G %x, want %x and %x", rr.RootFile, rr.Live, r, g)
	}
	sameFiles(t, f, before)
}

func TestStageRootCommitWriteReadBack(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.ENOENT} {
		t.Run("installed "+errno.Error(), func(t *testing.T) {
			f := newCertsFixture(t)
			c := f.mustOpen(t)
			replayWrite(t, f.keys, candidateFileName, func(d []byte) []byte { return d }, errno)
			cand, err := c.StageRoot()
			if err != nil {
				t.Fatalf("StageRoot: %v", err)
			}
			if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{c.RootFingerprint(), cand}) {
				t.Errorf("bundle %x, want R then C", got)
			}
			if n := f.logs.count("httpserver: a key file write reported an error after it took effect"); n != 1 {
				t.Errorf("%d Warn lines, want 1", n)
			}
		})
	}
	t.Run("installed nothing", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		replayWrite(t, f.keys, candidateFileName, func([]byte) []byte { return nil }, syscall.EIO)
		if _, err := c.StageRoot(); !errors.Is(err, syscall.EIO) {
			t.Fatalf("StageRoot: %v, want the rename error", err)
		}
		if f.exists(candidateFileName) {
			t.Error("a candidate is staged")
		}
	})
	other, otherBytes := encodedRoot(t)
	for _, tc := range []struct {
		name    string
		install []byte
		found   [sha256.Size]byte
	}{
		{name: "another candidate", install: otherBytes, found: fingerprint(other.cert.Raw)},
		{name: "an unloadable file", install: []byte("not a pair")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCertsFixture(t)
			c := f.mustOpen(t)
			bundle := f.read(t, "../bundle.pem")
			replayWrite(t, f.keys, candidateFileName, func([]byte) []byte { return tc.install }, syscall.EIO)
			_, err := c.StageRoot()
			rr := refusal(t, err, RootKeyFileMovedAside)
			if rr.Intended == ([sha256.Size]byte{}) || rr.Found != tc.found || rr.Sibling() == "" {
				t.Errorf("refusal Intended %x Found %x Sibling %q", rr.Intended, rr.Found, rr.Sibling())
			}
			if tc.found == ([sha256.Size]byte{}) && rr.File() != candidateFileName {
				t.Errorf("refusal File %q, want %s", rr.File(), candidateFileName)
			}
			if !bytes.Equal(f.read(t, rr.Sibling()), tc.install) || f.exists(candidateFileName) {
				t.Error("the surprise was not moved aside whole")
			}
			if !bytes.Equal(f.read(t, "../bundle.pem"), bundle) {
				t.Error("the bundle changed")
			}
			cand, err := c.StageRoot()
			if err != nil || cand == tc.found || slices.Contains(f.bundleFPs(t), fingerprint(other.cert.Raw)) {
				t.Errorf("the next StageRoot %x, %v: want a new candidate and no surprise in the bundle", cand, err)
			}
		})
	}
	t.Run("a move that fails", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		prev := renameAside
		t.Cleanup(func() { renameAside = prev })
		renameAside = func(*os.Root, string, string) error { return syscall.EXDEV }
		replayWrite(t, f.keys, candidateFileName, func([]byte) []byte { return otherBytes }, syscall.EIO)
		_, err := c.StageRoot()
		refusal(t, err, RootKeyFileNotMoved)
		if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.EXDEV) {
			t.Errorf("StageRoot: %v, want both errors", err)
		}
		if !bytes.Equal(f.read(t, candidateFileName), otherBytes) {
			t.Error("the surprise is not at its name")
		}
	})
}

func TestActivateRootActivatesTheStagedCandidate(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ActivateRoot(cand); err != nil {
		t.Fatalf("ActivateRoot: %v", err)
	}
	newRoot := f.pair(t, rootFileName)
	if c.RootFingerprint() != cand || fingerprint(newRoot.cert.Raw) != cand {
		t.Error("the candidate is not the live root")
	}
	if f.exists(candidateFileName) {
		t.Error("the candidate root file is still present")
	}
	if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{cand}) {
		t.Errorf("bundle %x, want C alone", got)
	}
	chain := peerChain(t, f, c)
	if sha256.Sum256(chain[1].Raw) != cand || !verifiesUnder(chain[0], newRoot.cert) {
		t.Error("a new handshake is not served a leaf under the new root, then the new root")
	}
	if got := f.pair(t, leafFileName); fingerprint(got.cert.Raw) != c.ServingFingerprint() {
		t.Error("the leaf file is not the served leaf")
	}
	if n := f.logs.count(msgActivated); n != 1 || f.logs.countWith(msgActivated, "final_window_seconds") != 0 {
		t.Errorf("%d activation lines, want 1 with no final_window_seconds outside the window:\n%s", n, f.logs)
	}
	f.clock.waitArmed(t, newRoot.cert.NotAfter.UTC().Add(-rootFinalWindow))
}

func TestActivateRootFailingBeforeTheCommitChangesNothing(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatal(err)
	}
	r := c.RootFingerprint()
	before := snapshot(t, f)
	setRand(t, c, failingReader{})
	if err := c.ActivateRoot(cand); err == nil {
		t.Fatal("ActivateRoot: nil, want the issue error")
	}
	sameFiles(t, f, before)
	if c.RootFingerprint() != r {
		t.Error("the live root changed")
	}
}

func TestActivateRootRollsForwardAfterTheCommit(t *testing.T) {
	t.Run("the leaf file", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		restore := writeKeyFile
		failLeafWrites(t)
		if err := c.ActivateRoot(cand); err == nil {
			t.Fatal("ActivateRoot: nil, want the leaf-file error")
		}
		if c.RootFingerprint() != cand || c.Facts().LeafFileUnwrittenSince.IsZero() {
			t.Error("the new root is not live with the leaf-file condition raised")
		}
		writeKeyFile = restore
		if err := c.ActivateRoot(cand); err != nil {
			t.Fatalf("the repair: %v", err)
		}
		leaf, root := f.pair(t, leafFileName), f.pair(t, rootFileName)
		if !verifiesUnder(leaf.cert, root.cert) || f.exists(candidateFileName) || !c.Facts().LeafFileUnwrittenSince.IsZero() {
			t.Error("the repair left the leaf file, the candidate or the condition")
		}
	})
	t.Run("the bundle", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		restore := writeBundle
		failBundleWrites(t)
		if err := c.ActivateRoot(cand); !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("ActivateRoot: %v, want the bundle error", err)
		}
		writeBundle = restore
		fp := c.ServingFingerprint()
		if err := c.ActivateRoot(cand); err != nil {
			t.Fatalf("the repair: %v", err)
		}
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{cand}) || f.exists(candidateFileName) {
			t.Errorf("bundle %x and candidate present %v, want C alone and none", got, f.exists(candidateFileName))
		}
		if c.ServingFingerprint() != fp {
			t.Error("the repair issued a new leaf")
		}
		f.clock.waitArmed(t, c.RootExpiry().UTC().Add(-rootFinalWindow))
		if n := f.logs.count(msgActivated); n != 1 {
			t.Errorf("%d activation lines, want 1", n)
		}
		if n := f.logs.count(msgFinalWindow); n != 0 {
			t.Errorf("%d warning transitions, want 0", n)
		}
	})
	t.Run("a restart", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		restoreKey, restoreBundle := writeKeyFile, writeBundle
		failLeafWrites(t)
		failBundleWrites(t)
		_ = c.ActivateRoot(cand)
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		writeKeyFile, writeBundle = restoreKey, restoreBundle
		c = f.mustOpen(t)
		leaf, root := f.pair(t, leafFileName), f.pair(t, rootFileName)
		if c.RootFingerprint() != cand || !verifiesUnder(leaf.cert, root.cert) || f.exists(candidateFileName) {
			t.Error("the restart did not finish the activation")
		}
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{cand}) {
			t.Errorf("bundle %x, want C alone", got)
		}
	})
}

func TestActivateRootRefusesAFingerprintNotStaged(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r := c.RootFingerprint()
	stranger := sha256.Sum256([]byte("stranger"))

	t.Run("no candidate staged", func(t *testing.T) {
		before := snapshot(t, f)
		rr := refusal(t, c.ActivateRoot(stranger), RootFingerprintUnknown)
		if rr.RootFile != r || rr.Given != stranger {
			t.Errorf("refusal carries R %x and x %x", rr.RootFile, rr.Given)
		}
		sameFiles(t, f, before)
	})
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatal(err)
	}
	for name, x := range map[string][sha256.Size]byte{"the live root": r, "neither": stranger} {
		t.Run(name+" while a candidate is staged", func(t *testing.T) {
			before := snapshot(t, f)
			rr := refusal(t, c.ActivateRoot(x), RootFingerprintNotStaged)
			if rr.Candidate != cand || rr.Given != x {
				t.Errorf("refusal carries C %x and x %x", rr.Candidate, rr.Given)
			}
			sameFiles(t, f, before)
			if c.RootFingerprint() != r {
				t.Error("the live root changed")
			}
		})
	}
}

func TestActivateRootInRow5Repairs(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r, _ := stopAfterCommit(t, c)
	stranger := sha256.Sum256([]byte("stranger"))
	if rr := refusal(t, c.ActivateRoot(stranger), RootFileNotLive); rr.RootFile != r || rr.Given != stranger {
		t.Errorf("refusal carries R %x and x %x", rr.RootFile, rr.Given)
	}
	if err := c.ActivateRoot(r); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	root := f.pair(t, rootFileName)
	if c.RootFingerprint() != r || !verifiesUnder(liveLeaf(t, c), root.cert) {
		t.Error("the live generation is not the root file's")
	}
	f.clock.waitArmed(t, root.cert.NotAfter.UTC().Add(-rootFinalWindow))
	if n := f.logs.count(msgActivated); n != 1 {
		t.Errorf("%d activation lines, want 1", n)
	}
}

func TestRotationInRow6Refuses(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	r, g := stopAfterCommit(t, c)
	second, secondBytes := encodedRoot(t)
	putFile(t, f.keys, candidateFileName, secondBytes, 0o600)
	before := snapshot(t, f)
	if _, err := c.StageRoot(); refusal(t, err, RootStatesDisagree).Live != g {
		t.Errorf("StageRoot: %v, want a refusal carrying G", err)
	}
	c2 := fingerprint(second.cert.Raw)
	rr := refusal(t, c.ActivateRoot(c2), RootStatesDisagree)
	if rr.RootFile != r || rr.Live != g || rr.Candidate != c2 || rr.Given != c2 {
		t.Errorf("refusal R %x G %x C %x x %x", rr.RootFile, rr.Live, rr.Candidate, rr.Given)
	}
	sameFiles(t, f, before)
}

func TestActivateRootCommitWriteReadBack(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.ENOENT} {
		t.Run("installed "+errno.Error(), func(t *testing.T) {
			f := newCertsFixture(t)
			c := f.mustOpen(t)
			cand, err := c.StageRoot()
			if err != nil {
				t.Fatal(err)
			}
			replayRootWrite(t, f.keys, func(d []byte) []byte { return d }, errno)
			if err := c.ActivateRoot(cand); err != nil {
				t.Fatalf("ActivateRoot: %v", err)
			}
			if c.RootFingerprint() != cand || !verifiesUnder(liveLeaf(t, c), f.pair(t, rootFileName).cert) || f.exists(candidateFileName) {
				t.Error("the activation did not complete")
			}
			if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{cand}) {
				t.Errorf("bundle %x, want C alone", got)
			}
			if n := f.logs.count("httpserver: a key file write reported an error after it took effect"); n != 1 {
				t.Errorf("%d Warn lines, want 1", n)
			}
		})
	}
	t.Run("left the old root", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		r := c.RootFingerprint()
		replayRootWrite(t, f.keys, func([]byte) []byte { return nil }, syscall.EIO)
		if err := c.ActivateRoot(cand); !errors.Is(err, syscall.EIO) {
			t.Fatalf("ActivateRoot: %v, want the rename error", err)
		}
		if c.RootFingerprint() != r || !f.exists(candidateFileName) {
			t.Error("the old root is not live with the candidate staged")
		}
	})
	t.Run("left no root file", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		g := c.RootFingerprint()
		replayRootWrite(t, f.keys, func([]byte) []byte {
			_ = os.Remove(filepath.Join(f.keys, rootFileName))
			return nil
		}, syscall.EIO)
		if err := c.ActivateRoot(cand); !errors.Is(err, syscall.EIO) {
			t.Fatalf("ActivateRoot: %v, want the rename error", err)
		}
		if c.RootFingerprint() != g {
			t.Error("the live generation changed")
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := f.open(t); err == nil {
			t.Error("a restart served with no root file beside a candidate")
		}
	})
	t.Run("left a third root", func(t *testing.T) {
		f := newCertsFixture(t)
		c := f.mustOpen(t)
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		r := c.RootFingerprint()
		third, thirdBytes := encodedRoot(t)
		replayRootWrite(t, f.keys, func([]byte) []byte { return thirdBytes }, syscall.EIO)
		rr := refusal(t, c.ActivateRoot(cand), RootKeyFileMovedAside)
		found := fingerprint(third.cert.Raw)
		if rr.RootFile != r || rr.Intended != cand || rr.Found != found {
			t.Errorf("refusal R %x Intended %x Found %x", rr.RootFile, rr.Intended, rr.Found)
		}
		if want := rootFileName + ".refused-" + hex.EncodeToString(found[:]); rr.Sibling() != want || !bytes.Equal(f.read(t, want), thirdBytes) {
			t.Errorf("the surprise was not moved whole to %s", want)
		}
		if c.RootFingerprint() != r {
			t.Error("the live generation changed")
		}
		if err := c.ActivateRoot(cand); refusal(t, err, RootFileUnreadable).File() != rootFileName {
			t.Errorf("a second ActivateRoot: %v, want a refusal naming the root file", err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := f.open(t); err == nil {
			t.Error("a restart served under no root file")
		}
	})
}

func TestRotationInsideTheFinalWindow(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	old := c.RootExpiry()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	f.clock = newFakeClock(old.Add(-30 * 24 * time.Hour))
	c = f.mustOpen(t)
	if !c.RootFinalWindow() || f.logs.count(msgFinalWindow) != 1 {
		t.Fatal("the start inside the window made no warning transition")
	}
	r := c.RootFingerprint()

	t.Run("a repair makes no second transition", func(t *testing.T) {
		if err := c.ActivateRoot(r); err != nil {
			t.Fatalf("ActivateRoot(R): %v", err)
		}
		if !c.RootFinalWindow() || f.logs.count(msgFinalWindow) != 1 || f.logs.count(msgActivated) != 0 {
			t.Error("a same-root repair re-armed the root deadline")
		}
	})
	t.Run("the worked rotation", func(t *testing.T) {
		cand, err := c.StageRoot()
		if err != nil {
			t.Fatal(err)
		}
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{r, cand}) {
			t.Errorf("bundle %x, want R then C", got)
		}
		if err := c.ActivateRoot(cand); err != nil {
			t.Fatalf("ActivateRoot: %v", err)
		}
		if c.RootFinalWindow() {
			t.Error("RootFinalWindow is true right after the activation")
		}
		if !c.Facts().RootFinalWindowSince.IsZero() {
			t.Error("RootFinalWindowSince is set right after the activation")
		}
		if got := f.bundleFPs(t); !slices.Equal(got, [][sha256.Size]byte{cand}) || f.exists(candidateFileName) {
			t.Errorf("bundle %x, want C alone and no candidate", got)
		}
		seconds := int64(rootFinalWindow/time.Second) - 30*24*3600
		if n := f.logs.countWith(msgActivated, "final_window_seconds="+strconv.FormatInt(seconds, 10)); n != 1 {
			t.Errorf("no activation line with final_window_seconds=%d:\n%s", seconds, f.logs)
		}
	})
}

func TestRotationBeforeTheFinalWindowLeavesNoOldDeadline(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	oldOpens := c.RootExpiry().UTC().Add(-rootFinalWindow)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	f.clock = newFakeClock(fixtureStart.Add(365 * 24 * time.Hour))
	c = f.mustOpen(t)
	cand, err := c.StageRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ActivateRoot(cand); err != nil {
		t.Fatal(err)
	}
	newOpens := c.RootExpiry().UTC().Add(-rootFinalWindow)
	f.clock.waitArmed(t, newOpens)
	f.clock.advanceTo(oldOpens.Add(time.Second))
	f.clock.waitArmed(t, oldOpens.Add(time.Second).Add(leafLifetime-leafRenewWindow))
	if n := f.logs.count(msgFinalWindow); n != 0 || c.RootFinalWindow() {
		t.Errorf("%d warning transitions past the old root's window, want 0", n)
	}
}

func TestRotationAfterClose(t *testing.T) {
	f := newCertsFixture(t)
	c, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	r := c.RootFingerprint()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StageRoot(); err == nil {
		t.Error("StageRoot after Close: nil")
	}
	if err := c.ActivateRoot(r); err == nil {
		t.Error("ActivateRoot after Close: nil")
	}
	if f.exists(candidateFileName) {
		t.Error("a candidate was written after Close")
	}
}
