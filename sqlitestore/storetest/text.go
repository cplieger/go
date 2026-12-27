package storetest

import (
	"regexp"
	"strings"
)

// These read masked text, so nothing inside a quoted text or a comment counts.
var (
	isStatement = regexp.MustCompile(`(?is)^\s*(?:` + strings.Join([]string{
		`select\b(?:.*\bfrom\b|\s*[-\d?:@$'"(*]|\s*\w+\s*\()`,
		`(?:insert(?:\s+or\s+\w+)?|replace)\s+into\b`,
		`update\b.*\bset\b`,
		`delete\s+from\b`,
		`with\s+(?:recursive\s+)?\S+?\s*(?:\([^)]*\)\s*)?as\b`,
	}, "|") + `)`)
	replaces = regexp.MustCompile(`(?is)^\s*(?:replace\s+into\b|(?:insert|update)\s+or\s+replace\b)`)
)

// masked is sql with a blank for every byte of a comment and of the inside of a
// quoted text or name, at the same places.
func masked(sql string) string {
	out := []byte(sql)
	for i := 0; i < len(sql); {
		end, inside := i+1, 0
		switch {
		case strings.HasPrefix(sql[i:], "--"):
			end = after(sql, i+2, "\n")
			inside = i
		case strings.HasPrefix(sql[i:], "/*"):
			end = after(sql, i+2, "*/")
			inside = i
		case strings.IndexByte("'\"`", sql[i]) >= 0:
			end = after(sql, i+1, sql[i:i+1]) // a doubled quote opens the next text
			inside = i + 1
		case sql[i] == '[':
			end = after(sql, i+1, "]")
			inside = i + 1
		default:
			i = end
			continue
		}
		last := end
		if inside > i {
			last-- // the closing quote stays
		}
		for j := inside; j < last; j++ {
			out[j] = ' '
		}
		i = end
	}
	return string(out)
}

// after is the place behind the next end in s from i on, or the end of s.
func after(s string, i int, end string) int {
	if n := strings.Index(s[min(i, len(s)):], end); n >= 0 {
		return i + n + len(end)
	}
	return len(s)
}

// split cuts sql into its statements.
func split(sql string) (all []string) {
	mask := masked(sql)
	for mask != "" {
		cut := strings.IndexByte(mask, ';') + 1
		if cut == 0 {
			cut = len(mask)
		}
		if strings.Trim(mask[:cut], "; \t\r\n") != "" {
			all = append(all, sql[:cut])
		}
		sql, mask = sql[cut:], mask[cut:]
	}
	return all
}
