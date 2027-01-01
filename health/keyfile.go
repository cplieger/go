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

// KeyFileGone returns the shared code for a key file that went away while the app runs, which
// still holds the key in memory. It is the opposite of KeyFileMissing for a person: here a
// restart loses the key and with it every stored value, so the file has to be written again
// first. It is urgent. It is listed as KeyFileMissing is.
func KeyFileGone() Code {
	c := keyFileCode("key_file_gone", "Where the key file has to be, as the app is set up.",
		"The key file went away while the app runs. The app still has the key in memory, so write the file again before the app stops: after a restart the stored passwords and keys cannot be read any more. Until then no new one can be stored.")
	c.Urgent, c.unhealthy = true, false
	return c
}

// KeyFileOlder returns the shared code for a key file from before: the right installation, and
// a copy that was made before the key was changed. What was sealed since does not open. Its
// fact later_key_at is the day of the key that is needed, so a person knows which copy to look
// for. It is urgent. It is listed as KeyFileMissing is.
func KeyFileOlder() Code {
	c := keyFileCode("key_file_older", "Where the key file lies.",
		"The key file is one from before, so the app cannot read the passwords and keys it has stored since, and stores no new one until the right file is back.")
	c.Urgent = true
	c.Facts = append(c.Facts, FactSpec{Name: "later_key_at", Kind: FactInstant, Meaning: "Since when the store knows the key that is needed."})
	return c
}

// KeyFileUnusable returns the shared code for a key file that lies at its path and that the app
// cannot read a key out of. Its fact reason says why, since each reason asks a person for
// another step: "damaged" for a file that holds no key, an empty one included, "wrong_owner"
// for one that belongs to another user than the app's, as a copy that root has made,
// "no_access" for one that the app may not read, or a folder it may not write in, and "other". It is urgent. It is listed as
// KeyFileMissing is.
func KeyFileUnusable() Code {
	c := keyFileCode("key_file_unusable", "Where the key file lies.",
		"The key file is there, and the app cannot read a key out of it, so it goes on without the passwords and keys it has stored, and makes no new key, since the stored values need the old one.")
	c.Urgent = true
	c.Facts = append(c.Facts, FactSpec{Name: "reason", Kind: FactText, Values: []string{"damaged", "wrong_owner", "no_access", "other"}, Meaning: "Why it cannot be used."})
	return c
}

func keyFileCode(name, path, meaning string) Code {
	return Code{
		Name: name, Level: LevelProblem, Meaning: meaning,
		Facts: []FactSpec{{Name: "path", Kind: FactText, Meaning: path}}, unhealthy: true,
	}
}
