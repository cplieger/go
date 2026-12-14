package kirocli_test

import (
	"fmt"

	"github.com/cplieger/go/kirocli"
)

func ExampleParseSessionID() {
	for _, s := range []string{"sess_b59b9882-2f77-43ce-b0bd-593fd6e50309", "sess_../../etc"} {
		id, err := kirocli.ParseSessionID(s)
		fmt.Printf("%q %v\n", id.String(), err)
	}
	// Output:
	// "sess_b59b9882-2f77-43ce-b0bd-593fd6e50309" <nil>
	// "" kirocli: not a session id
}
