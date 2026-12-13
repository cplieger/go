package words

import "strings"

// Render fills each {name} slot of tpl from slots in one pass, so a value
// holding a slot is never filled again. A name is [a-z0-9_]+; a slot with no
// value renders empty, and a brace that opens no slot is kept as text.
func Render(tpl string, slots map[string]string) string {
	var b strings.Builder
	for {
		i, j, name := nextSlot(tpl)
		if i < 0 {
			b.WriteString(tpl)
			return b.String()
		}
		b.WriteString(tpl[:i])
		b.WriteString(slots[name])
		tpl = tpl[j:]
	}
}

// Slots answers the slot names tpl uses, in order, each once.
func Slots(tpl string) []string {
	var names []string
	seen := map[string]bool{}
	for {
		i, j, name := nextSlot(tpl)
		if i < 0 {
			return names
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		tpl = tpl[j:]
	}
}

// nextSlot answers the first slot's start and end offsets and its name, or
// -1 when tpl holds none.
func nextSlot(tpl string) (start, end int, name string) {
	off := 0
	for {
		i := strings.IndexByte(tpl[off:], '{')
		if i < 0 {
			return -1, -1, ""
		}
		i += off
		j := i + 1
		for j < len(tpl) && isNameByte(tpl[j]) {
			j++
		}
		if j > i+1 && j < len(tpl) && tpl[j] == '}' {
			return i, j + 1, tpl[i+1 : j]
		}
		off = i + 1
	}
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
}
