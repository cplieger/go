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
	// it. The default is a minute. For this body it takes the place of the server's
	// ReadTimeout.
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
	// MultipartNotMultipart is a request whose Content-Type is no multipart form with
	// a boundary, or whose body was read before.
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
// A part's FileName is the client's text without its folders and no more: which names
// are allowed is the caller's to decide. A w that hides its SetReadDeadline from
// [http.ResponseController], as a test's recorder does, leaves StallTimeout without
// effect.
func MultipartParts(w http.ResponseWriter, r *http.Request, limits MultipartLimits) iter.Seq2[*multipart.Part, error] {
	return func(yield func(*multipart.Part, error) bool) {
		limits = limits.withDefaults()
		refuse := func(reason MultipartReason) { yield(nil, &MultipartError{Reason: reason}) }
		LimitBody(w, r, limits.MaxBytes)
		body := &multipartBody{ReadCloser: r.Body, conn: http.NewResponseController(w), stall: limits.StallTimeout}
		defer body.leave()
		r.Body = body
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
			part, err := parts.NextPart()
			refused, isRefused := errors.AsType[*MultipartError](err)
			switch {
			case err == io.EOF: //nolint:errorlint // NextPart returns it bare at the closing boundary, and wrapped where the body ends too early
				return
			case isRefused:
				refuse(refused.Reason)
				return
			case err != nil: // its text quotes the body
				refuse(MultipartMalformed)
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
	ended bool
}

func (b *multipartBody) Read(p []byte) (int, error) {
	b.wait(b.stall)
	n, err := b.ReadCloser.Read(p)
	if err == nil || err == io.EOF { //nolint:errorlint // a body ends with the bare io.EOF
		b.ended = err != nil
		// HTTP/2 ends the body when a time limit runs out between two reads, so none may
		// be left while the caller saves what it has.
		b.wait(0)
		return n, err
	}
	reason := MultipartCutOff
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		reason = MultipartTooLarge
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		reason = MultipartStalled
	}
	return n, &MultipartError{Reason: reason}
}

// leave bounds how long net/http waits for the rest of a body nobody read to its end,
// which it does before it sends the answer. After the end of the body a time limit
// would end the request's context on HTTP/1.
func (b *multipartBody) leave() {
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
