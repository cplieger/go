package messages

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/cplieger/go/core/textsafe"
)

// words are the page's sentences for messages by language and kind: "fails"
// with {name} for a value, "fails.name" without any, and "other", "more",
// "try" and "over".
//
// A problem of the app has one sentence, "problem.<code>", with no place in
// it; its values follow.
type words map[string]map[string]string

func readWords(file []byte) (words, error) {
	if len(file) == 0 {
		return nil, nil
	}
	var w words
	if err := json.Unmarshal(file, &w); err != nil {
		return nil, errors.New("messages: Words is not the file that cp-message-words writes")
	}
	return w, nil
}

// in gives the sentences of a language such as de-AT, else of de, else of en.
func (w words) in(lang string) map[string]string {
	for have, all := range w {
		if strings.EqualFold(have, lang) {
			return all
		}
	}
	if short, _, long := strings.Cut(lang, "-"); long {
		return w.in(short)
	}
	return w[english]
}

const (
	english    = "en" // what the ways speak while there is no choice of a language
	ofProblems = "problem."
)

var hole = regexp.MustCompile(`\{\w+\}`)

// say is what a message says: the kind of thing it is, without a name, and
// the whole sentence, which is empty when this version has none that fits.
// What comes from elsewhere stays one short line, and tame changes it further.
func say(of map[string]string, k *Kind, values map[string]any, tame func(string) string) (bare, whole string) {
	value := func(name string) (string, bool) {
		v, ok := values[name]
		return tame(textsafe.Line(fmt.Sprint(v), 200)), ok
	}
	bare = cmp.Or(of[k.Name+".name"], of["other"], k.About)
	s := of[k.Name]
	if problem := strings.HasPrefix(k.Name, ofProblems); problem || of == nil { // of is nil for an app without a page
		mark := " \u00b7 "
		bare = cmp.Or(s, k.About)
		s = bare
		for _, name := range slices.Sorted(maps.Keys(values)) {
			v, _ := value(name)
			if !problem {
				v = name + ": " + v
			}
			s, mark = s+mark+v, ", "
		}
		return bare, textsafe.Line(s, 1000)
	}
	all := true
	s = hole.ReplaceAllStringFunc(s, func(name string) string {
		v, ok := value(strings.Trim(name, "{}"))
		all = all && ok
		return v
	})
	if !all { // a file of another version
		return bare, ""
	}
	return bare, textsafe.Line(s, 1000)
}
