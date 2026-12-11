// Package hostile provides fixtures whose text would end a generated
// string or comment early if written unescaped.
package hostile

// Mood is a string enum whose values hold quotes, a backslash, a line
// break, a comment close, a script close and the line separators.
type Mood string

// The values, in declaration order.
const (
	MoodQuote     Mood = "say \"hi\" 'there'"
	MoodBackslash Mood = `back\slash`
	MoodNewline   Mood = "line\nbreak"
	MoodClose     Mood = "*/ export const INJECTED_FIXTURE_1 = 1; /*"
	MoodScript    Mood = "</script>"
	MoodSeparator Mood = "a\u2028b\u2029c"
)

// Card is a reply holding a Mood. */ export const INJECTED_FIXTURE_2 = 1; /* </script>
type Card struct {
	// Mood is the card's mood. */ export const INJECTED_FIXTURE_3 = 1; /*
	Mood Mood `json:"mood"`
}

// Values lists Mood's members.
func (Mood) Values() []string {
	return []string{string(MoodQuote), string(MoodBackslash), string(MoodNewline), string(MoodClose), string(MoodScript), string(MoodSeparator)}
}
