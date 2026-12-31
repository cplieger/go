package httpserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// pemPair is a certificate for names, valid from an hour before start for days, and its
// key, as another program writes them.
func pemPair(t *testing.T, start time.Time, days int, names ...string) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "outside"}, DNSNames: names,
		NotBefore: start.Add(-time.Hour), NotAfter: start.Add(time.Duration(days) * 24 * time.Hour),
	}, &x509.Certificate{Subject: pkix.Name{CommonName: "outside"}}, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	b, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b}))
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// relink makes path a link to target, in place of the one that is there.
func relink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// served is the first certificate that a browser gets which asks for name.
func served(t *testing.T, c *Certs, name string) *x509.Certificate {
	t.Helper()
	pair, err := c.TLSConfig().GetCertificate(&tls.ClientHelloInfo{
		ServerName: name, SupportedVersions: []uint16{tls.VersionTLS13}, SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
	})
	if err != nil {
		t.Fatal(err)
	}
	return pair.Leaf
}

func outside(t *testing.T, c *Certs, name string) bool {
	t.Helper()
	return served(t, c, name).Subject.CommonName == "outside"
}

// nextLook moves the clock to the next look at the files and waits until it is over.
func (f *certsFixture) nextLook(t *testing.T) {
	t.Helper()
	at := f.clock.now().Add(filesEvery)
	f.clock.waitArmed(t, at)
	f.clock.advance(filesEvery)
	f.clock.waitArmed(t, at.Add(filesEvery))
}

func (f *certsFixture) openFiles(t *testing.T, files CertFiles) *Certs {
	t.Helper()
	cfg := f.config()
	cfg.Files = files
	a, _ := NewAuthorities(nil, nil)
	c, err := openCerts(context.Background(), cfg, a, certOptions{clock: f.clock})
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestCertFiles_whichCertificateABrowserGets(t *testing.T) {
	f := newCertsFixture(t)
	files := CertFiles{Certificate: filepath.Join(f.dir, "o/cert.pem"), Key: filepath.Join(f.dir, "o/key.pem")}
	cert, key := pemPair(t, f.clock.now(), 90, "nas.example.com", "*.home.example", "app.test", "localhost")
	put(t, files.Certificate, cert)
	put(t, files.Key, key)
	c := f.openFiles(t, files)
	for name, want := range map[string]bool{
		"nas.example.com": true, "NAS.example.com": true, "tv.home.example": true, "a.tv.home.example": false,
		"other.example.com": false, "app.test": false, "APP.test": false, "localhost": false, "": false, "192.0.2.7": false,
	} {
		if got := outside(t, c, name); got != want {
			t.Errorf("a browser that asks for %q gets the certificate from outside: %v, want %v", name, got, want)
		}
	}
	pair, err := c.TLSConfig().GetCertificate(&tls.ClientHelloInfo{
		ServerName: "nas.example.com", SupportedVersions: []uint16{tls.VersionTLS13}, SignatureSchemes: []tls.SignatureScheme{tls.PSSWithSHA256},
	})
	if err != nil || pair.Leaf.Subject.CommonName == "outside" {
		t.Errorf("a browser that cannot use the kind of key gets it, %v", err)
	}
	if !c.loses("nas.example.com", nil) || c.loses("other.example.com", nil) {
		t.Error("loses does not name what a browser gets now")
	}
	f.clock.advance(91 * 24 * time.Hour)
	if outside(t, c, "nas.example.com") {
		t.Error("the certificate from outside is served after its end")
	}
	if c.loses("nas.example.com", nil) {
		t.Error("a certificate that has run out counts as one that can be lost")
	}
}

// The three programs renew in their own ways. Whichever it is, the new certificate is
// served after the next look or the one after it, and no line tells of a fault.
func TestCertFiles_renewals(t *testing.T) {
	for name, program := range map[string]func(t *testing.T, dir string) (files CertFiles, write func(n, cert, key string), renew []func(n, cert, key string)){
		// certbot writes new files into archive and turns the two links of live, one after
		// the other: https://eff-certbot.readthedocs.io/en/stable/using.html#where-certs
		"certbot": func(t *testing.T, dir string) (CertFiles, func(n, cert, key string), []func(n, cert, key string)) {
			live, archive := filepath.Join(dir, "live/nas"), filepath.Join(dir, "archive/nas")
			key := func(n, _, k string) {
				put(t, filepath.Join(archive, "privkey"+n+".pem"), k)
				relink(t, "../../archive/nas/privkey"+n+".pem", filepath.Join(live, "privkey.pem"))
			}
			cert := func(n, c, _ string) {
				put(t, filepath.Join(archive, "fullchain"+n+".pem"), c)
				relink(t, "../../archive/nas/fullchain"+n+".pem", filepath.Join(live, "fullchain.pem"))
			}
			return CertFiles{Certificate: filepath.Join(live, "fullchain.pem"), Key: filepath.Join(live, "privkey.pem")},
				func(n, c, k string) { key(n, c, k); cert(n, c, k) }, []func(n, c, k string){key, cert}
		},
		// acme.sh writes over the files it was told, the key first.
		"acme.sh": func(t *testing.T, dir string) (CertFiles, func(n, cert, key string), []func(n, cert, key string)) {
			files := CertFiles{Certificate: filepath.Join(dir, "nas.cer"), Key: filepath.Join(dir, "nas.key")}
			key := func(_, _, k string) { put(t, files.Key, k) }
			cert := func(_, c, _ string) { put(t, files.Certificate, c) }
			return files, func(n, c, k string) { key(n, c, k); cert(n, c, k) }, []func(n, c, k string){key, cert}
		},
		// Kubernetes puts both files into a new folder and turns one link:
		// https://github.com/kubernetes/kubernetes/blob/master/pkg/volume/util/atomic_writer.go
		"Kubernetes": func(t *testing.T, dir string) (CertFiles, func(n, cert, key string), []func(n, cert, key string)) {
			both := func(n, c, k string) {
				put(t, filepath.Join(dir, "..2026_"+n, "tls.crt"), c)
				put(t, filepath.Join(dir, "..2026_"+n, "tls.key"), k)
				relink(t, "..2026_"+n, filepath.Join(dir, "..data"))
			}
			relink(t, "..data/tls.crt", filepath.Join(dir, "tls.crt"))
			relink(t, "..data/tls.key", filepath.Join(dir, "tls.key"))
			return CertFiles{Certificate: filepath.Join(dir, "tls.crt"), Key: filepath.Join(dir, "tls.key")}, both, []func(n, c, k string){both}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCertsFixture(t)
			files, write, renew := program(t, filepath.Join(f.dir, "outside"))
			cert, key := pemPair(t, f.clock.now(), 90, "nas.example.com")
			write("1", cert, key)
			c := f.openFiles(t, files)
			first := served(t, c, "nas.example.com")
			f.nextLook(t)
			cert, key = pemPair(t, f.clock.now(), 100, "nas.example.com")
			for _, step := range renew {
				if got := served(t, c, "nas.example.com"); !got.Equal(first) {
					t.Fatal("the certificate changed before the renewal was over")
				}
				step("2", cert, key)
				f.nextLook(t)
			}
			if got := served(t, c, "nas.example.com"); got.Equal(first) || !outside(t, c, "nas.example.com") {
				t.Error("the renewed certificate is not served")
			}
			if facts := c.Facts(); !facts.FilesFailedSince.IsZero() || facts.FilesError != nil || f.logs.countWith(msgFilesFailing, "") != 0 {
				t.Errorf("a renewal was told as a fault: %+v\n%s", facts, f.logs)
			}
			if n := f.logs.countWith(msgFilesUsed, ""); n != 2 {
				t.Errorf("%d lines tell of a new certificate, want 2:\n%s", n, f.logs)
			}
		})
	}
}

func TestCertFiles_refusals(t *testing.T) {
	f := newCertsFixture(t)
	now := f.clock.now()
	p := func(name string) string { return filepath.Join(f.dir, "o", name) }
	cert, key := pemPair(t, now, 90, "nas.example.com")
	_, otherKey := pemPair(t, now, 90, "nas.example.com")
	old, oldKey := pemPair(t, now.Add(-200*24*time.Hour), 90, "nas.example.com")
	young, youngKey := pemPair(t, now.Add(48*time.Hour), 90, "nas.example.com")
	nameless, namelessKey := pemPair(t, now, 90)
	for name, content := range map[string]string{
		"cert": cert, "key": key, "other-key": otherKey, "old": old, "old-key": oldKey, "young": young, "young-key": youngKey,
		"nameless": nameless, "nameless-key": namelessKey, "text": "no PEM", "both": key + cert,
		"torn-chain": cert + "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", "broken-chain": cert + "-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n",
		"locked": "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n",
		"large":  strings.Repeat("x", maxCertFile+1),
	} {
		put(t, p(name), content)
	}
	relink(t, "../archive/cert", p("broken"))
	c := f.mustOpen(t)
	for name, x := range map[string]struct {
		files  CertFiles
		file   string
		target string
		reason CertFilesReason
	}{
		"no key":                      {CertFiles{Certificate: p("cert")}, "key", "", CertFilesHalf},
		"no certificate":              {CertFiles{Key: p("key")}, "certificate", "", CertFilesHalf},
		"a path that is not full":     {CertFiles{"o/cert", p("key")}, "certificate", "", CertFilesBadPath},
		"nothing there":               {CertFiles{p("cert"), p("nothing")}, "key", "", CertFilesMissing},
		"a link that leads nowhere":   {CertFiles{p("broken"), p("key")}, "certificate", filepath.Join(f.dir, "archive"), CertFilesLinkBroken},
		"a folder":                    {CertFiles{p(""), p("key")}, "certificate", "", CertFilesUnreadable},
		"no certificate in it":        {CertFiles{p("text"), p("key")}, "certificate", "", CertFilesMalformed},
		"the key in both":             {CertFiles{p("key"), p("key")}, "certificate", "", CertFilesMalformed},
		"the certificate in both":     {CertFiles{p("cert"), p("cert")}, "key", "", CertFilesMalformed},
		"a chain that does not parse": {CertFiles{p("torn-chain"), p("key")}, "certificate", "", CertFilesMalformed},
		"a chain with a broken block": {CertFiles{p("broken-chain"), p("key")}, "certificate", "", CertFilesMalformed},
		"a key with a password":       {CertFiles{p("cert"), p("locked")}, "key", "", CertFilesMalformed},
		"far too large":               {CertFiles{p("large"), p("key")}, "certificate", "", CertFilesUnreadable},
		"another one's key":           {CertFiles{p("cert"), p("other-key")}, "key", "", CertFilesMismatch},
		"run out":                     {CertFiles{p("old"), p("old-key")}, "certificate", "", CertFilesExpired},
		"not begun":                   {CertFiles{p("young"), p("young-key")}, "certificate", "", CertFilesNotYetValid},
		"no name of a host":           {CertFiles{p("nameless"), p("nameless-key")}, "certificate", "", CertFilesNoHostName},
		"one file with both is good":  {CertFiles{p("both"), p("both")}, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			saved := false
			err := c.UseFiles(t.Context(), x.files, func() error { saved = true; return nil })
			if x.reason == "" {
				if err != nil || !saved || !outside(t, c, "nas.example.com") {
					t.Fatalf("UseFiles = %v, saved %v", err, saved)
				}
				if err := c.UseFiles(t.Context(), CertFiles{}, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				return
			}
			got, ok := errors.AsType[*CertFilesError](err)
			if !ok || got.Reason != x.reason || got.File != x.file || got.Target != x.target {
				t.Fatalf("UseFiles = %+v (%v), want %s of the %s, target %q", got, err, x.reason, x.file, x.target)
			}
			if saved || outside(t, c, "nas.example.com") {
				t.Error("a refused pair was saved or used")
			}
			if strings.Contains(err.Error(), f.dir) {
				t.Errorf("the text holds a path: %v", err)
			}
		})
	}
}

func TestCertFiles_faultsAndTheirEnd(t *testing.T) {
	f := newCertsFixture(t)
	files := CertFiles{Certificate: filepath.Join(f.dir, "o/cert.pem"), Key: filepath.Join(f.dir, "o/key.pem")}
	c := f.openFiles(t, files) // nothing is there: the start goes on, and tells at once
	start := f.clock.now()
	if facts := c.Facts(); facts.FilesError == nil || facts.FilesError.Reason != CertFilesMissing || !facts.FilesFailedSince.Equal(start) {
		t.Fatalf("after a start without the files: %+v", facts)
	}
	cert, key := pemPair(t, start, 90, "nas.example.com")
	put(t, files.Certificate, cert)
	put(t, files.Key, key)
	f.nextLook(t)
	if facts := c.Facts(); facts.FilesError != nil || !facts.FilesFailedSince.IsZero() || !outside(t, c, "nas.example.com") || !facts.FilesNotAfter.Equal(start.Add(90*24*time.Hour)) {
		t.Fatalf("after the files came: %+v", facts)
	}
	if n := f.logs.countWith(msgFilesOK, ""); n != 1 {
		t.Errorf("%d lines tell of the end, want 1:\n%s", n, f.logs)
	}
	put(t, files.Key, "torn")
	f.nextLook(t)
	if facts := c.Facts(); facts.FilesError != nil {
		t.Errorf("told after one look: %+v", facts.FilesError)
	}
	for range 3 {
		f.nextLook(t)
		facts := c.Facts()
		if e := facts.FilesError; e == nil || e.Reason != CertFilesMalformed || e.File != CertFileKey || !facts.FilesFailedSince.Equal(start.Add(3*filesEvery)) {
			t.Fatalf("after a torn key: %+v", facts)
		}
		if !outside(t, c, "nas.example.com") {
			t.Fatal("the last good certificate is not served any more")
		}
	}
	if n := f.logs.countWith(msgFilesFailing, "file=key reason=malformed"); n != 1 {
		t.Errorf("%d lines tell of the torn key, want 1:\n%s", n, f.logs)
	}
}

func TestCertFiles_theLastFifth(t *testing.T) {
	f := newCertsFixture(t)
	files := CertFiles{Certificate: filepath.Join(f.dir, "o/cert.pem"), Key: filepath.Join(f.dir, "o/key.pem")}
	start := f.clock.now()
	cert, key := pemPair(t, start, 10, "nas.example.com")
	put(t, files.Certificate, cert)
	put(t, files.Key, key)
	c := f.openFiles(t, files)
	opens := start.Add(10*24*time.Hour - (10*24+1)*time.Hour/5)
	f.clock.advanceTo(opens.Add(-time.Second))
	if got := c.Facts().FilesExpiringSince; !got.IsZero() {
		t.Errorf("FilesExpiringSince = %v a second too early", got)
	}
	f.clock.advance(time.Second)
	if got := c.Facts().FilesExpiringSince; !got.Equal(opens) {
		t.Errorf("FilesExpiringSince = %v, want %v", got, opens)
	}
	end := start.Add(825 * 24 * time.Hour)
	if got := filesExpiring(&x509.Certificate{NotBefore: start, NotAfter: end}); !got.Equal(end.Add(-30 * 24 * time.Hour)) {
		t.Errorf("a certificate of 825 days begins to run out at %v, want 30 days before its end", got)
	}
}

func TestCertsUseFiles(t *testing.T) {
	f := newCertsFixture(t)
	c := f.mustOpen(t)
	files := CertFiles{Certificate: filepath.Join(f.dir, "o/cert.pem"), Key: filepath.Join(f.dir, "o/key.pem")}
	cert, key := pemPair(t, f.clock.now(), 90, "nas.example.com")
	put(t, files.Certificate, cert)
	put(t, files.Key, key)
	if err := os.Chmod(files.Key, 0o644); err != nil {
		t.Fatal(err)
	}
	full := errors.New("the disk is full")
	if err := c.UseFiles(t.Context(), files, func() error { return full }); !errors.Is(err, full) || outside(t, c, "nas.example.com") {
		t.Errorf("UseFiles with a save that fails = %v", err)
	}
	if err := c.UseFiles(t.Context(), files, nil); err == nil {
		t.Error("UseFiles without a save succeeded")
	}
	if err := c.UseFiles(t.Context(), files, func() error { return nil }); err != nil || !outside(t, c, "nas.example.com") {
		t.Fatalf("UseFiles = %v", err)
	}
	if n := f.logs.countWith(msgFilesReachable, ""); n != 1 {
		t.Errorf("%d lines warn of a key that everybody can read, want 1:\n%s", n, f.logs)
	}
	f.nextLook(t) // the loop looks from now on
	if n := f.logs.countWith(msgFilesReachable, "") + f.logs.countWith(msgFilesUsed, ""); n != 2 {
		t.Errorf("a look at the same files wrote a line:\n%s", f.logs)
	}
	if err := c.UseFiles(t.Context(), CertFiles{}, func() error { return nil }); err != nil || outside(t, c, "nas.example.com") || !c.Facts().FilesNotAfter.IsZero() {
		t.Errorf("UseFiles without files = %v, facts %+v", err, c.Facts())
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.UseFiles(t.Context(), files, func() error { t.Error("saved after Close"); return nil }); err == nil {
		t.Error("UseFiles after Close succeeded")
	}
}

// A person can change the files while the loop still reads the old ones, or just as it
// begins.
func TestCertsUseFiles_besideALook(t *testing.T) {
	f := newCertsFixture(t)
	old := CertFiles{Certificate: filepath.Join(f.dir, "o/cert.pem"), Key: filepath.Join(f.dir, "o/key.pem")}
	c := f.openFiles(t, old) // nothing is there, so a fault stands
	cert, key := pemPair(t, f.clock.now(), 90, "nas.example.com")
	put(t, old.Certificate, cert)
	put(t, old.Key, key)
	found, _ := waitRead(t.Context(), c.startRead(t.Context(), old))
	version := c.outside.version
	if found.err != nil {
		t.Fatal(found.err)
	}
	if err := c.UseFiles(t.Context(), CertFiles{}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if facts := c.Facts(); facts.FilesError != nil || !facts.FilesFailedSince.IsZero() {
		t.Errorf("without files a fault still stands: %+v", facts)
	}
	if !c.looked(t.Context(), version, found) || outside(t, c, "nas.example.com") {
		t.Error("the pair that was taken away is served")
	}
	for range 3 {
		if !c.look(t.Context()) {
			t.Fatal("a look without files ends the loop")
		}
	}
	if facts := c.Facts(); facts.FilesError != nil {
		t.Errorf("a look without files tells of a fault: %+v", facts.FilesError)
	}
}

// A share can keep a read waiting for ever. The app starts all the same, its own
// certificate is renewed, and Close returns.
func TestCertFiles_aShareThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCertsFixture(t)
		cfg := f.config()
		cfg.Files = CertFiles{Certificate: "/share/cert.pem", Key: "/share/key.pem"}
		a, _ := NewAuthorities(nil, nil)
		var reads atomic.Int32
		var gate atomic.Pointer[chan struct{}] // closed while the share answers
		hang := func() (back func()) { c := make(chan struct{}); gate.Store(&c); return func() { close(c) } }
		back := hang()
		var good foundFiles
		cert, key := pemPair(t, time.Now(), 365, "nas.example.com")
		local := CertFiles{Certificate: filepath.Join(f.dir, "cert.pem"), Key: filepath.Join(f.dir, "key.pem")}
		put(t, local.Certificate, cert)
		put(t, local.Key, key)
		if good.pair, good.reach, good.err = readCertFiles(t.Context(), local, time.Now()); good.err != nil {
			t.Fatal(good.err)
		}
		c, err := openCerts(context.Background(), cfg, a, certOptions{clock: realClock{}, read: func(_ context.Context, f CertFiles, _ time.Time) (*tls.Certificate, *filesafe.Reach, error) {
			if f.Certificate != cfg.Files.Certificate {
				return good.pair, nil, nil
			}
			reads.Add(1)
			<-*gate.Load()
			return nil, nil, filesError(CertFileCertificate, CertFilesMissing)
		}})
		if err != nil {
			t.Fatal(err)
		}
		if e := c.Facts().FilesError; e == nil || e.Reason != CertFilesUnreadable || !errors.Is(e, context.DeadlineExceeded) {
			t.Errorf("after a start with a share that hangs: %v", e)
		}
		first := c.ServingFingerprint()
		time.Sleep(leafLifetime - leafRenewWindow + time.Hour)
		if c.ServingFingerprint() == first {
			t.Error("the store's own certificate was not renewed")
		}
		if n := reads.Load(); n != 1 {
			t.Errorf("%d reads wait for the share, want 1", n)
		}
		// The share comes back: what the old reading gives is dropped, and a new one tells.
		back()
		time.Sleep(3 * filesEvery)
		if e := c.Facts().FilesError; reads.Load() < 2 || e == nil || e.Reason != CertFilesMissing {
			t.Errorf("after the share came back: %d reads, %v", reads.Load(), e)
		}
		back = hang()
		time.Sleep(3 * filesEvery)
		// Another pair works at once, and one on the share that is refused changes nothing.
		if err := c.UseFiles(t.Context(), local, func() error { return nil }); err != nil || !outside(t, c, "nas.example.com") {
			t.Errorf("UseFiles of a good pair while the share hangs = %v", err)
		}
		if err := c.UseFiles(t.Context(), cfg.Files, func() error { return nil }); err == nil {
			t.Error("UseFiles took a pair from a share that hangs")
		}
		time.Sleep(5 * filesEvery)
		if facts := c.Facts(); facts.FilesError != nil || !outside(t, c, "nas.example.com") {
			t.Errorf("after a refused pair: %+v", facts)
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		back()
	})
}

// A key that somebody opens for everybody later is told too.
func TestCertFiles_aKeyThatIsOpenedLater(t *testing.T) {
	f := newCertsFixture(t)
	files := CertFiles{Certificate: filepath.Join(f.dir, "o/cert.pem"), Key: filepath.Join(f.dir, "o/key.pem")}
	cert, key := pemPair(t, f.clock.now(), 90, "nas.example.com")
	put(t, files.Certificate, cert)
	put(t, files.Key, key)
	f.openFiles(t, files)
	for mode, want := range map[os.FileMode]int{0o644: 1} {
		if err := os.Chmod(files.Key, mode); err != nil {
			t.Fatal(err)
		}
		f.nextLook(t)
		f.nextLook(t)
		if n := f.logs.countWith(msgFilesReachable, ""); n != want {
			t.Errorf("%d lines warn of a key of mode %o, want %d:\n%s", n, mode, want, f.logs)
		}
	}
}
