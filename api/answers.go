package api

import (
	"bufio"
	"cmp"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// A handler answers JSON, or one of these types instead: File, Stream, Socket
// or Redirect. Nothing else has to be said in the Call but the media types of
// a File.

// The kinds of answers. The page code knows them by the same words.
const (
	answerJSON     = "json"
	answerNone     = "none"
	answerFile     = "file"
	answerStream   = "stream"
	answerSocket   = "socket"
	answerRedirect = "redirect"
	answerForm     = "form"
)

const (
	// stillness is how long one side may do nothing while a file or an upload
	// is under way.
	stillness = 30 * time.Second
	// signOfLife is how often a silent stream says that it lives.
	signOfLife = 15 * time.Second
)

// File is the content of a file. An io.ReadSeeker can also be asked for in
// parts, which a video needs. Content is closed at the end if it can be.
type File struct {
	Content  io.Reader
	Name     string    // offered to save it under; "" shows it in place
	Type     string    // one of the call's Types; the first when ""
	Modified time.Time // when known
	Tag      string    // changes with the content, when known
}

// Upload is a request's body as it was sent, for a field named Body. The tag
// types:"image/png,image/jpeg" says what it takes; without it, anything.
type Upload struct {
	io.Reader
	Type string
	Size int64 // -1 when the sender did not say
}

// Stream sends messages until it returns or ctx ends: when the caller leaves,
// the credential or its rights end, or the server stops. A position (at) lets
// the caller go on after it when it comes back: it arrives in a field of type
// After. Use "" where going on means reading again.
type Stream[T any] func(ctx context.Context, send func(at string, message T) error) error

// After is the position of the last message a returning caller has, "" for a
// new one.
type After string

// AnyQuery is the whole query of an address another service sends a browser
// to, such as a login service, which adds names nobody can list. It is not
// checked: judge doubles, lengths and content yourself. Only a call that
// answers a Redirect or a Form can take it.
type AnyQuery url.Values

// Socket hands the connection to a two-way protocol, such as an app's
// WebSocket library, after all checks. r's context ends as a Stream's; one
// second later the connection is closed.
type Socket func(w http.ResponseWriter, r *http.Request)

// Redirect sends a browser to a page of this app: a path from /.
type Redirect string

// special is an answer that writes itself.
type special interface{ answer(x *exchange) error }

type streamed interface{ message() reflect.Type }

func (Stream[T]) message() reflect.Type { return reflect.TypeFor[T]() }

// answerOf names what a handler's answer type is.
func answerOf(t reflect.Type) string {
	switch t {
	case reflect.TypeFor[File]():
		return answerFile
	case reflect.TypeFor[Socket]():
		return answerSocket
	case reflect.TypeFor[Redirect]():
		return answerRedirect
	case reflect.TypeFor[Form]():
		return answerForm
	case reflect.TypeFor[None]():
		return answerNone
	}
	if t.Implements(reflect.TypeFor[streamed]()) {
		return answerStream
	}
	return answerJSON
}

// shut closes what the file is read from.
func (f File) shut() {
	if c, ok := f.Content.(io.Closer); ok {
		_ = c.Close()
	}
}

func (f File) answer(x *exchange) error {
	if c, ok := f.Content.(io.Closer); ok {
		shut := sync.OnceFunc(func() { _ = c.Close() })
		defer shut()
		defer context.AfterFunc(x.ctx, shut)() // also while it waits for its source
	}
	media := cmp.Or(f.Type, x.call.Types[0])
	if f.Content == nil || !slices.Contains(x.call.Types, media) {
		return fmt.Errorf("a file of type %q, but the call names %q", media, x.call.Types)
	}
	h := x.w.Header()
	h.Set("Content-Type", media)
	if f.Name != "" {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	}
	if f.Tag != "" {
		tag, err := quoted(f.Tag)
		if err != nil {
			return err
		}
		h.Set("ETag", tag)
	}
	if f.Tag != "" || !f.Modified.IsZero() {
		h.Set("Cache-Control", "private, no-cache") // kept, and asked for anew every time
	}
	w := &paced{ResponseWriter: x.w, x: x}
	switch s, seeks := f.Content.(io.ReadSeeker); {
	case seeks:
		http.ServeContent(w, x.r, "", f.Modified, s)
	case x.r.Method == http.MethodHead:
		w.WriteHeader(http.StatusOK) // the source is not started for nothing
	default:
		_, w.err = io.Copy(w, f.Content)
	}
	if w.err != nil && w.sent {
		if x.ctx.Err() == nil {
			x.api.Log.ErrorContext(x.ctx, "file broke off", "call", x.call.Name, "request_id", requestID(x.ctx), "error", w.err)
		}
		panic(http.ErrAbortHandler) // a cut file must not look whole
	}
	return w.err
}

// paced writes a file as long as the other side reads and the caller may, and
// turns net/http's own refusals into the one form.
type paced struct {
	http.ResponseWriter
	x         *exchange
	sent, bad bool
	err       error
}

func (p *paced) WriteHeader(status int) {
	if status >= 400 {
		p.bad = true
		p.Header().Del("ETag")
		p.Header().Del("Set-Cookie")
		code := codeWrongRange
		if status == http.StatusPreconditionFailed {
			code = Changed
		}
		p.x.api.fail(p.ResponseWriter, p.x.r, p.x.call, Refuse(code, ""))
		return
	}
	p.sent = true
	p.ResponseWriter.WriteHeader(status)
}

func (p *paced) Write(b []byte) (int, error) {
	if p.bad {
		return len(b), nil
	}
	if p.err = p.x.ctx.Err(); p.err != nil {
		return 0, p.err
	}
	p.sent = true
	_ = http.NewResponseController(p.ResponseWriter).SetWriteDeadline(time.Now().Add(stillness))
	n, err := p.ResponseWriter.Write(b)
	p.err = err
	_ = http.NewResponseController(p.ResponseWriter).SetWriteDeadline(time.Time{}) // the source may take its time
	return n, err
}

// upload reads a body as long as it moves and stays within limit.
type upload struct {
	x      *exchange
	left   int64
	limit  int64
	failed error // stays, in case the handler overlooks it
}

func (u *upload) Read(b []byte) (int, error) {
	if u.failed != nil {
		return 0, u.failed
	}
	if u.failed = u.x.ctx.Err(); u.failed != nil {
		return 0, u.failed
	}
	_ = http.NewResponseController(u.x.w).SetReadDeadline(time.Now().Add(u.x.api.BodyTime))
	n, err := u.x.r.Body.Read(b[:min(int64(len(b)), u.left+1)])
	switch u.left -= int64(n); {
	case u.left < 0:
		u.failed = tooLarge(u.limit)
	case errors.Is(err, os.ErrDeadlineExceeded):
		u.failed = Refuse(codeTooSlow, "")
	case err != nil && err != io.EOF:
		u.failed = Refuse(InvalidRequest, "The body broke off.")
	default:
		return n, err
	}
	return 0, u.failed
}

// meanwhile does something each time signOfLife is over, until it is stopped.
func meanwhile(do func()) (stop func()) {
	done, idle := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(idle)
		t := time.NewTicker(signOfLife)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				do()
			}
		}
	}()
	return func() { close(done); <-idle }
}

func (s Stream[T]) answer(x *exchange) error {
	h := x.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no") // some proxies gather otherwise
	h.Set("Cache-Control", "no-store, no-transform")
	ctl := http.NewResponseController(x.w)
	var mu sync.Mutex
	put := func(text string) error {
		mu.Lock()
		defer mu.Unlock()
		if err := x.ctx.Err(); err != nil {
			return err
		}
		_ = ctl.SetWriteDeadline(time.Now().Add(stillness))
		if _, err := io.WriteString(x.w, text); err != nil {
			return err
		}
		return ctl.Flush()
	}
	x.w.WriteHeader(http.StatusOK)
	if put(":\n\n") != nil {
		return nil // the caller left
	}
	defer meanwhile(func() { _ = put(":\n\n") })()
	err := s(x.ctx, func(at string, message T) error {
		if strings.ContainsAny(at, "\r\n\x00") {
			return errors.New("a position holds a line break")
		}
		b, err := json.Marshal(message, forWire)
		if err != nil {
			return err
		}
		if at != "" {
			at = "id: " + at + "\n"
		}
		return put(at + "data: " + string(b) + "\n\n")
	})
	if err != nil && x.ctx.Err() == nil {
		// Nothing can be refused any more; the line breaks, and the log says why.
		x.api.Log.ErrorContext(x.ctx, "stream failed", "call", x.call.Name, "request_id", requestID(x.ctx), "error", err)
		panic(http.ErrAbortHandler)
	}
	return nil
}

func (s Socket) answer(x *exchange) error {
	h := &hijacked{ResponseWriter: x.w, ctx: x.ctx}
	s(h, x.r)
	if !x.w.yes && !h.taken {
		return errors.New("the call neither took the connection nor answered")
	}
	return nil
}

// hijacked closes a taken-over connection when its context ends, whatever the
// app's library does.
type hijacked struct {
	http.ResponseWriter
	ctx   context.Context
	taken bool
}

func (h *hijacked) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (h *hijacked) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, b, err := http.NewResponseController(h.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	h.taken = true
	context.AfterFunc(h.ctx, func() { time.AfterFunc(time.Second, func() { _ = conn.Close() }) })
	return conn, b, nil
}

func (to Redirect) answer(x *exchange) error {
	if !strings.HasPrefix(string(to), "/") || strings.HasPrefix(string(to), "//") || strings.ContainsAny(string(to), "\\\r\n\t") {
		return errors.New("a redirect must be a path of this app")
	}
	x.w.Header().Set("Location", string(to))
	x.w.WriteHeader(http.StatusSeeOther)
	return nil
}
