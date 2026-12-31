package health

// KeyFileMissing returns the shared code for a key file that is gone while something sealed
// with its key is still stored. No key file and nothing sealed is a first start and no
// condition. A library and an app each list it in their Codes, and Validate admits the equal
// repeat. Each call returns a fresh Code.
func KeyFileMissing() Code {
	return keyFileCode("key_file_missing", "Where the key file has to be, as the app is set up.",
		"The key file is gone, so the app goes on without the passwords and keys it has stored, and makes no new key, since the stored values need the old one.")
}

// KeyFileForeign returns the shared code for a key file that is there and holds another key
// than the one the stored values were sealed with, such as that of another installation. It
// is listed as KeyFileMissing is.
func KeyFileForeign() Code {
	return keyFileCode("key_file_foreign", "Where the key file lies.",
		"The key file belongs to another installation, so the app cannot read the passwords and keys it has stored, and goes on without them.")
}

func keyFileCode(name, path, meaning string) Code {
	return Code{
		Name: name, Level: LevelProblem, Meaning: meaning,
		Facts: []FactSpec{{Name: "path", Kind: FactText, Meaning: path}},
	}
}
