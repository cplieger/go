package toast_test

import (
	"fmt"

	"github.com/cplieger/go/toast"
)

// A table with one kind: a toast for the person who started an import,
// once it finishes.
func ExampleCheckTable() {
	table := &toast.Table{
		Default:    "standard",
		Presets:    []toast.Preset{{ID: "standard", Label: "preset.standard", Description: "preset.standard.about"}},
		Categories: []toast.Category{{ID: "jobs", Label: "category.jobs"}},
		Kinds: []toast.Kind{{
			Name:      "import.finished",
			Label:     "label.import",
			Category:  "jobs",
			Preset:    "standard",
			Level:     toast.Info,
			Tone:      toast.ToneSuccess,
			Receivers: toast.RuleStarter,
			Read:      "jobs.read",
			Route:     "/jobs/{job}",
			Words:     "import.finished",
			Facts:     []toast.Fact{{Name: "job", Cap: 12}, {Name: "series", Cap: 40}},
			Why:       "the person started the import",
		}},
		Words: toast.Words{
			Default: "en",
			Entries: map[string]map[string]toast.Entry{"en": {
				"import.finished":       {Title: "Import finished", Body: "{series} is in your library."},
				"label.import":          {Title: "Finished imports"},
				"preset.standard":       {Title: "Standard"},
				"preset.standard.about": {Title: "What most people want to know"},
				"category.jobs":         {Title: "Jobs"},
			}},
			Lists:    map[string]toast.ListForms{"en": {Two: "{0} and {1}", Middle: "{0}, {1}", End: "{0} and {1}", More: "{list} and {more} more"}},
			Dates:    map[string]toast.DateForms{"en": {Week: "{weekday} {time}", Date: "{day} {month}", Year: "{day} {month} {year}"}},
			Late:     map[string]toast.LateForms{"en": {TitleOne: "Late: {title}", TitleOther: "{n} late notices", BodyOne: "Sent while you were away.", BodyOther: "{n} sent while you were away."}},
			Fallback: map[string]toast.Entry{"en": {Title: "{app} has an update", Body: "Open {app} to see it."}},
			Locked:   map[string]toast.Entry{"en": {Title: "Account security notice", Body: "Open {app} to see it."}},
			Capped:   map[string]toast.Entry{"en": {Title: "1 more toast from {app}", TitleOther: "{n} more toasts from {app}", Body: "Open {app} to see it."}},
		},
	}
	fmt.Println(toast.CheckTable(table))
	// Output: <nil>
}
