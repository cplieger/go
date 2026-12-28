//go:build integration

package wiregen_test

import (
	"strings"
	"testing"
)

// The address is what httpwire's binder reads: the path, the query, and the
// account's hint as the value of account_expect with no quotes.
func TestTheAddressOfASocketHolds(t *testing.T) {
	_, out := recordedClient(t, tableRegistry(t, screens(t)), `import { screensBothAddress, screensOpenAddress, screensShownAddress } from "./client.gen.ts";
console.log(screensOpenAddress({ id: "a b" }, "AAAA"));
console.log(screensOpenAddress({ id: "" }, "AAAA"), screensOpenAddress({ id: "a" }, "\ud800"));
console.log(screensOpenAddress({ id: "a" }, "x&account_expect=y"));
console.log(screensBothAddress("AAAA"), screensBothAddress(undefined));
console.log(screensShownAddress());
`)
	want := strings.Join([]string{
		"/api/screens/a%20b/open?account_expect=AAAA",
		"undefined undefined",
		"/api/screens/a/open?account_expect=x%26account_expect%3Dy",
		"/api/screens/both?account_expect=AAAA /api/screens/both",
		"/api/screens/shown",
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}
