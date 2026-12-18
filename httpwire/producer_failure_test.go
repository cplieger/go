package httpwire_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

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
	if status, body, err := post(t, cl, srv.URL+"/api/archive"); err == nil {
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
		})
	}
}

// A producer whose write after a held 200 let its over-cap upload replace
// the answer ends as one the cap answered: a return of the read error logs
// nothing, since the client sent too much, and a panic logs the panic past
// the cap.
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

// A producer that panics after its answer started and its upload passed
// the cap is aborted, and its panic is logged.
func TestAPanicPastTheCapAfterTheAnswerStartedIsLogged(t *testing.T) {
	c := newCase(t)
	bytesExport(t, c)
	row(c.tb, "archive.export").MaxBody = 8
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		_ = http.NewResponseController(w).Flush()
		_, err := io.Copy(io.Discard, r.Body)
		panic(err)
	})
	log := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(log))
	aborted := func() (aborted bool) {
		defer func() { aborted = recover() == http.ErrAbortHandler }()
		answer(c.mustBuild(t), chunked("123456789"))
		return false
	}()
	if !aborted || !log.has("ERROR", "a row's handler panicked", "aborted=true", "panic_type=*http.MaxBytesError") {
		t.Errorf("aborted %v, log %q; want an abort and the panic logged", aborted, log.all())
	}
}

// panicAgain re-raises v, a panic no test here expects.
func panicAgain(v any) bool { panic(v) }
