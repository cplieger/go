package httpwire_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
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
// also when a refusal of another status then reaches its row through a
// wrapper: while nothing went out, the cap is the answer.
func TestAnOverCapUploadOutranksALateRefusal(t *testing.T) {
	c := newCase(t)
	bytesExport(t, c)
	row(c.tb, "archive.export").MaxBody = 8
	catalog := c.tb.Catalog
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		_, _ = io.Copy(io.Discard, r.Body)
		catalog.WriteError(lowerBodyWriter{w: w, h: http.Header{}}, r, &httpwire.Error{Code: "not_found", Message: "gone"})
		return nil
	})
	c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
	rec := answer(c.mustBuild(t), chunked("123456789"))
	if rec.Code != http.StatusRequestEntityTooLarge || codeOf(t, rec) != "upload_over_cap" {
		t.Errorf("answered %d %s, want 413 upload_over_cap", rec.Code, rec.Body)
	}
}
