package httpserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

const (
	// filesEvery is how often the files of a certificate from outside are read. They are
	// read whole each time: a mounted folder often tells of no change, and a link that now
	// leads elsewhere is seen this way too.
	filesEvery = time.Minute
	// filesReadTime bounds one reading, since a share can keep a read waiting for ever.
	filesReadTime = 10 * time.Second
	// maxCertFile is far more than a chain of certificates takes.
	maxCertFile = 1 << 20

	msgFilesUsed      = "httpserver: a certificate from outside is in use"
	msgFilesFailing   = "httpserver: the certificate from outside cannot be used"
	msgFilesOK        = "httpserver: the certificate from outside can be used again"
	msgFilesReachable = "httpserver: everybody on this machine can read the key of the certificate from outside"
)

// CertFiles names a certificate and its key that another program renews, such as certbot's
// fullchain.pem and privkey.pem, by their full paths. Each may be a link. The zero value
// names none.
type CertFiles struct {
	// Certificate is the PEM file with the certificate, then those that certify it.
	Certificate string
	// Key is the PEM file with the certificate's private key.
	Key string
}

// CertFilesReason says why a pair of [CertFiles] cannot be used.
type CertFilesReason string

// String returns the reason as a log line and a field's code show it.
func (r CertFilesReason) String() string { return string(r) }

// The reasons. The set only grows.
const (
	// CertFilesHalf is one of the two paths without the other.
	CertFilesHalf CertFilesReason = "half"
	// CertFilesBadPath is no full path, or one with a ".." in it.
	CertFilesBadPath CertFilesReason = "bad_path"
	// CertFilesMissing is a file that is not there.
	CertFilesMissing CertFilesReason = "missing"
	// CertFilesLinkBroken is a link that leads nowhere, as certbot's does when only its
	// folder "live" is mounted. Target says what is missing.
	CertFilesLinkBroken CertFilesReason = "link_broken"
	// CertFilesUnreadable is a file that the app may not read, that is no file or far too
	// large, or that a share did not hand out in time.
	CertFilesUnreadable CertFilesReason = "unreadable"
	// CertFilesMalformed is a file without a certificate, or without a key, in PEM. A key
	// with a password is one that cannot be used.
	CertFilesMalformed CertFilesReason = "malformed"
	// CertFilesMismatch is a key that belongs to another certificate.
	CertFilesMismatch CertFilesReason = "mismatch"
	// CertFilesExpired is a certificate that has run out.
	CertFilesExpired CertFilesReason = "expired"
	// CertFilesNotYetValid is a certificate whose time has not begun.
	CertFilesNotYetValid CertFilesReason = "not_yet_valid"
	// CertFilesNoHostName is a certificate that names no host, so no browser would get it.
	CertFilesNoHostName CertFilesReason = "no_host_name"
)

// The values of [CertFilesError.File].
const (
	CertFileCertificate = "certificate"
	CertFileKey         = "key"
)

// CertFilesError is why a pair of [CertFiles] cannot be used. It names no path but Target.
type CertFilesError struct {
	cause  *causeHolder
	Reason CertFilesReason
	// File is the file the reason is about, CertFileCertificate or CertFileKey.
	File string
	// Target is what is missing on the way of a link, for CertFilesLinkBroken.
	Target string
}

// Error returns the file and the reason.
func (e *CertFilesError) Error() string {
	return "httpserver: the " + e.File + " file cannot be used: " + e.Reason.String()
}

// Unwrap returns the read's own error, nil when the content is what is wrong.
func (e *CertFilesError) Unwrap() error { return e.cause.unwrap() }

func filesError(file string, why CertFilesReason) *CertFilesError {
	return &CertFilesError{File: file, Reason: why}
}

// readCertFiles reads the pair that f names and judges it at now.
func readCertFiles(ctx context.Context, f CertFiles, now time.Time) (*tls.Certificate, *filesafe.Reach, error) {
	switch {
	case f.Certificate == "":
		return nil, nil, filesError(CertFileCertificate, CertFilesHalf)
	case f.Key == "":
		return nil, nil, filesError(CertFileKey, CertFilesHalf)
	}
	certPEM, _, err := readCertFile(ctx, CertFileCertificate, f.Certificate)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, reach, err := readCertFile(ctx, CertFileKey, f.Key)
	if err != nil {
		return nil, nil, err
	}
	leaf, err := parseChain(certPEM)
	if err != nil {
		return nil, nil, filesError(CertFileCertificate, CertFilesMalformed)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	switch {
	case err != nil && strings.Contains(err.Error(), "does not match"):
		return nil, nil, filesError(CertFileKey, CertFilesMismatch)
	case err != nil:
		return nil, nil, filesError(CertFileKey, CertFilesMalformed)
	case !now.Before(leaf.NotAfter):
		return nil, nil, filesError(CertFileCertificate, CertFilesExpired)
	case now.Before(leaf.NotBefore):
		return nil, nil, filesError(CertFileCertificate, CertFilesNotYetValid)
	case len(leaf.DNSNames) == 0:
		return nil, nil, filesError(CertFileCertificate, CertFilesNoHostName)
	}
	pair.Leaf = leaf
	return &pair, reach, nil
}

func readCertFile(ctx context.Context, file, path string) ([]byte, *filesafe.Reach, error) {
	b, reach, err := filesafe.ReadPrivate(ctx, path, maxCertFile, filesafe.WithAnyOwner())
	if err == nil {
		return b, reach, nil
	}
	e := &CertFilesError{File: file, Reason: CertFilesUnreadable, cause: holdCause(err)}
	link, broken := errors.AsType[*filesafe.BrokenLinkError](err)
	switch {
	case broken:
		e.Reason, e.Target = CertFilesLinkBroken, link.Target()
	case errors.Is(err, filesafe.ErrUnsafePath):
		e.Reason = CertFilesBadPath
	case errors.Is(err, fs.ErrNotExist):
		e.Reason = CertFilesMissing
	}
	return nil, nil, e
}

// parseChain returns the first certificate in b, once every one in it has parsed: a browser
// gets them all. pem.Decode passes over a block that is broken, so they are counted too.
func parseChain(b []byte) (leaf *x509.Certificate, err error) {
	missing := bytes.Count(b, []byte("-----BEGIN "+pemCertificate+"-----"))
	for {
		block, rest := pem.Decode(b)
		if block == nil {
			break
		}
		b = rest
		if block.Type != pemCertificate {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		if leaf == nil {
			leaf = c
		}
		missing--
	}
	if leaf == nil || missing > 0 {
		return nil, errors.New("httpserver: a certificate is missing or broken in PEM")
	}
	return leaf, nil
}

// foundFiles is what one reading of the files gave.
type foundFiles struct {
	pair  *tls.Certificate
	reach *filesafe.Reach
	err   error
}

// startRead reads f on its own, since a share can keep a read waiting for ever.
func (c *Certs) startRead(ctx context.Context, f CertFiles) <-chan foundFiles {
	done := make(chan foundFiles, 1)
	go func() {
		var found foundFiles
		found.pair, found.reach, found.err = c.readPair(ctx, f, c.clock.now())
		done <- found
	}()
	return done
}

// waitRead is what a reading gives within filesReadTime. ok is false for one that is
// not over by then.
func waitRead(ctx context.Context, done <-chan foundFiles) (found foundFiles, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, filesReadTime)
	defer cancel()
	select {
	case found = <-done:
		return found, true
	case <-ctx.Done():
		return tooLate(ctx.Err()), false
	}
}

func tooLate(err error) foundFiles {
	return foundFiles{err: &CertFilesError{File: CertFileCertificate, Reason: CertFilesUnreadable, cause: holdCause(err)}}
}

// outsideCert is the store's part for a certificate from outside. The save lock guards
// every field but live and what the facts read.
type outsideCert struct {
	files CertFiles
	// version counts the calls of UseFiles, so that a look that began before one is
	// dropped.
	version int
	// lookAt is when the files are read next, zero without files.
	lookAt time.Time
	// again is set after a look that failed. certbot changes its two links one after the
	// other, so a fault counts when a second look finds it.
	again bool
	// open is set while everybody on the machine can read the key.
	open bool
}

// hangingRead is a reading that was not over in time. Until it is, a look begins no other
// for the same files, so that a share that hangs costs one goroutine. What it
// gives in the end is old, and nobody takes it.
type hangingRead struct {
	done    <-chan foundFiles
	version int
}

// UseFiles makes f the certificate from outside: it reads and judges the pair, calls
// persist, and uses the pair once persist returns nil. Browsers that ask for a name in it
// get it from the next connection on. The zero f goes back to the store's own certificate
// alone. A pair that cannot be used is a [*CertFilesError], and like an error of persist it
// changes nothing. persist calls no method of c, as with [Certs.Save]. Only an owner who
// has just signed in should reach UseFiles: its reasons tell which files the machine has.
func (c *Certs) UseFiles(ctx context.Context, f CertFiles, persist func() error) error {
	if persist == nil {
		return errors.New("httpserver: UseFiles needs a persist function")
	}
	var found foundFiles
	if f != (CertFiles{}) {
		if found, _ = waitRead(ctx, c.startRead(ctx, f)); found.err != nil {
			return found.err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return errClosed
	}
	if err := persist(); err != nil {
		return err
	}
	now := c.clock.now()
	c.outside = outsideCert{files: f, version: c.outside.version + 1}
	if found.pair != nil {
		c.outside.lookAt = now.Add(filesEvery)
		c.useFiles(now, found)
	} else {
		c.files.Store(nil)
		c.endFilesFault()
	}
	select {
	case c.rearm <- struct{}{}:
	default:
	}
	return nil
}

// setFiles puts f in force whatever is wrong with it, which is told at once: at the start,
// and for settings that are saved already. The last good pair stays in use meanwhile.
func (c *Certs) setFiles(ctx context.Context, f CertFiles) {
	ctx = context.WithoutCancel(ctx) // f is saved, so the end of the request changes nothing
	c.mu.Lock()
	c.outside = outsideCert{files: f, version: c.outside.version + 1, again: true}
	if f == (CertFiles{}) {
		c.files.Store(nil)
		c.endFilesFault()
	}
	c.mu.Unlock()
	if f == (CertFiles{}) {
		return
	}
	c.lookNow(ctx)
	select {
	case c.rearm <- struct{}{}:
	default:
	}
}

// judgeFiles is f's pair, or why it cannot be used. An empty f has neither.
func (c *Certs) judgeFiles(ctx context.Context, f CertFiles) (*tls.Certificate, *CertFilesError) {
	if f == (CertFiles{}) {
		return nil, nil
	}
	found, _ := waitRead(ctx, c.startRead(ctx, f))
	e, _ := errors.AsType[*CertFilesError](found.err)
	return found.pair, e
}

// loses reports whether browsers get the certificate from outside for name now, and would
// not with next in its place.
func (c *Certs) loses(name string, next *tls.Certificate) bool {
	has := func(pair *tls.Certificate) bool { return pair != nil && pair.Leaf.VerifyHostname(name) == nil }
	return has(c.files.Load()) && !has(next)
}

// look is the renewal loop's look at the files.
func (c *Certs) look(ctx context.Context) bool {
	c.mu.Lock()
	due := !c.outside.lookAt.IsZero()
	c.mu.Unlock()
	if !due {
		return true // as the timer fired, UseFiles took them away or setFiles began to look
	}
	return c.lookNow(ctx)
}

// lookNow reads the files once and takes a pair that is good. It reads with no lock held.
func (c *Certs) lookNow(ctx context.Context) bool {
	c.mu.Lock()
	f, version := c.outside.files, c.outside.version
	if c.hanging.done != nil && c.hanging.version == version {
		select {
		case <-c.hanging.done:
		default:
			c.mu.Unlock()
			return c.looked(ctx, version, tooLate(context.DeadlineExceeded))
		}
	}
	done := c.startRead(ctx, f)
	c.hanging = hangingRead{version: version, done: done}
	c.mu.Unlock()
	found, over := waitRead(ctx, done)
	if over {
		c.mu.Lock()
		if c.hanging.done == done {
			c.hanging = hangingRead{}
		}
		c.mu.Unlock()
	}
	return c.looked(ctx, version, found)
}

// looked takes what a look found that began at version.
func (c *Certs) looked(ctx context.Context, version int, found foundFiles) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() || ctx.Err() != nil {
		return false
	}
	if c.outside.version != version {
		return true
	}
	now := c.clock.now()
	c.outside.lookAt = now.Add(filesEvery)
	if found.err == nil {
		c.outside.again = false
		c.useFiles(now, found)
		return true
	}
	if c.outside.again {
		c.filesFailed(now, found.err)
	}
	c.outside.again = true
	return true
}

// useFiles serves what was found from now on. The caller holds mu, or is start.
func (c *Certs) useFiles(now time.Time, found foundFiles) {
	old, leaf := c.files.Swap(found.pair), found.pair.Leaf
	if since := c.endFilesFault(); !since.IsZero() {
		c.logger.Info(msgFilesOK, "failed_seconds", int64(now.Sub(since)/time.Second))
	}
	if old == nil || !bytes.Equal(old.Leaf.Raw, leaf.Raw) {
		c.logger.Info(msgFilesUsed, "not_after", leaf.NotAfter.UTC().Format(time.RFC3339), "names", len(leaf.DNSNames))
	}
	open := found.reach.Anyone()
	if open && !c.outside.open {
		c.logger.Warn(msgFilesReachable, "reach", found.reach.String())
	}
	c.outside.open = open
}

// endFilesFault ends a fault that stands, and returns since when it stood.
func (c *Certs) endFilesFault() time.Time {
	c.factsMu.Lock()
	defer c.factsMu.Unlock()
	since := c.facts.filesSince
	c.facts.filesSince, c.facts.filesErr = time.Time{}, nil
	return since
}

// filesFailed records why the files cannot be used, with one line when that is new.
func (c *Certs) filesFailed(now time.Time, err error) {
	e, ok := errors.AsType[*CertFilesError](err)
	if !ok {
		return
	}
	c.factsMu.Lock()
	old := c.facts.filesErr
	c.facts.filesErr = e
	if old == nil {
		c.facts.filesSince = utcSecond(now)
	}
	c.factsMu.Unlock()
	if old != nil && old.Reason == e.Reason && old.File == e.File && old.Target == e.Target {
		return
	}
	args := []any{"file", e.File, "reason", e.Reason.String()}
	if e.Target != "" {
		args = append(args, "missing", e.Target)
	}
	if cause := errors.Unwrap(e); cause != nil {
		args = append(args, "error", cause)
	}
	c.logger.Warn(msgFilesFailing, args...)
}

// fromOutside is the certificate from outside for a browser that asks for a name in it and
// can use it, else nil. localhost and the fixed name stay with the store's own, since a
// proxy and the machine's own programs trust its root alone.
func (c *Certs) fromOutside(hello *tls.ClientHelloInfo) *tls.Certificate {
	pair, name := c.files.Load(), lowerASCIIString(hello.ServerName)
	if pair == nil || name == "" || name == "localhost" || name == lowerASCIIString(c.fixedName) ||
		!c.clock.now().Before(pair.Leaf.NotAfter) || hello.SupportsCertificate(pair) != nil {
		return nil
	}
	return pair
}

// filesExpiring is when the last fifth of leaf's life begins, and no more than 30 days
// before its end: 18 days of 90, 9 of 45. A program that renews certificates does so
// well before.
func filesExpiring(leaf *x509.Certificate) time.Time {
	return leaf.NotAfter.Add(-min(leaf.NotAfter.Sub(leaf.NotBefore)/5, 30*24*time.Hour))
}
