package secretscan

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// BenchmarkMatch times Match on 4 KiB that matches nothing, so every rule
// that runs reads the whole input: prose from the false-case corpus, and the
// keywords of every rule, which makes every rule run.
func BenchmarkMatch(b *testing.B) {
	var prose, keywords strings.Builder
	all := cases(b)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if strings.HasPrefix(name, "corpus/") {
			prose.WriteString(all[name] + "\n")
		}
	}
	for _, r := range rules {
		keywords.WriteString(strings.Join(r.keywords, " ") + "\n")
	}
	for _, in := range []struct{ name, unit string }{
		{"prose", prose.String()},
		{"keywords", keywords.String()},
	} {
		s := strings.Repeat(in.unit, 4<<10/len(in.unit)+1)[:4<<10]
		if rule, ok := Match(s); ok {
			b.Fatalf("%s input matches %s; the benchmark needs one that matches nothing", in.name, rule)
		}
		b.Run(in.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(s)))
			for b.Loop() {
				Match(s)
			}
		})
	}
}
