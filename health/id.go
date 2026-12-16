package health

// maxID is the longest condition id, in bytes.
const maxID = 128

// idGrammar is ValidID's grammar, as an error names it.
const idGrammar = "1 to 128 bytes of a-z, 0-9, '.', '_', ':' or '-'"

// invalidID is the id Series emits in place of one outside the grammar.
const invalidID = "invalid"

// eventInvalidID is the event Series logs for a code that had an id outside
// the grammar.
const eventInvalidID = "health.series.invalid_id"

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
