package webhook

import (
	"strings"
	"unicode/utf8"
)

// limit is how long a place may be, in the service's own count. The zero value
// is no limit.
type limit struct {
	Characters int `json:"characters"`
	Bytes      int `json:"bytes"`
}

const cutMark = "…"

// size is the length of s in the unit of l. Characters are UTF-16 units, which
// is the most any service counts for a character.
func (l limit) size(s string) int {
	if l.Bytes > 0 {
		return len(s)
	}
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

func (l limit) most() int { return max(l.Characters, l.Bytes) }

// over is how much of s is too much.
func (l limit) over(s string) int {
	if l == (limit{}) {
		return 0
	}
	return l.size(s) - l.most()
}

// cut shortens s so that its size is at most n, the mark included. No sign that
// k holds down is left without what holds it.
func (l limit) cut(s string, n int, k markup) string {
	n -= l.size(cutMark)
	if n <= 0 {
		return ""
	}
	end := 0
	for end < len(s) {
		step := k.step(s[end:])
		n -= l.size(s[end : end+step])
		if n < 0 {
			break
		}
		end += step
	}
	kept := strings.TrimRight(s[:end], " \n")
	if kept == "" {
		return ""
	}
	return kept + cutMark
}

func runeLen(s string) int {
	_, n := utf8.DecodeRuneInString(s)
	return n
}
