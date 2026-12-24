package health

import "strconv"

const (
	maxID          = 128
	invalidID      = "INVALID" // outside the grammar, so no valid id equals it
	eventInvalidID = "health.series.invalid_id"
)

// idGrammar is ValidID's grammar, as Check's refusal names it.
var idGrammar = "1 to " + strconv.Itoa(maxID) + " bytes of a-z, 0-9, '.', '_', ':' or '-'"

// ValidID reports whether id is a condition id: 1 to 128 bytes of a-z, 0-9,
// '.', '_', ':' and '-'. The empty id is not one. Check each id a setting
// names with it where the setting is read, and refuse the setting with its
// fix named, so no condition carries a bad id.
func ValidID(id string) bool {
	if id == "" || len(id) > maxID {
		return false
	}
	for i := range len(id) {
		b := id[i]
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '.' && b != '_' && b != ':' && b != '-' {
			return false
		}
	}
	return true
}
