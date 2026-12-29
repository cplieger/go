package httpwire

import (
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"time"

	"github.com/cplieger/go/core/sealed"
)

// Resend is how a client may repeat a write by itself when no answer to it
// came. It follows from the row (ResendOf), so no row declares it.
type Resend uint8

const (
	// ResendNever is a write that no client sends again by itself: it shows
	// that the write may have run, and reads again.
	ResendNever Resend = iota
	// ResendKey is a write sent again with the same bytes and
	// Idempotency-Key, until half of the row's Window has passed.
	ResendKey
	// ResendTag is a write sent again with the same bytes and If-Match, for
	// ResendTagFor.
	ResendTag
)

// ResendTagFor is how long after its first sending a write under a tag is
// repeated.
const ResendTagFor = 2 * time.Minute

// String is r's word in the document's x-resend.
func (r Resend) String() string {
	switch r {
	case ResendKey:
		return "key"
	case ResendTag:
		return "tag"
	default:
		return "never"
	}
}

// ResendOf is how a client may repeat ep, a row that writes: ResendKey on a
// Keyed row, and ResendTag on a PUT or DELETE row under If-Match, whose
// store knows a repeat by its Attempt. An upload is ResendNever, since its
// bytes are not read before the handler, and so is a row that signs a
// principal in or out, and a ShownOnce row, whose repeat has nothing to show.
func ResendOf(ep *Endpoint) Resend {
	switch {
	case ep.Keyed:
		return ResendKey
	case ep.IfMatch && ep.Kind == JSON && (ep.Method == http.MethodPut || ep.Method == http.MethodDelete) &&
		ep.Access.Class != Public && len(ep.RequestTypes) == 0 && !ep.SetsCredential && !ep.ShownOnce:
		return ResendTag
	}
	return ResendNever
}

// attemptLabel names the key an Attempt is made with, under httpwire's own.
const attemptLabel sealed.Label = "attempt"

// Attempt is the mark of the request ctx belongs to, on a row that
// ResendOf answers ResendTag for: 43 characters that two sendings of one
// write by one caller share, and nothing else. It covers who sends it (the
// scheme, the kind of principal and its credential) and what they send (the
// row and its path, the query, the headers, the If-Match and the bytes of
// the body).
//
// The store keeps it with each change, beside the tag the change started
// from. A write whose If-Match is no longer the current tag was here already
// exactly when the newest change started from that tag with the same mark:
// the handler then runs nothing and answers what is there now. Any other is
// stale_version.
//
// It is "" on any other row, and while WithSealer's sealer holds no key. An
// empty mark is nobody's: never take it for equal to another. After a
// change of that key a repeat is stale_version.
func Attempt(ctx context.Context) string {
	s := scopeOf(ctx)
	if s == nil || s.sent == nil {
		return ""
	}
	fp, cred := fingerprint(s.ep.Name, s.built, s.sent, s.guardSent), credentialSum(s.p, s.scheme)
	// Two tables of one app may each have a row of this name.
	at := s.api.table.Path(s.ep)
	_, mark, err := s.api.sealer.MAC(attemptLabel, slices.Concat(fp[:], cred[:], []byte(at)))
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(mark)
}

// gone holds a DELETE row that a client repeats under its tag to the code
// that says the thing is not there, which means done on a repeat.
func (c *tableChecker) gone(ep *Endpoint, at string) {
	needs := ep.Method == http.MethodDelete && ResendOf(ep) == ResendTag
	switch {
	case ep.Gone == "" && needs:
		c.fail("%s: a DELETE under If-Match names in Gone the code it answers when the thing is not there, which means done to a client that sent it before", at)
	case ep.Gone == "":
	case !needs:
		c.fail("%s: Gone is set only on a DELETE row under If-Match, which a client repeats by itself", at)
	case ep.Response != nil && ep.Response != noneType || len(ep.Successes) > 0:
		c.fail("%s: a DELETE under If-Match answers 204 alone: a client that finds the thing gone on a repeat takes that for the success, and has no body to give", at)
	default:
		c.goneCode(ep, at)
	}
}

func (c *tableChecker) goneCode(ep *Endpoint, at string) {
	spec, _ := c.t.Catalog.Lookup(ep.Gone)
	_, library := libraryCodes[ep.Gone]
	if library || ep.Gone == CodeNotFound || !slices.Contains(ownCodes(ep), ep.Gone) || spec.Status != http.StatusNotFound && spec.Status != http.StatusGone {
		c.fail("%s: Gone %q is no code the row's handler answers at 404 or 410; not_found also says that the server has no such call, so give the thing's absence a code of its own", at, ep.Gone)
	}
}
