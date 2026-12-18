package httpwire_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// A producer cannot choose a close-delimited answer on HTTP/1.1: its
// Transfer-Encoding is dropped, so the answer is chunked and a failure
// after a prefix never reads as a whole answer.
func TestAProducerCannotChooseACloseDelimitedAnswer(t *testing.T) {
	c := newCase(t)
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Transfer-Encoding", "identity")
		_, _ = w.Write([]byte("PK"))
		_ = http.NewResponseController(w).Flush()
		return errors.New("the source went away")
	})
	c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
	srv, cl := serveOver(t, c.mustBuild(t))
	if status, body, err := post(t, cl, srv.URL+"/api/archive/export"); err == nil {
		t.Errorf("the client read a whole %d %q after the producer failed", status, body)
	}
}

// A producer that read past its upload cap is answered upload_over_cap
// whether it returns the read error or panics.
func TestAnOverCapUploadIsUploadOverCapHoweverTheProducerEnds(t *testing.T) {
	for name, end := range map[string]func(error) error{
		"returning the read error": func(err error) error { return err },
		"panicking":                func(err error) error { panic(err) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			bytesExport(t, c)
			row(c.tb, "archive.export").MaxBody = 8
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
				w.WriteHeader(http.StatusNoContent)
				_, err := io.Copy(io.Discard, r.Body)
				return end(err)
			})
			c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
			rec := answer(c.mustBuild(t), chunked("123456789"))
			if rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != "upload_over_cap" {
				t.Errorf("answered %d %s, want 413 upload_over_cap", rec.Code, rec.Body)
			}
		})
	}
}

// A producer that read past its upload cap is answered upload_over_cap
// while nothing of its answer went out, whatever reaches its row next: a
// refusal of another status through a wrapper, or a body write after a
// held status.
func TestAnOverCapUploadOutranksWhatFollows(t *testing.T) {
	for name, produce := range map[string]func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error{
		"a refusal of another status through a wrapper": func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
			_, _ = io.Copy(io.Discard, r.Body)
			c.WriteError(lowerBodyWriter{w: w, h: http.Header{}}, r, &httpwire.Error{Code: "not_found", Message: "gone"})
			return nil
		},
		"a body write after a held 200": func(_ *httpwire.Catalog, w http.ResponseWriter, r *http.Request) error {
			w.WriteHeader(http.StatusOK)
			data, err := io.ReadAll(r.Body)
			_, _ = w.Write(data)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			bytesExport(t, c)
			row(c.tb, "archive.export").MaxBody = 8
			catalog := c.tb.Catalog
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
				return produce(catalog, w, r)
			})
			c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
			rec, aborted := httptest.NewRecorder(), false
			func() {
				defer func() {
					if v := recover(); v != nil {
						aborted = v == http.ErrAbortHandler || panicAgain(v)
					}
				}()
				c.mustBuild(t).ServeHTTP(rec, chunked("123456789"))
			}()
			if aborted || rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != "upload_over_cap" {
				t.Errorf("answered %d %s, aborted %v, want 413 upload_over_cap", rec.Code, rec.Body, aborted)
			}
			if _, line := accessLine(t, c.mustBuild(t), chunked("123456789")); line["code"] != "upload_over_cap" {
				t.Errorf("the access line names %v, want upload_over_cap alone: %v", line["code"], line)
			}
		})
	}
}

// A producer whose write after a held 200 let its over-cap upload replace
// the answer ends as one the cap answered: a return of the read error
// emits no API error line, since the client sent too much, and a panic logs
// the panic past the cap.
func TestAnOverCapUploadThatReplacedTheAnswerEndsAsTheCaps(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(error) error
		want []string
	}{
		"returning the read error": {func(err error) error { return err }, nil},
		"panicking":                {func(err error) error { panic(err) }, []string{"ERROR", "a row's handler panicked after reading past its upload cap", "code=upload_over_cap"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			bytesExport(t, c)
			row(c.tb, "archive.export").MaxBody = 8
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
				w.WriteHeader(http.StatusOK)
				data, err := io.ReadAll(r.Body)
				_, _ = w.Write(data)
				return tc.end(err)
			})
			log := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(log))
			rec := answer(c.mustBuild(t), chunked("123456789"))
			if rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != "upload_over_cap" {
				t.Errorf("answered %d %s, want 413 upload_over_cap", rec.Code, rec.Body)
			}
			lines := log.all()
			if tc.want == nil && len(lines) != 0 || tc.want != nil && (len(lines) != 1 || !log.has(tc.want[0], tc.want[1:]...)) {
				t.Errorf("log %q, want %q", lines, tc.want)
			}
		})
	}
}

// A producer whose upload passed the cap after its answer started is
// aborted and logged, whether it panics, returns the read error or
// returns nil.
func TestAPastCapReadAfterTheAnswerStartedIsLogged(t *testing.T) {
	const started = "a row's producer read past its upload cap after its answer started"
	for name, tc := range map[string]struct {
		end  func(error) error
		want []string
	}{
		"panicking":                {func(err error) error { panic(err) }, []string{"a row's handler panicked", "panic_type=*http.MaxBytesError"}},
		"returning the read error": {func(err error) error { return err }, []string{started}},
		"returning nil":            {func(error) error { return nil }, []string{started}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			bytesExport(t, c)
			row(c.tb, "archive.export").MaxBody = 8
			var read error
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
				_ = http.NewResponseController(w).Flush()
				_, read = io.Copy(io.Discard, r.Body)
				return tc.end(read)
			})
			log := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(log))
			rec := httptest.NewRecorder()
			aborted := func() (aborted bool) {
				defer func() { aborted = recover() == http.ErrAbortHandler }()
				c.mustBuild(t).ServeHTTP(rec, chunked("123456789"))
				return false
			}()
			if _, ok := errors.AsType[*http.MaxBytesError](read); !ok || rec.Body.String() != "PK" {
				t.Fatalf("the producer read %v after sending %q, want the cap's *http.MaxBytesError after PK", read, rec.Body)
			}
			if lines := log.all(); !aborted || len(lines) != 1 || !log.has("ERROR", append([]string{"aborted=true"}, tc.want...)...) {
				t.Errorf("aborted %v, log %q; want an abort and one line with %q", aborted, lines, tc.want)
			}
		})
	}
}

// A flush after a held 200 answers an upload read past its cap at once,
// as a write does.
func TestAFlushAnswersTheCapAsAWriteDoes(t *testing.T) {
	c := newCase(t)
	bytesExport(t, c)
	row(c.tb, "archive.export").MaxBody = 8
	rec := httptest.NewRecorder()
	var atFlush int
	var flushed bool
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		w.WriteHeader(http.StatusOK)
		_, err := io.Copy(io.Discard, r.Body)
		_ = http.NewResponseController(w).Flush()
		atFlush, flushed = rec.Code, rec.Flushed
		return err
	})
	c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
	c.mustBuild(t).ServeHTTP(rec, chunked("123456789"))
	if atFlush != http.StatusRequestEntityTooLarge || !flushed || rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != "upload_over_cap" {
		t.Errorf("at the flush %d (flushed %v), answered %d %s; want 413 upload_over_cap flushed at the flush", atFlush, flushed, rec.Code, rec.Body)
	}
}

// The cap's 413 closes an HTTP/1.1 connection rather than drain the
// upload's rest, so a producer's flush sends it while the client still holds
// the body open (RFC 9110 section 15.5.14).
func TestTheCapsAnswerLeavesWhileTheUploadIsOpen(t *testing.T) {
	c := newCase(t)
	bytesExport(t, c)
	row(c.tb, "archive.export").MaxBody = 8
	answered := make(chan struct{})
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		w.WriteHeader(http.StatusOK)
		_, err := io.CopyN(io.Discard, r.Body, 9)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-answered:
		case <-time.After(10 * time.Second):
		}
		return err
	})
	c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
	srv, cl := serveOver(t, c.mustBuild(t))
	body, open := io.Pipe()
	// A 413 that waits on the upload's rest never comes: the upload ends
	// after 5 s, so the client returns.
	timer := time.AfterFunc(5*time.Second, func() { _ = open.CloseWithError(errors.New("no 413 while the upload was open")) })
	t.Cleanup(func() { timer.Stop(); _ = open.Close() })
	go func() { _, _ = open.Write([]byte("123456789")) }()
	r := wireRequest(t, srv, http.MethodPost, "/api/archive/export")
	r.Body, r.ContentLength = body, -1
	r.Header.Set("Content-Type", "application/octet-stream")
	resp, err := cl.Do(r)
	close(answered)
	if err != nil {
		t.Fatalf("POST = %v, want the 413 while the upload is open", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !resp.Close || !strings.Contains(string(b), `"upload_over_cap"`) {
		t.Errorf("answered %d (closing %v) %s, want 413 upload_over_cap closing the connection", resp.StatusCode, resp.Close, b)
	}
}

// panicAgain re-raises v, a panic no test here expects.
func panicAgain(v any) bool { panic(v) }
