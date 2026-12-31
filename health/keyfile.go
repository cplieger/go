package health

// KeyFileMissing returns the shared code for a key file that is gone while something sealed
// with its key is still stored. No key file and nothing sealed is a first start and no
// condition. A library and an app each list it in their Codes, and Validate admits the equal
// repeat. Each call returns a fresh Code.
func KeyFileMissing() Code {
	return Code{
		Name:  "key_file_missing",
		Level: LevelProblem,
		Facts: []FactSpec{
			{Name: "path", Kind: FactText, Meaning: "Where the key file has to be, as the app is set up."},
		},
		Meaning: "The key file is gone, so the app cannot read the passwords and keys it has stored, and goes on without them. It makes no new key by itself, since the old ones could never be read again.",
	}
}
