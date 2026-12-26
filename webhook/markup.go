package webhook

import "strings"

// markup is how a service reads a text.
type markup string

const (
	markupNone     markup = "none"
	markupMarkdown markup = "markdown"
	markupSlack    markup = "slack"
)

func (k markup) valid() bool {
	return k == markupNone || k == markupMarkdown || k == markupSlack
}

// afterAt stands behind an "@" so that no service reads a call for everybody in it.
const afterAt = "\u200b"

var (
	markdownSigns = strings.NewReplacer(
		`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`,
		"[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`, "#", `\#`, "@", "@"+afterAt,
	)
	slackSigns = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

// harmless takes the force out of the signs of s that the service reads.
func (k markup) harmless(s string, from origin) string {
	switch {
	case from == ours:
		return s
	case k == markupSlack:
		return slackSigns.Replace(s)
	case k == markupMarkdown && from == foreign:
		return markdownSigns.Replace(s)
	default:
		return s
	}
}

// step is the length in bytes of the first sign of s that must stay whole: a
// backslash with what it holds down, a Slack entity, or one character.
func (k markup) step(s string) int {
	switch {
	case k == markupMarkdown && len(s) > 1 && s[0] == '\\':
		return 1 + runeLen(s[1:])
	case k == markupSlack && s[0] == '&':
		if i := strings.IndexByte(s[:min(len(s), len("&amp;"))], ';'); i > 0 {
			return i + 1
		}
	}
	return runeLen(s)
}
