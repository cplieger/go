package errcode_test

import (
	"fmt"

	"github.com/cplieger/go/core/errcode"
)

// ExampleCode_Valid checks each code before it reaches an envelope. A digit or
// an underscore is legal in any position, and an uppercase letter, a hyphen
// and the empty code are not.
func ExampleCode_Valid() {
	for _, code := range []errcode.Code{"host_not_allowed", "2fa_required", "Host_Not_Allowed", "host-not-allowed", ""} {
		fmt.Printf("%q %t\n", string(code), code.Valid())
	}
	// Output:
	// "host_not_allowed" true
	// "2fa_required" true
	// "Host_Not_Allowed" false
	// "host-not-allowed" false
	// "" false
}

// ExampleField_Valid checks refused fields before they reach a response. A
// member keeps the case its row declares, a map key may hold a dot inside its
// brackets, and a range belongs only on a range refusal.
func ExampleField_Valid() {
	for _, f := range []errcode.Field{
		{Path: "items[2].key", Code: errcode.FieldDuplicate},
		{Path: "custom[host.reenrol_required]", Code: errcode.FieldUnknown},
		{Path: "port", Code: errcode.FieldRange, Range: &errcode.Range{Min: new(int64(1)), Max: new(int64(65535)), Of: errcode.RangeValue}},
		{Path: "port", Code: errcode.FieldMalformed, Range: &errcode.Range{Min: new(int64(1)), Of: errcode.RangeValue}},
		{Path: "subscription.expirationTime", Code: errcode.FieldMalformed},
		{Path: "q-key", Code: errcode.FieldUnknown},
	} {
		fmt.Printf("%s %s %t\n", f.Path, string(f.Code), f.Valid())
	}
	// Output:
	// items[2].key duplicate true
	// custom[host.reenrol_required] unknown true
	// port range true
	// port malformed false
	// subscription.expirationTime malformed true
	// q-key unknown false
}
