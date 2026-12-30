package httpserver

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// errClosed is every Certs and TrustedProxies mutator's answer once Close
// has been called, so one errors.Is serves both.
var errClosed = errors.New("httpserver: Close has been called")

// CertConfig is where OpenCerts keeps the local root and the serving
// certificate, and the name every serving certificate carries.
type CertConfig struct {
	// Logger receives the store's log lines and those of the filesafe calls
	// it makes; nil means slog.Default.
	Logger *slog.Logger
	// Dir is the private directory holding the key files, an absolute path,
	// used cleaned, created at 0700 when absent.
	Dir string
	// TrustBundleFile is where the public trust bundle is written, as PEM
	// asked for at 0644. Its directory is created at 0755 when absent, but
	// never that directory's parent. It never names a key file in Dir.
	TrustBundleFile string
	// FixedName is the DNS name every serving certificate carries, at most
	// 64 bytes; docs/listener.md gives its grammar.
	FixedName string
	// Files is a certificate from outside, which another program renews. Browsers that ask
	// for a name in it get it, and every other the store's own. A pair that cannot be used
	// is a condition and never stops the start. [Certs.UseFiles] changes it.
	Files CertFiles
}

// CertFacts are the store's condition facts. Every instant is UTC, whole
// seconds, and a zero one means its condition does not hold.
type CertFacts struct {
	// ReissueFailedSince is the first failure of the current run of failed
	// re-issues.
	ReissueFailedSince time.Time
	// LeafFileUnwrittenSince is when the serving certificate file was first
	// left unwritten after a publication.
	LeafFileUnwrittenSince time.Time
	// CandidateInvalidSince is when the store first found the candidate root
	// file not loading.
	CandidateInvalidSince time.Time
	// RootFinalWindowSince is the root's NotAfter minus 90 days while
	// RootFinalWindow is true.
	RootFinalWindowSince time.Time
	// RootNotAfter is the live root's NotAfter.
	RootNotAfter time.Time
	// FilesFailedSince is when the certificate from outside was first found unusable, and
	// FilesError says why. The last good one stays in use until it runs out.
	FilesFailedSince time.Time
	FilesError       *CertFilesError
	// FilesNotAfter is the end of the certificate from outside that is in use.
	FilesNotAfter time.Time
	// FilesExpiringSince is the beginning of the last fifth of its life, at most 30 days,
	// once that has begun and nobody has renewed it. It stays when the certificate has run out.
	FilesExpiringSince time.Time
	// RootFingerprint is the live root's certificate fingerprint.
	RootFingerprint [sha256.Size]byte
}

// generation is one authority list with the leaf issued for it, the root
// that signed it and each registered gate built for it. It is never modified
// once stored, so a handshake or request that loaded it keeps a whole one.
type generation struct {
	auth    *Authorities
	root    *certPair
	leaf    *certPair
	tlsCert *tls.Certificate
	gates   []http.Handler
}

func newGeneration(a *Authorities, root, leaf *certPair, gates []http.Handler) *generation {
	return &generation{auth: a, root: root, leaf: leaf, gates: gates, tlsCert: &tls.Certificate{
		// RFC 8446 section 4.4.2: the sender's certificate first, then the
		// one certifying it.
		Certificate: [][]byte{leaf.cert.Raw, root.cert.Raw},
		PrivateKey:  leaf.key,
		Leaf:        leaf.cert,
	}}
}

// gate is the handler the i-th registered gate built for this generation.
func (g *generation) gate(i int) http.Handler { return g.gates[i] }

// gateBuilder builds a registered gate's handler for an authority list.
type gateBuilder func(*Authorities) (http.Handler, error)

// certClock is the renewal loop's time; tests drive a fake one.
type certClock interface {
	now() time.Time
	timer(at time.Time) (fired <-chan time.Time, stop func() bool)
}

type realClock struct{}

func (realClock) now() time.Time { return time.Now() }

func (realClock) timer(at time.Time) (fired <-chan time.Time, stop func() bool) {
	t := time.NewTimer(time.Until(at))
	return t.C, t.Stop
}

type certOptions struct {
	clock certClock
	// read reads the files of a certificate from outside, nil for readCertFiles.
	read readPairFunc
}

type readPairFunc func(ctx context.Context, f CertFiles, now time.Time) (*tls.Certificate, *filesafe.Reach, error)

// standing is a failure that lasts until a later attempt succeeds.
type standing struct {
	since time.Time
	class string
}

// Certs holds the local root and the live generation every TLS handshake,
// Host check, redirect and cross-origin check reads. Its methods are safe for
// concurrent use.
type Certs struct {
	facts struct {
		candidateInvalid  time.Time
		filesSince        time.Time
		filesErr          *CertFilesError
		reissue, leafFile standing
	}
	retryAt   time.Time
	closeErr  error
	rand      io.Reader
	clock     certClock
	gen       atomic.Pointer[generation]
	files     atomic.Pointer[tls.Certificate] // from outside, nil for none
	outside   outsideCert
	hanging   hangingRead // the renewal loop's alone
	readPair  readPairFunc
	logger    *slog.Logger
	done      chan struct{}
	cancel    context.CancelFunc
	dir       *keyDir
	rearm     chan struct{}
	bundle    *bundleDir
	fixedName string
	builders  []gateBuilder
	closeOnce sync.Once
	// mu is the save lock: every Save, renewal, rotation and registration
	// holds it for its whole run, and only under it do rand, retryAt,
	// builders and windowMarked change.
	mu           sync.Mutex
	factsMu      sync.Mutex
	closing      atomic.Bool
	windowMarked bool
}

// OpenCerts loads the local root from c.Dir, creating it only when no root
// file exists, brings the trust bundle and the serving certificate up to date
// for a, and starts the renewal loop, which runs until ctx ends or Close. It
// binds nothing. A root file that does not load, a candidate root file with
// no root file and a creation write that found another file are each a
// *RootRefusalError.
func OpenCerts(ctx context.Context, c CertConfig, a *Authorities) (*Certs, error) {
	return openCerts(ctx, c, a, certOptions{clock: realClock{}})
}

func openCerts(ctx context.Context, cfg CertConfig, a *Authorities, o certOptions) (*Certs, error) {
	switch {
	case a == nil:
		return nil, errors.New("httpserver: OpenCerts needs an authority list")
	case !validFixedName(cfg.FixedName):
		return nil, errors.New("httpserver: CertConfig.FixedName is not an ASCII LDH name of at most 64 octets")
	case cfg.Dir == "":
		return nil, errors.New("httpserver: CertConfig.Dir is empty")
	case cfg.TrustBundleFile == "":
		return nil, errors.New("httpserver: CertConfig.TrustBundleFile is empty")
	}
	logger := orDefault(cfg.Logger)
	root, err := openKeyRoot(cfg.Dir, logger)
	if err != nil {
		return nil, err
	}
	bundle, err := openBundle(root, cfg.TrustBundleFile)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	c := &Certs{
		clock: o.clock, rand: cryptorand.Reader, logger: logger, bundle: bundle, fixedName: cfg.FixedName,
		dir: &keyDir{root: root, logger: logger}, done: make(chan struct{}), rearm: make(chan struct{}, 1),
		readPair: readCertFiles,
	}
	if o.read != nil {
		c.readPair = o.read
	}
	if err := c.start(ctx, a); err != nil {
		_ = root.Close()
		_ = bundle.root.Close()
		return nil, err
	}
	c.startFiles(ctx, cfg.Files)
	loopCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	go c.run(loopCtx)
	return c, nil
}

// openKeyRoot makes or finds dir, answers it as the root the store uses and logs who
// else can reach it.
func openKeyRoot(dir string, logger *slog.Logger) (*os.Root, error) {
	root, reach, err := filesafe.OpenPrivateDir(dir)
	if err != nil {
		return nil, fmt.Errorf("httpserver: CertConfig.Dir: %w", err)
	}
	if reach != nil {
		logger.Warn("httpserver: others can reach the folder of the certificate keys", "reach", reach.String())
	}
	return root, nil
}

// openDirRoot opens dir through dir with a trailing separator, which the
// kernel resolves only to a directory: a FIFO put at dir answers ENOTDIR at
// once, where os.OpenRoot(dir), which opens with neither O_DIRECTORY nor
// O_NONBLOCK, would wait for a writer.
func openDirRoot(dir string) (*os.Root, error) {
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return os.OpenRoot(dir)
}

// start builds the first generation from the key files: the creation when
// there is no root, the bundle projection, then the leaf, re-issued unless
// the stored one is current.
func (c *Certs) start(ctx context.Context, a *Authorities) error {
	now := c.clock.now()
	st := c.dir.readState(ctx)
	switch {
	case st.rootErr != nil:
		return &RootRefusalError{file: new(rootFileName), cause: holdCause(st.rootErr), reason: RootFileUnreadable}
	case st.rootAbsent && st.candidate != candidateAbsent:
		return &RootRefusalError{file: new(candidateFileName), reason: RootCandidateWithoutRoot}
	case st.rootAbsent:
		r, err := newRoot(c.rand, now, c.fixedName)
		if err != nil {
			return err
		}
		if err := c.dir.commit(ctx, rootFileName, r, nil); err != nil {
			return err
		}
		st.root, st.rootFP = r, fingerprint(r.cert.Raw)
	}
	c.startCandidate(&st, now)
	if err := c.projectBundle(ctx, &st); err != nil {
		return err
	}
	leaf, err := c.startLeaf(ctx, st.root, a, now)
	if err != nil {
		return err
	}
	c.gen.Store(newGeneration(a, st.root, leaf, nil))
	c.checkFinalWindow()
	return nil
}

// startCandidate records an unloadable candidate and removes one that is a
// copy of the root.
func (c *Certs) startCandidate(st *rootState, now time.Time) {
	switch {
	case st.candidate == candidateUnreadable:
		c.facts.candidateInvalid = utcSecond(now)
	case st.candidate == candidateLoads && st.candFP == st.rootFP:
		if err := filesafe.RemoveFileInRoot(c.dir.root, candidateFileName); err != nil {
			c.logger.Warn("httpserver: a copy of the live root left as the candidate root file could not be removed",
				"file", candidateFileName, "error", err)
		}
		st.candidate = candidateAbsent
	}
}

// startLeaf is the stored leaf when it is current, else a new one written
// to the leaf file.
func (c *Certs) startLeaf(ctx context.Context, root *certPair, a *Authorities, now time.Time) (*certPair, error) {
	if leaf, err := c.dir.load(ctx, leafFileName); err == nil && leafCurrent(leaf, root, c.fixedName, a, now) {
		return leaf, nil
	}
	leaf, err := newLeaf(c.rand, now, root, c.fixedName, a)
	if err != nil {
		return nil, err
	}
	if err := c.dir.writeLeaf(ctx, leaf); err != nil {
		return nil, err
	}
	c.logger.Info(msgReissued, "reason", "start")
	return leaf, nil
}

// leafCurrent reports whether a stored leaf can be served as it is: signed
// by root, valid now and before its renewal window, and naming exactly what
// a leaf issued for a names.
func leafCurrent(leaf, root *certPair, fixedName string, a *Authorities, now time.Time) bool {
	lc := leaf.cert
	if lc.CheckSignatureFrom(root.cert) != nil || now.Before(lc.NotBefore) || !now.Before(lc.NotAfter.Add(-leafRenewWindow)) {
		return false
	}
	names, addrs := leafSANs(fixedName, a)
	return slices.Equal(names, lc.DNSNames) && slices.EqualFunc(addrs, lc.IPAddresses, func(want netip.Addr, ip net.IP) bool {
		got, ok := netip.AddrFromSlice(ip)
		return ok && got.Unmap() == want
	})
}

// TLSConfig is a fresh config for the HTTPS listener: HTTP/2 then HTTP/1.1,
// no session tickets, and on every handshake the certificate from outside for a
// name in it, else the live generation's leaf and root.
func (c *Certs) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS12,
		NextProtos:             []string{"h2", "http/1.1"},
		SessionTicketsDisabled: true,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if pair := c.fromOutside(hello); pair != nil {
				return pair, nil
			}
			return c.gen.Load().tlsCert, nil
		},
	}
}

// Authorities is the live authority list.
func (c *Certs) Authorities() *Authorities { return c.gen.Load().auth }

// RootFingerprint is the SHA-256 of the live root certificate's DER.
func (c *Certs) RootFingerprint() [sha256.Size]byte { return fingerprint(c.gen.Load().root.cert.Raw) }

// ServingFingerprint is the SHA-256 of the DER of the store's own serving
// certificate that a new connection receives now, not of one from outside.
func (c *Certs) ServingFingerprint() [sha256.Size]byte {
	return fingerprint(c.gen.Load().leaf.cert.Raw)
}

// RootExpiry is the live root's NotAfter.
func (c *Certs) RootExpiry() time.Time { return c.gen.Load().root.cert.NotAfter }

// RootFinalWindow reports whether the live root is inside the last 90 days
// before its NotAfter, computed on each call.
func (c *Certs) RootFinalWindow() bool {
	return !c.clock.now().Before(finalWindowOpens(c.gen.Load().root))
}

// Facts reads the store's condition facts as they are now.
func (c *Certs) Facts() CertFacts {
	g := c.gen.Load()
	c.factsMu.Lock()
	// The operator removing the candidate by hand ends its condition.
	if _, err := c.dir.root.Lstat(candidateFileName); errors.Is(err, fs.ErrNotExist) {
		c.facts.candidateInvalid = time.Time{}
	}
	f := CertFacts{
		ReissueFailedSince:     c.facts.reissue.since,
		LeafFileUnwrittenSince: c.facts.leafFile.since,
		CandidateInvalidSince:  c.facts.candidateInvalid,
		FilesFailedSince:       c.facts.filesSince,
		FilesError:             c.facts.filesErr,
	}
	c.factsMu.Unlock()
	if pair := c.files.Load(); pair != nil {
		f.FilesNotAfter = pair.Leaf.NotAfter.UTC()
		if opens := filesExpiring(pair.Leaf); !c.clock.now().Before(opens) {
			f.FilesExpiringSince = utcSecond(opens)
		}
	}
	f.RootNotAfter = g.root.cert.NotAfter.UTC()
	f.RootFingerprint = fingerprint(g.root.cert.Raw)
	if opens := finalWindowOpens(g.root); !c.clock.now().Before(opens) {
		f.RootFinalWindowSince = opens
	}
	return f
}

// Close stops the renewal loop and returns once it has, after any Save,
// renewal or rotation in flight finishes. Every mutator then returns an error
// and the readers keep answering from the last generation. A second Close
// returns nil.
func (c *Certs) Close() error {
	first := false
	c.closeOnce.Do(func() {
		first = true
		c.closing.Store(true)
		c.mu.Lock()
		c.cancel()
		c.mu.Unlock()
		// Waited for outside the lock, which the loop takes on every wake-up.
		<-c.done
		c.closeErr = errors.Join(c.dir.root.Close(), c.bundle.root.Close())
	})
	if first {
		return c.closeErr
	}
	return nil
}

func finalWindowOpens(root *certPair) time.Time {
	return root.cert.NotAfter.UTC().Add(-rootFinalWindow)
}

func utcSecond(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }
