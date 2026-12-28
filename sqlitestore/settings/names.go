package settings

// Names returns the names of the sections, in the order of [New].
func (s *Settings) Names() []string {
	all := make([]string, len(s.sections))
	for i, d := range s.sections {
		all[i] = d.about().name
	}
	return all
}
