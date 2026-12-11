package httpwire_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// The TS half's test compares SCHEMA_FIELD_CODES with the same file, so a code
// added on one side fails both in one change.
const fieldCodesFile = "web/testdata/field-codes.json"

func TestFieldCodesFile(t *testing.T) {
	b, err := os.ReadFile(fieldCodesFile)
	if err != nil {
		t.Fatal(err)
	}
	var got []errcode.Code
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, httpwire.FieldCodes()) {
		t.Fatalf("%s lists %q, want FieldCodes' %q", fieldCodesFile, got, httpwire.FieldCodes())
	}
}

// FieldCodes is errcode's eight field codes in SCHEMA_FIELD_CODES' order
// (design note K10b-3 "Added"), and a fresh slice each call.
func TestFieldCodesAreErrcodes(t *testing.T) {
	want := []errcode.Code{
		errcode.FieldMalformed, errcode.FieldRequired, errcode.FieldUnknown, errcode.FieldEnum,
		errcode.FieldUnion, errcode.FieldRange, errcode.FieldPattern, errcode.FieldDuplicate,
	}
	got := httpwire.FieldCodes()
	if !slices.Equal(got, want) {
		t.Fatalf("FieldCodes() = %q, want %q", got, want)
	}
	got[0] = "changed"
	if httpwire.FieldCodes()[0] != errcode.FieldMalformed {
		t.Error("FieldCodes answers a slice its caller can change")
	}
}
