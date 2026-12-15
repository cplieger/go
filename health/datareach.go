package health

// dataReachWide is DataReachWide's name, which Codes.Check holds to the
// reach id grammar.
const dataReachWide = "data_reach_wide"

// maxReachID is the longest id a data_reach_wide condition may carry.
const maxReachID = 128

// DataReachWide returns the shared code for a data path whose reach is wider
// than its owner, or cannot be proven. A library and an app each list it in
// their Codes, and Validate admits the equal repeat. An instance's id is a
// fixed name of 1 to 128 bytes of a-z, 0-9, '.', '_', ':' and '-', such as
// "data_dir:folder", never a path. Each call returns a fresh Code.
func DataReachWide() Code {
	return Code{
		Name:    dataReachWide,
		Subject: "path",
		Level:   LevelWarning,
		Facts: []FactSpec{
			{
				Name: "path_kind", Kind: FactText,
				Values:  []string{"folder", "directory", "lock", "data", "export"},
				Meaning: "The kind of data path: a data folder, a store's private directory, lock file or data file, or an export folder.",
			},
			{
				Name: "grant", Kind: FactText,
				Values:  []string{"group", "other", "acl_user", "acl_group", "acl_everyone", "unproven"},
				Meaning: "The widest grant beyond the owner, by mode bits or access-control entry, or unproven when the reach cannot be established.",
			},
		},
		Meaning: "A data path can be reached by principals other than its owner, or its reach cannot be proven.",
	}
}

// reachID reports whether id is at most maxReachID bytes of [a-z0-9._:-].
// The subject rule in Check refuses the empty id.
func reachID(id string) bool {
	if len(id) > maxReachID {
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
