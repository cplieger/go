package httpwire

import (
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
