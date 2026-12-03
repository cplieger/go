package httpserver

import (
	"strconv"
	"strings"
)

// entryNoun names one refused position or several, so a message built around
// entryPositions reads as a sentence either way.
func entryNoun(indexes []int) string {
	if len(indexes) == 1 {
		return "entry"
	}
	return "entries"
}

// entryPositions renders the zero-based indexes a setting parser refused as the
// one-based positions an operator counts, for a message that must name them and
// never the entries' text.
func entryPositions(indexes []int) string {
	var b strings.Builder
	for i, idx := range indexes {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(idx + 1))
	}
	return b.String()
}
