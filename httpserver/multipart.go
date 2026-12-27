package httpserver

import (
	"errors"
	"io"
	"iter"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"time"
)

// MultipartLimits bounds one upload for [MultipartParts]. A field left at zero or
// below means its default.
type MultipartLimits struct {
	// Fields are the form names a part may have. None means any name.
	Fields []string
	// MaxBytes caps the whole body. The default is 32 MiB.
	MaxBytes int64
	// MaxParts caps the files and the form values together. The default is 1000.
	MaxParts int
	// StallTimeout is how long the client may send nothing while a read waits for
	// it. The default is a minute. From the first read on it takes the place of the
	// server's ReadTimeout.
	StallTimeout time.Duration
}

// The defaults are those of net/http's and mime/multipart's own form readers, and
// for the pause nginx's client_body_timeout.
const (
	defaultMultipartBytes = 32 << 20
	defaultMultipartParts = 1000
	defaultMultipartStall = time.Minute
)

// MultipartReason is why [MultipartParts] refuses an upload. The set only grows.
type MultipartReason string

// The reasons a [MultipartError] holds.
const (
	// MultipartNotMultipart is a request whose Content-Type is neither
	// multipart/form-data nor multipart/mixed with a boundary, or whose body was read
	// before.
	MultipartNotMultipart MultipartReason = "not_multipart"
	// MultipartTooLarge is a body over MaxBytes. One whose Content-Length says so
	// is refused before its first part.
	MultipartTooLarge MultipartReason = "too_large"
	// MultipartTooManyParts is one part more than MaxParts.
	MultipartTooManyParts MultipartReason = "too_many_parts"
	// MultipartUnexpectedField is a part whose name is not in Fields.
	MultipartUnexpectedField MultipartReason = "unexpected_field"
	// MultipartStalled is a client that sent nothing for StallTimeout.
	MultipartStalled MultipartReason = "stalled"
	// MultipartCutOff is a connection that ended before the body did.
	MultipartCutOff MultipartReason = "cut_off"
	// MultipartMalformed is a body that breaks the format.
	MultipartMalformed MultipartReason = "malformed"
)

var multipartText = map[MultipartReason]string{
	MultipartNotMultipart:    "the request holds no form with files",
	MultipartTooLarge:        "the upload is larger than allowed",
	MultipartTooManyParts:    "the upload has more parts than allowed",
	MultipartUnexpectedField: "the upload has a field that is not expected",
	MultipartStalled:         "the upload stopped arriving",
	MultipartCutOff:          "the connection ended in the middle of the upload",
	MultipartMalformed:       "the upload is not well formed",
}

// MultipartError is [MultipartParts]'s error, always as the pointer. Its text is
// fixed and holds nothing the client sent.
type MultipartError struct{ Reason MultipartReason }

func (e *MultipartError) Error() string { return "httpserver: " + multipartText[e.Reason] }

// MultipartParts reads the parts of a multipart/form-data request as they arrive and
// keeps none of them, in memory or on the disk. Read a part before you go on to the
// next, and range over the sequence once.
//
// An error is the last element. It is a *[MultipartError], and so is one that a
// part's Read returns, save io.ErrUnexpectedEOF where the body ends inside the part.
// The parts before it have been handed out already. MultipartParts writes no answer.
//
// A part's bytes are the client's, whatever Content-Transfer-Encoding it names. Its
// FileName is the client's text without its folders and no more: which names are
// allowed is the caller's to decide. A w that hides its SetReadDeadline from
// [http.ResponseController], as a test's recorder does, leaves StallTimeout without
// effect.
func MultipartParts(w http.ResponseWriter, r *http.Request, limits MultipartLimits) iter.Seq2[*multipart.Part, error] {
	return func(yield func(*multipart.Part, error) bool) {
		limits = limits.withDefaults()
		LimitBody(w, r, limits.MaxBytes)
		body := &multipartBody{
			ReadCloser: r.Body,
			conn:       http.NewResponseController(w),
			stall:      limits.StallTimeout,
			http2:      r.ProtoMajor == 2,
			ended:      r.ContentLength == 0,
		}
		r.Body = body
		refuse := func(reason MultipartReason) {
			body.boundRest()
			yield(nil, &MultipartError{Reason: reason})
		}
		parts, err := r.MultipartReader()
		if err != nil {
			refuse(MultipartNotMultipart)
			return
		}
		if r.ContentLength > limits.MaxBytes {
			refuse(MultipartTooLarge)
			return
		}
		for n := 0; ; n++ {
			part, err := nextPart(parts, body)
			switch {
			case err == io.EOF: //nolint:errorlint // nextPart's own
				return
			case err != nil:
				refuse(reasonOf(err))
				return
			case n == limits.MaxParts:
				refuse(MultipartTooManyParts)
				return
			case len(limits.Fields) > 0 && !slices.Contains(limits.Fields, part.FormName()):
				refuse(MultipartUnexpectedField)
				return
			case !yield(part, nil):
				return
			}
		}
	}
}

// nextPart returns io.EOF when both the form and the body have ended: what follows
// the last boundary counts for the limits as well. It takes the raw part, because
// NextPart decodes quoted-printable and that decoder's errors quote the client's text.
func nextPart(parts *multipart.Reader, body io.Reader) (*multipart.Part, error) {
	part, err := parts.NextRawPart()
	if err == io.EOF { //nolint:errorlint // bare at the last boundary, and wrapped where the body ends too early
		if _, restErr := io.Copy(io.Discard, body); restErr != nil {
			return nil, restErr
		}
	}
	return part, err
}

// reasonOf is the reason a read of the body gave, or MultipartMalformed for the
// format's own errors, whose text quotes the body.
func reasonOf(err error) MultipartReason {
	if refused, ok := errors.AsType[*MultipartError](err); ok {
		return refused.Reason
	}
	return MultipartMalformed
}

func (l MultipartLimits) withDefaults() MultipartLimits {
	if l.MaxBytes <= 0 {
		l.MaxBytes = defaultMultipartBytes
	}
	if l.MaxParts <= 0 {
		l.MaxParts = defaultMultipartParts
	}
	if l.StallTimeout <= 0 {
		l.StallTimeout = defaultMultipartStall
	}
	return l
}

// multipartBody gives each Read of a request body its own time and names its errors.
type multipartBody struct {
	io.ReadCloser
	conn  *http.ResponseController
	stall time.Duration
	http2 bool
	ended bool
}

func (b *multipartBody) Read(p []byte) (int, error) {
	b.wait(b.stall)
	n, err := b.ReadCloser.Read(p)
	switch {
	case err == nil && b.http2:
		// HTTP/2 ends the body when a time limit runs out between two reads, so none may
		// be left while the caller saves what it has. HTTP/1 does not, and there
		// boundRest's reason asks for one.
		b.wait(0)
	case err == io.EOF: //nolint:errorlint // a body ends with the bare io.EOF
		b.ended = true
		b.wait(0)
	case err != nil:
		reason := MultipartCutOff
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			reason = MultipartTooLarge
		} else if errors.Is(err, os.ErrDeadlineExceeded) {
			reason = MultipartStalled
		}
		return n, &MultipartError{Reason: reason}
	}
	return n, err
}

// boundRest gives a body that is not at its end a time limit: net/http waits for the
// rest of it before it sends an answer on HTTP/1. After the end a time limit would
// end the request's context there.
func (b *multipartBody) boundRest() {
	if !b.ended {
		b.wait(b.stall)
	}
}

// wait lets the client be silent for d from now on, or for ever at 0.
func (b *multipartBody) wait(d time.Duration) {
	var until time.Time
	if d > 0 {
		until = time.Now().Add(d)
	}
	_ = b.conn.SetReadDeadline(until)
}
