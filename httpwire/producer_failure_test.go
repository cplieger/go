package httpwire_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// A producer cannot choose a close-delimited answer on HTTP/1.1: its
// Transfer-Encoding is dropped, so the answer is chunked and a failure
// after a prefix never reads as a whole answer.
func TestAProducerCannotChooseACloseDelimitedAnswer(t *testing.T) {
	c := newCase(t)
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, _ *http.Request, _ httpwire.NoParts) error {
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
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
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
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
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
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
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
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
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
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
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

// Every 413 httpwire answers on HTTP/1.x carries Connection: close (RFC
// 9110 section 15.5.14): an upload declared or read past its cap, a
// producer's own 413, a JSON body past MaxBody, a JSON handler's own 413
// and a 413 written outside an API. HTTP/2 has no connection field, and a
// 415 sends none.
func TestEvery413ClosesAnHTTP1Connection(t *testing.T) {
	readsAll := func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }
	upload := func(t *testing.T, r *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		api, _ := rawWriteAPI(t, readsAll)
		return answer(api, r)
	}
	overHTTP2 := func(r *http.Request) *http.Request {
		r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/2.0", 2, 0
		return r
	}
	textUpload := exportUpload("12")
	textUpload.Header.Set("Content-Type", "text/plain")
	for name, tc := range map[string]struct {
		answer func(*testing.T) *httptest.ResponseRecorder
		status int
		closes bool
	}{
		"an upload declared past its cap": {func(t *testing.T) *httptest.ResponseRecorder {
			return upload(t, exportUpload("123456789"))
		}, http.StatusRequestEntityTooLarge, true},
		"an upload read past its cap": {func(t *testing.T) *httptest.ResponseRecorder {
			return upload(t, chunked("123456789"))
		}, http.StatusRequestEntityTooLarge, true},
		"an upload read past its cap over HTTP2": {func(t *testing.T) *httptest.ResponseRecorder {
			return upload(t, overHTTP2(chunked("123456789")))
		}, http.StatusRequestEntityTooLarge, false},
		"a producer's own 413": {func(t *testing.T) *httptest.ResponseRecorder {
			api, _ := rawWriteAPI(t, writesStatus(http.StatusRequestEntityTooLarge))
			return answer(api, exportUpload("12"))
		}, http.StatusRequestEntityTooLarge, true},
		"a JSON body past MaxBody": {func(t *testing.T) *httptest.ResponseRecorder {
			return serve(newDecodeAPI(t, decodeDoc(t)).api, http.MethodPost, "/api/items/put", strings.Repeat(" ", 513))
		}, http.StatusRequestEntityTooLarge, true},
		"a JSON handler's own 413": {func(t *testing.T) *httptest.ResponseRecorder {
			rec := answer(tooLargeNoteAPI(t), request(http.MethodPost, "/api/notes/check", `{"kind":"x"}`))
			if code := codeOf(t, rec); code != "note_too_large" {
				t.Errorf("answered %q, want the handler's note_too_large", code)
			}
			return rec
		}, http.StatusRequestEntityTooLarge, true},
		"a refusal of another status": {func(t *testing.T) *httptest.ResponseRecorder {
			return upload(t, textUpload)
		}, http.StatusUnsupportedMediaType, false},
		"a 413 outside an API": {func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader("123"))
			fixtureCatalog(t).WriteError(rec, r, &httpwire.Error{Code: httpwire.CodeBodyTooLarge, Message: "the body is too large"})
			return rec
		}, http.StatusRequestEntityTooLarge, true},
		"a 413 outside an API over HTTP 1.0": {func(t *testing.T) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader("123"))
			r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.0", 1, 0
			fixtureCatalog(t).WriteError(rec, r, &httpwire.Error{Code: httpwire.CodeBodyTooLarge, Message: "the body is too large"})
			return rec
		}, http.StatusRequestEntityTooLarge, true},
	} {
		t.Run(name, func(t *testing.T) {
			// The committed answer, never the live header map a late
			// edit would still reach.
			res := tc.answer(t).Result()
			defer res.Body.Close()
			var want []string
			if tc.closes {
				want = []string{"close"}
			}
			if got := res.Header.Values("Connection"); res.StatusCode != tc.status || !slices.Equal(got, want) {
				t.Errorf("answered %d with Connection %q, want %d with %q", res.StatusCode, got, tc.status, want)
			}
		})
	}
}

// tooLargeNoteAPI serves notes.check, whose JSON handler answers its own
// 413, note_too_large.
func tooLargeNoteAPI(t *testing.T) http.Handler {
	t.Helper()
	c := newCase(t)
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"note_too_large": {Status: http.StatusRequestEntityTooLarge, Remediation: "Send a smaller note."}})
	c.tb.Endpoints = append(c.tb.Endpoints, httpwire.Endpoint{
		Name: "notes.check", Method: http.MethodPost, Path: "/notes/check", Summary: "Check a note", Description: "Checks a note.",
		Request: reflect.TypeFor[startRequest](), Response: reflect.TypeFor[job](), Codes: []errcode.Code{"note_too_large"}, Access: public,
	})
	c.extra = append(c.extra, httpwire.Bind("notes.check", func(context.Context, httpwire.Call[noP, noQ, startRequest, noH]) (job, error) {
		return job{}, &httpwire.Error{Code: "note_too_large", Message: "the note is too large"}
	}))
	return c.mustBuild(t)
}

// A Keyed row's own 413 is kept and replayed as any kept refusal is, and
// both sends close an HTTP/1.x connection: the run that settles it and the
// resend that replays it, with one body and one run.
func TestAKeptOwn413ClosesOnEverySend(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, func(tb *httpwire.Table) {
		tb.Catalog = fixtureCatalog(t, keyedSpecs, map[errcode.Code]httpwire.Spec{"job_too_large": {Status: http.StatusRequestEntityTooLarge, Remediation: "Send a smaller job.", NoEffect: true}})
		quick := row(tb, "jobs.quick")
		quick.Codes = append(slices.Clip(quick.Codes), "job_too_large")
	})
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "job_too_large", Message: "the job is too large"}
	}
	first := kf.quickJob(testKey("413"))
	again := kf.quickJob(testKey("413"))
	for name, rec := range map[string]*httptest.ResponseRecorder{"the run": first, "the resend": again} {
		res := rec.Result()
		_ = res.Body.Close()
		if got := res.Header.Values("Connection"); res.StatusCode != http.StatusRequestEntityTooLarge || !slices.Equal(got, []string{"close"}) {
			t.Errorf("%s answered %d with Connection %q, want 413 with close", name, res.StatusCode, got)
		}
	}
	if codeOf(t, first) != "job_too_large" || again.Body.String() != first.Body.String() || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("the resend answered %q after %d runs, want %q replayed after 1", again.Body, kf.runsOf("jobs.quick"), first.Body)
	}
}

// A 413 reaches a client that still holds its HTTP/1.1 body open, since it
// closes the connection rather than wait to drain the body's rest: an
// upload declared past its cap, one read past it and answered at a
// producer's flush, and a JSON body past MaxBody. The read deadline bounds
// only a failing run, whose 413 waits on the drain.
func TestA413LeavesWhileTheBodyIsOpen(t *testing.T) {
	upload := func(t *testing.T, done <-chan struct{}) http.Handler {
		t.Helper()
		c := newCase(t)
		bytesExport(t, c)
		row(c.tb, "archive.export").MaxBody = 8
		c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
			w.WriteHeader(http.StatusOK)
			_, err := io.CopyN(io.Discard, r.Body, 9)
			_ = http.NewResponseController(w).Flush()
			<-done
			return err
		})
		c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
		return gateHandler(c.mustBuild(t))
	}
	decoded := func(t *testing.T, _ <-chan struct{}) http.Handler {
		t.Helper()
		return gateHandler(newDecodeAPI(t, decodeDoc(t)).api)
	}
	for name, tc := range map[string]struct {
		api                  func(*testing.T, <-chan struct{}) http.Handler
		path, media, framing string
		sent, code           string
		session              bool
	}{
		"an upload declared past its cap": {
			upload, "/api/archive/export", "application/octet-stream", "Content-Length: 100", "", "body_too_large", true,
		},
		"an upload read past its cap, at a flush": {
			upload, "/api/archive/export", "application/octet-stream", "Transfer-Encoding: chunked", "9\r\n123456789\r\n", "upload_over_cap", true,
		},
		"a JSON body past MaxBody": {
			decoded, "/api/items/put", "application/json", "Transfer-Encoding: chunked", fmt.Sprintf("%x\r\n%s\r\n", 513, strings.Repeat(" ", 513)), "body_too_large", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan struct{})
			srv := httptest.NewServer(tc.api(t, done))
			t.Cleanup(srv.Close)
			conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			release := func() { once.Do(func() { close(done) }) }
			// A failing run frees the producer and the socket before it closes
			// the answer's body, whose close may wait on both.
			var resp *http.Response
			t.Cleanup(func() {
				release()
				_ = conn.Close()
				if resp != nil {
					_ = resp.Body.Close()
				}
			})
			fields := http.Header{}
			if tc.session {
				fields = wireRequest(t, srv, http.MethodPost, tc.path).Header
			}
			fields.Set("Content-Type", tc.media)
			var head strings.Builder
			fmt.Fprintf(&head, "POST %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", tc.path, srv.Listener.Addr(), tc.framing)
			if err := fields.Write(&head); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(conn, head.String()+"\r\n"+tc.sent); err != nil {
				t.Fatal(err)
			}
			if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
				t.Fatal(err)
			}
			resp, err = http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("no answer while the body is open: %v", err)
			}
			var env httpwire.Envelope
			if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
				t.Fatalf("the %d answer's envelope: %v", resp.StatusCode, err)
			}
			release()
			if resp.StatusCode != http.StatusRequestEntityTooLarge || !resp.Close || string(env.Code) != tc.code {
				t.Errorf("answered %d (closing %v) %s, want 413 %s closing the connection", resp.StatusCode, resp.Close, env.Code, tc.code)
			}
		})
	}
}

// panicAgain re-raises v, a panic no test here expects.
func panicAgain(v any) bool { panic(v) }
