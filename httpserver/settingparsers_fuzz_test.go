package httpserver

import (
	"strconv"
	"strings"
	"testing"
)

// FuzzSettingParserIndexesOnly holds both setting parsers' refusal channel to
// indexes over any operator list: every index is a real index into the entries
// the caller passed, indexes ascend, and the rendering a message embeds carries
// only digits and separators, so no byte of an entry can reach one.
func FuzzSettingParserIndexesOnly(f *testing.F) {
	for _, s := range []string{
		"",
		"\n",
		"  \n \t ",
		"ops.example",
		"ops.example\nbad/entry\n:80\n  ",
		plantedCred(),
		plantedCredURL(),
		"10.0.0.0/8\nnope\nfe80::1%eth0\n10.0.0.0/33\nfe80::/10%eth0",
		":80\nhttp://x",
		"\x00\n\r",
		// entryPositions takes []int and never sees the entries, so the
		// signature is what makes an entry's text unreachable. Digit-only
		// entries are seeded for the parsers' own index arithmetic, not as an
		// oracle over the rendering.
		"1234\n5678\n9",
		strings.Repeat("a", 4096),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		entries := strings.Split(in, "\n")
		_, hostIndexes := ParseHostEntries(entries)
		checkIndexesOnly(t, "ParseHostEntries", entries, hostIndexes)
		_, proxyIndexes := ParseCIDRs(entries)
		checkIndexesOnly(t, "ParseCIDRs", entries, proxyIndexes)
	})
}

// checkIndexesOnly holds one parser's refused indexes and their rendering to
// what makes an entry's text impossible to carry.
func checkIndexesOnly(t *testing.T, parser string, entries []string, indexes []int) {
	t.Helper()
	prev := -1
	for _, idx := range indexes {
		if idx < 0 || idx >= len(entries) {
			t.Fatalf("%s: index %d is outside [0, %d]", parser, idx, len(entries)-1)
		}
		if idx <= prev {
			t.Fatalf("%s: indexes %v do not ascend", parser, indexes)
		}
		prev = idx
		s := strings.TrimSpace(entries[idx])
		if s == "" {
			t.Fatalf("%s: index %d names a blank entry, which is skipped and never refused", parser, idx)
		}
		switch parser {
		case "ParseHostEntries":
			if CanonicalHost(s) != "" {
				t.Fatalf("ParseHostEntries: index %d names %q, which CanonicalHost accepts", idx, s)
			}
		case "ParseCIDRs":
			// The entry is not quoted: a CIDR-shaped entry is the one shape a
			// planted credential takes in this arm.
			if _, ok := parseTrustedPrefix(s); ok {
				t.Fatalf("ParseCIDRs: index %d names an entry parseTrustedPrefix accepts", idx)
			}
		}
	}
	rendered := entryPositions(indexes)
	want := make([]string, len(indexes))
	for i, idx := range indexes {
		want[i] = strconv.Itoa(idx + 1)
	}
	if wantText := strings.Join(want, ", "); rendered != wantText {
		t.Fatalf("%s: entryPositions(%v) = %q, want exactly %q", parser, indexes, rendered, wantText)
	}
}
