package httpwire

import "slices"

// The only pattern keywords a document may carry beside a GuardHeader's own
// Pattern: wiregen writes them from these constants, and the TS half matches
// each under ECMA-262's u flag, so both engines give one verdict (the shared
// corpus at web/testdata/wirepatterns.json holds them to it).
const (
	// PatternJSONString is the JSON text of a ,string string or enum.
	PatternJSONString = `^"(?:[^"\\\x00-\x1F]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"$`
	// PatternJSONNumber is the JSON text of a ,string float.
	PatternJSONNumber = `^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`
	// PatternJSONInt is a ,string signed integer, and a signed integer map
	// key: the one decimal encoding/json writes, with no "-0".
	PatternJSONInt = `^(?:0|-?[1-9][0-9]*)$`
	// PatternJSONUint is a ,string unsigned integer, and an unsigned integer
	// map key.
	PatternJSONUint = `^(?:0|[1-9][0-9]*)$`
	// PatternJSONBool is the JSON text of a ,string boolean.
	PatternJSONBool = `^(?:true|false)$`
	// PatternHeader is a declared header's value: printable ASCII.
	PatternHeader = `^[\x20-\x7E]*$`
	// PatternAPIVersion is a version as Wire-Version carries it (APIVersion).
	PatternAPIVersion = `^[1-9][0-9]{0,5}\.(?:0|[1-9][0-9]{0,5})$`
	// PatternInstant is a time.Time's text, wherever it crosses: the form
	// Go's writer gives and the TS half's parseInstant reads. That is a
	// four-digit year, two-digit month, day, hour, minute and second,
	// uppercase T and Z, either no fraction or a point and 1 to 9 digits,
	// and Z or a ±hh:mm offset. A text it matches can still name no
	// instant, such as a 30th of February or an hour of 24.
	PatternInstant = `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?(?:Z|[+-][0-9]{2}:[0-9]{2})$`
)

// MaxInstantBytes is the longest text PatternInstant matches, nine
// fraction digits and an offset: 2026-12-23T12:34:56.123456789+01:00.
const MaxInstantBytes = 35

// wirePatterns is an array, not a slice or map, so no importer can extend
// the allow-list behind IsWirePattern.
var wirePatterns = [...]string{
	PatternJSONString, PatternJSONNumber, PatternJSONInt,
	PatternJSONUint, PatternJSONBool, PatternHeader, PatternAPIVersion, PatternInstant,
}

// IsWirePattern reports whether p is one of the eight Pattern constants.
func IsWirePattern(p string) bool {
	return slices.Contains(wirePatterns[:], p)
}
