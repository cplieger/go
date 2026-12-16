package health

import "strconv"

const (
	maxID          = 128
	invalidID      = "invalid"
	eventInvalidID = "health.series.invalid_id"
)

// idGrammar is ValidID's grammar, as Check's refusal names it.
var idGrammar = "1 to " + strconv.Itoa(maxID) + " bytes of a-z, 0-9, '.', '_', ':' or '-'"

// ValidID reports whether id is a condition id: 1 to 128 bytes of a-z, 0-9,
// '.', '_', ':' and '-'. The empty id is not one. A setting that names an id
// is checked against it where it enters, so the setting is refused with its
// fix named before any condition carries the id.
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
