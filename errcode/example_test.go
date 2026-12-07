package errcode_test

import (
	"fmt"

	"github.com/cplieger/go/errcode"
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
