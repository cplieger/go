package settings

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
)

// CondInvalid is the code of a section with a stored value that this version does not take.
// [Section.Get] gives none for whatever rests on it.
const CondInvalid = "settings_invalid"

// ConditionCodes are the codes of [Settings.Conditions], for the list of the app. The ID of a
// condition is the name of its section.
func ConditionCodes() health.Codes {
	return health.Codes{{
		Name: CondInvalid, Subject: "settings_section", Level: health.LevelProblem,
		Facts:   []health.FactSpec{{Name: "fields_count", Kind: health.FactNumber, Meaning: "How many values of the section are not valid."}},
		Meaning: "A stored setting is not valid any more, such as after an update. What rests on it does not run, or goes by a safe value, until a person has saved it anew.",
	}}
}

// firstSeen is since when each section is not valid, as far as this start of the app knows.
type firstSeen struct {
	at map[string]time.Time
	mu sync.Mutex
}

// Conditions are the sections with a value that is not valid.
func (s *Settings) Conditions(ctx context.Context, q sqlitestore.Queryer) (all []health.Condition, err error) {
	for _, d := range s.sections {
		bad, err := d.invalid(ctx, q)
		if err != nil {
			return nil, err
		}
		at := map[string]bool{} // two can have something against one field
		for _, f := range bad {
			at[f.Path] = true
		}
		name := d.about().name
		since := s.since.of(name, len(bad) > 0)
		if len(bad) > 0 {
			c := health.Condition{Code: CondInvalid, ID: name, Level: health.LevelProblem, Since: since.UTC().Truncate(time.Second)}
			c.Facts.SetNumber("fields_count", float64(len(at)))
			all = append(all, c)
		}
	}
	return all, nil
}

func (f *firstSeen) of(name string, is bool) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !is {
		delete(f.at, name)
		return time.Time{}
	}
	f.at[name] = cmp.Or(f.at[name], time.Now())
	return f.at[name]
}
