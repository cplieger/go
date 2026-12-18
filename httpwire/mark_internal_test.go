package httpwire

import (
	"context"
	"maps"
	"net/http"
	"testing"

	"github.com/cplieger/go/errcode"
)

// The auditor's copy owns every part it may edit: its Fields, each Range
// and both bounds, and its Upstream.
func TestAuditCopyOwnsItsParts(t *testing.T) {
	lo, hi := int64(1), int64(9)
	orig := &Error{
		Code: "fixture_not_owned", Message: "not yours", Upstream: &Upstream{Service: "sonarr", Status: 403},
		Fields: []errcode.Field{{Path: "size", Code: errcode.FieldRange, Range: &errcode.Range{Min: &lo, Max: &hi, Of: errcode.RangeValue}}},
	}
	c := auditCopy(orig)
	*c.Fields[0].Range.Min, *c.Fields[0].Range.Max = 0, 0
	c.Fields[0].Range.Of = errcode.RangeBytes
	c.Fields[0].Path = "edited"
	c.Upstream.Service, c.Upstream.Status = "edited", 500
	c.Message = "edited"
	switch {
	case lo != 1 || hi != 9 || orig.Fields[0].Range.Of != errcode.RangeValue || orig.Fields[0].Path != "size":
		t.Errorf("the copy's field edits reached the original: %+v (min %d, max %d)", orig.Fields[0], lo, hi)
	case orig.Upstream.Service != "sonarr" || orig.Upstream.Status != 403 || orig.Message != "not yours":
		t.Errorf("the copy's edits reached the original: %+v, upstream %+v", orig, orig.Upstream)
	}
}

// The Keyed buffer judges a mark as the row's writer does, consuming it: an
// informational status leaves it, the answer's own refusal forwarded again
// with the body is the answer, and a refusal after the first final status,
// through a status or a body write, with another status or poisoned by a
// second one fails the capture.
func TestTheKeyedBufferJudgesTheMarkAsTheRowWriter(t *testing.T) {
	refusal := markedRefusal{code: "fixture_not_owned", status: http.StatusForbidden}
	for name, tc := range map[string]struct {
		do     func(m *handlerMark, b *answerBuffer)
		failed bool
	}{
		"a 103 before the refusal's status": {func(m *handlerMark, b *answerBuffer) {
			m.mark(b.header, refusal)
			b.WriteHeader(http.StatusEarlyHints)
			b.WriteHeader(http.StatusForbidden)
		}, false},
		"the refusal's own mark again with its body": {func(m *handlerMark, b *answerBuffer) {
			m.mark(b.header, refusal)
			again := b.header.Clone()
			b.WriteHeader(http.StatusForbidden)
			maps.Copy(b.header, again)
			_, _ = b.Write([]byte("{}"))
		}, false},
		"a refusal after the first final status": {func(m *handlerMark, b *answerBuffer) {
			b.WriteHeader(http.StatusOK)
			m.mark(b.header, refusal)
			b.WriteHeader(http.StatusForbidden)
		}, true},
		"a refusal through a body write after the first final status": {func(m *handlerMark, b *answerBuffer) {
			b.WriteHeader(http.StatusOK)
			m.mark(b.header, refusal)
			_, _ = b.Write([]byte("{}"))
		}, true},
		"a refusal with another status": {func(m *handlerMark, b *answerBuffer) {
			m.mark(b.header, refusal)
			b.WriteHeader(http.StatusOK)
		}, true},
		"two refusals on one header": {func(m *handlerMark, b *answerBuffer) {
			m.mark(b.header, refusal)
			m.mark(b.header, refusal)
			b.WriteHeader(http.StatusForbidden)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			m := &handlerMark{}
			b := &answerBuffer{ctx: context.WithValue(t.Context(), markKey{}, m), header: http.Header{}, limit: 1 << 10}
			tc.do(m, b)
			if b.failed != tc.failed || !tc.failed && (b.status != http.StatusForbidden || b.code != refusal.code) {
				t.Errorf("failed %v with status %d and code %q, want failed %v (else 403 and the refusal's code)", b.failed, b.status, b.code, tc.failed)
			}
			if marked(b.header) {
				t.Errorf("the header still holds the mark: %q", b.header)
			}
		})
	}
}

// settlement borrows the auditor's record only from a capture that did not
// fail and matches the record it sends on status, code and body.
func TestOwedForMatchesTheSentRecordOnTheWire(t *testing.T) {
	owed := &owedRefusal{row: "jobs.start"}
	body := `{"code":"fixture_not_owned"}`
	sent := &answerBuffer{status: http.StatusForbidden, code: "fixture_not_owned", refusal: owed}
	sent.body.WriteString(body)
	failedSent := &answerBuffer{status: http.StatusForbidden, code: "fixture_not_owned", refusal: owed, failed: true}
	failedSent.body.WriteString(body)
	kr := &keyedRun{}
	kr.keptAnswer.Store(&answerBuffer{status: http.StatusNoContent})
	for name, tc := range map[string]struct {
		rec  KeptAnswer
		buf  *answerBuffer
		want *owedRefusal
	}{
		"the refusal sent": {KeptAnswer{Status: http.StatusForbidden, Code: "fixture_not_owned", Body: []byte(body)}, sent, owed},
		"a kept 204 after a refusal whose capture failed": {KeptAnswer{Status: http.StatusNoContent}, &answerBuffer{status: http.StatusForbidden, code: "fixture_not_owned", refusal: owed, failed: true}, nil},
		"a record of another code, the same body":         {KeptAnswer{Status: http.StatusForbidden, Code: "fixture_other", Body: []byte(body)}, sent, nil},
		"a record of another status, the same body":       {KeptAnswer{Status: http.StatusUnauthorized, Code: "fixture_not_owned", Body: []byte(body)}, sent, nil},
		"a record of another body":                        {KeptAnswer{Status: http.StatusForbidden, Code: "fixture_not_owned", Body: []byte(`{}`)}, sent, nil},
		"a failed capture the record matches":             {KeptAnswer{Status: http.StatusForbidden, Code: "fixture_not_owned", Body: []byte(body)}, failedSent, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := kr.owedFor(&tc.rec, tc.buf); got != tc.want {
				t.Errorf("owedFor = %p, want %p", got, tc.want)
			}
		})
	}
}
