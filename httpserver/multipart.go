package httpserver

import (
	"cmp"
	"errors"
	"io"
	"iter"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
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

// 32 MiB is what net/http's own form reader holds in memory, 1000 parts are
// mime/multipart's limit, and a minute is nginx's client_body_timeout.
const (
	defaultMultipartBytes = 32 << 20
	defaultMultipartParts = 1000
	defaultMultipartStall = time.Minute
)

// MultipartReason is why [MultipartParts] refuses an upload. The set only grows.
type MultipartReason string

// The reasons a [MultipartError] holds.
const (
	// MultipartNotMultipart is a request whose Content-Type is not
	// multipart/form-data with a boundary of 1 to 70 characters.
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
	// MultipartCutOff is a body that could not be read to its end, such as after a
	// lost connection.
	MultipartCutOff MultipartReason = "cut_off"
	// MultipartMalformed is a body that breaks the format or ends before the form
	// does. It is also what a body that was read before gives.
	MultipartMalformed MultipartReason = "malformed"
)

var multipartText = map[MultipartReason]string{
	MultipartNotMultipart:    "the request holds no form with files",
	MultipartTooLarge:        "the upload is larger than allowed",
	MultipartTooManyParts:    "the upload has more parts than allowed",
	MultipartUnexpectedField: "the upload has a field that is not expected",
	MultipartStalled:         "the upload stopped arriving",
	MultipartCutOff:          "the upload did not arrive whole",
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
// part's Read returns. The parts before it have been handed out already, and a form
// without any part is no error. MultipartParts writes no answer.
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
			body:  r.Body,
			conn:  http.NewResponseController(w),
			stall: limits.StallTimeout,
			http2: r.ProtoMajor == 2,
			ended: r.ContentLength == 0,
		}
		form, reason := openForm(r, body, limits.MaxBytes)
		for n := 0; reason == ""; n++ {
			var part *multipart.Part
			part, reason = nextPart(form, body)
			switch {
			case reason != "":
			case part == nil:
				return
			case n == limits.MaxParts:
				reason = MultipartTooManyParts
			case len(limits.Fields) > 0 && !slices.Contains(limits.Fields, part.FormName()):
				reason = MultipartUnexpectedField
			case !yield(part, nil):
				return
			}
		}
		body.boundRest()
		yield(nil, &MultipartError{Reason: reason})
	}
}

func openForm(r *http.Request, body io.Reader, maxBytes int64) (*multipart.Reader, MultipartReason) {
	boundary, ok := multipartBoundary(r)
	switch {
	case !ok:
		return nil, MultipartNotMultipart
	case r.ContentLength > maxBytes:
		return nil, MultipartTooLarge
	}
	// The line end completes a last boundary that has none. After it the form has ended
	// or is cut short, which mime/multipart alone would take for its end when that
	// happens in a part's headers.
	return multipart.NewReader(io.MultiReader(body, strings.NewReader("\r\n"), cutShort{}), boundary), ""
}

// nextPart returns nil without a reason once the form and the body have ended.
func nextPart(form *multipart.Reader, body *multipartBody) (*multipart.Part, MultipartReason) {
	// NextPart decodes quoted-printable, and that decoder's errors quote the client's
	// text.
	part, err := form.NextRawPart()
	if err == io.EOF { //nolint:errorlint // bare at the last boundary only
		if _, err = io.Copy(io.Discard, body); err == nil {
			return nil, ""
		}
	}
	if err != nil { // its own text quotes the body
		return nil, cmp.Or(body.failed, MultipartMalformed)
	}
	return part, ""
}

// multipartBoundary returns the boundary of a form. RFC 2046 section 5.1.1 allows 70
// characters, and one near mime/multipart's buffer of 4 KB breaks its reading.
func multipartBoundary(r *http.Request) (boundary string, ok bool) {
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary = params["boundary"]
	return boundary, err == nil && kind == "multipart/form-data" && boundary != "" && len(boundary) <= 70
}

// cutShort stands behind the end of a body for a form that has not ended.
type cutShort struct{}

func (cutShort) Read([]byte) (int, error) {
	return 0, &MultipartError{Reason: MultipartMalformed}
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
	body  io.Reader
	conn  *http.ResponseController
	stall time.Duration
	// failed is what the first Read that failed was refused for. mime/multipart takes
	// the text before it in a part's headers for a whole line and reports that.
	failed MultipartReason
	http2  bool
	ended  bool
}

func (b *multipartBody) Read(p []byte) (int, error) {
	b.wait(b.stall)
	n, err := b.body.Read(p)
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
		b.failed = MultipartCutOff
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			b.failed = MultipartTooLarge
		} else if errors.Is(err, os.ErrDeadlineExceeded) {
			b.failed = MultipartStalled
		}
		return n, &MultipartError{Reason: b.failed}
	}
	return n, err
}

// boundRest gives a body that is not at its end a time limit: net/http waits for the
// rest of it before it sends an answer on HTTP/1. After the end a time limit would
// end the request's context there, and after a stall the last one has run out.
func (b *multipartBody) boundRest() {
	if !b.ended && b.failed != MultipartStalled {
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
