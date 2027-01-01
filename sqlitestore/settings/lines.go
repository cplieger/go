package settings

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/cplieger/go/sqlitestore"
)

// Lines says how the settings are, one line for each section, for a person at a console: the
// values as this version reads them, whether anybody has saved them, what a backup offers in
// their place, and of each secret only whether it is there. Of an address it has the server
// alone, since the rest can hold a key.
func (s *Settings) Lines(ctx context.Context, q sqlitestore.Queryer) ([]string, error) {
	all := make([]string, 0, len(s.sections))
	for _, d := range s.sections {
		line, err := d.line(ctx, q)
		if err != nil {
			return nil, err
		}
		all = append(all, line)
	}
	return all, nil
}

func (s *Section[T]) line(ctx context.Context, q sqlitestore.Queryer) (string, error) {
	st, err := s.Stored(ctx, q)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(st.Value)
	if err != nil {
		return "", err
	}
	all := []string{s.Name + ": " + servers(body)}
	if st.isNew {
		all[0] += " (as it comes with the app)"
	}
	for _, x := range s.Secrets {
		switch st.Secrets[x.Name] {
		case Usable:
			all = append(all, x.Name+" is set")
		case Again:
			all = append(all, x.Name+" has to be given again")
		}
	}
	l := strings.Join(all, ", ")
	if len(st.Invalid) > 0 {
		var bad []string
		for _, f := range st.Invalid {
			bad = append(bad, f.Path)
		}
		slices.Sort(bad)
		l += ". Not valid, so the app does not go by it: " + strings.Join(slices.Compact(bad), ", ")
	}
	if st.Offered != nil {
		offered, err := json.Marshal(st.Offered)
		if err != nil {
			return "", err
		}
		l += "\n    the backup has " + servers(offered) + ", which does not count"
	}
	return l, nil
}

var address = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://(?:[^"\\\s]|\\.)*`)

// servers cuts each address in a text down to its server.
func servers(body []byte) string {
	return address.ReplaceAllStringFunc(string(body), func(a string) string {
		scheme, rest, _ := strings.Cut(a, "://")
		host := rest
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			host = rest[:i]
		}
		short := scheme + "://" + host[strings.LastIndex(host, "@")+1:]
		if short == strings.TrimSuffix(a, "/") {
			return a
		}
		return short + "/..."
	})
}
