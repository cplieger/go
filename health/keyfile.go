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
		Meaning: "The key file is gone, so the app goes on without the passwords and keys it has stored, and makes no new key, since the stored values need the old one.",
	}
}

// KeyFileForeign returns the shared code for a key file that is there and holds another key
// than the one the stored values were sealed with, such as that of another installation. A
// library and an app each list it in their Codes, and Validate admits the equal repeat. Each
// call returns a fresh Code.
func KeyFileForeign() Code {
	return Code{
		Name:  "key_file_foreign",
		Level: LevelProblem,
		Facts: []FactSpec{
			{Name: "path", Kind: FactText, Meaning: "Where the key file lies."},
		},
		Meaning: "The key file belongs to another installation, so the app cannot read the passwords and keys it has stored, and goes on without them.",
	}
}
