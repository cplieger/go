package health

// dataReachWide is DataReachWide's name.
const dataReachWide = "data_reach_wide"

// DataReachWide returns the shared code for a data path whose reach is wider
// than its owner, or cannot be proven. A library and an app each list it in
// their Codes, and Validate admits the equal repeat. An instance's id is a
// fixed name such as "data_dir:folder", never a path. Each call returns a fresh Code.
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
