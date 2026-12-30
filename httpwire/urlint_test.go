package httpwire_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// A JavaScript number holds an integer exactly only within ±(2^53 - 1)
// (ECMA-262 Number.MAX_SAFE_INTEGER; RFC 7493 section 2.2), so a TS caller
// cannot send a URL or header integer past it.
type (
	safeID   int64
	wideID   int64
	lowID    int64
	wideList []wideID
	// rangedUint is unsigned, so it takes the limits every plain one has.
	rangedUint uint64
	octetList  []uint8
)

func (safeID) Range() (lo, hi int64)     { return -(1<<53 - 1), 1<<53 - 1 }
func (wideID) Range() (lo, hi int64)     { return 0, 1 << 53 }
func (lowID) Range() (lo, hi int64)      { return -(1 << 53), 0 }
func (rangedUint) Range() (lo, hi int64) { return 0, 9 }
func (octetList) Count() (lo, hi int)    { return 0, 4 }
func (wideList) Count() (lo, hi int)     { return 0, 4 }

func TestDeriveRefusesURLIntegersPastSafe(t *testing.T) {
	cases := map[string]struct {
		edit func(*httpwire.Table)
		want string // the refusal's text, or "" when Derive accepts
	}{
		"a path integer capped at 2^53 - 1": {params(reflect.TypeFor[struct {
			ID safeID `json:"id"`
		}]()), ""},
		"a path integer past 2^53 - 1": {params(reflect.TypeFor[struct {
			ID wideID `json:"id"`
		}]()), `row "job.get": Params field "id" is httpwire_test.wideID, whose Range 0 to 9007199254740992 passes the ±(2^53 - 1) a JavaScript number holds exactly; declare a string type`},
		"a path uint64": {params(reflect.TypeFor[struct {
			ID uint64 `json:"id"`
		}]()), ""},
		"a path uint32": {params(reflect.TypeFor[struct {
			ID uint32 `json:"id"`
		}]()), ""},
		"a query int8": {query(reflect.TypeFor[struct {
			N int8 `json:"n"`
		}]()), ""},
		"a query byte slice": {query(reflect.TypeFor[struct {
			N octetList `json:"n"`
		}]()), `row "job.get": Query field "n" is a list of uint8, outside the types a query value parses into`},
		"a path uint64 with a Range": {params(reflect.TypeFor[struct {
			ID rangedUint `json:"id"`
		}]()), `type httpwire_test.rangedUint has a Range, which only a signed integer type takes`},
		"a query integer below -(2^53 - 1)": {query(reflect.TypeFor[struct {
			N lowID `json:"n"`
		}]()), `row "job.get": Query field "n" is httpwire_test.lowID, whose Range -9007199254740992 to 0 passes`},
		"a query list of wide integers": {query(reflect.TypeFor[struct {
			N wideList `json:"n"`
		}]()), `row "job.get": Query field "n" is httpwire_test.wideID, whose Range 0 to 9007199254740992 passes`},
		"a header integer capped at 2^53 - 1": {headers(reflect.TypeFor[struct {
			N safeID `header:"X-N"`
		}]()), ""},
		"a header integer past 2^53 - 1": {headers(reflect.TypeFor[struct {
			N wideID `header:"X-N"`
		}]()), `row "jobs.list": Headers field "X-N" is httpwire_test.wideID, whose Range 0 to 9007199254740992 passes`},
		"a header uint64": {headers(reflect.TypeFor[struct {
			N uint64 `header:"X-N"`
		}]()), ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.edit(tb)
			_, err := httpwire.Derive(described(tb), guardCodes)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Derive refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Derive = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}
