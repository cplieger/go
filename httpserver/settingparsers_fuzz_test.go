package httpserver

import (
	"strings"
	"testing"
)

// FuzzSettingParserIndexesOnly holds both setting parsers' refusal channel to
// indexes over any operator list: every index is a real index into the entries
// the caller passed, and indexes ascend.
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
		// Digit-only entries are seeded for the parsers' own index arithmetic.
		"1234\n5678\n9",
		strings.Repeat("a", 4096),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		entries := strings.Split(in, "\n")
		_, hostIndexes := ParseHostEntries(entries)
		checkIndexesOnly(t, "ParseHostEntries", entries, hostIndexes)
		_, proxyIndexes := parseProxies(entries)
		checkIndexesOnly(t, "parseProxies", entries, proxyIndexes)
	})
}

// checkIndexesOnly holds one parser's refused indexes to real, ascending,
// non-blank positions its parse refuses.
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
		case "parseProxies":
			// The entry is not quoted: a CIDR-shaped entry is the one shape a
			// planted credential takes in this arm.
			if _, ok := parseTrustedPrefix(s); ok {
				t.Fatalf("parseProxies: index %d names an entry parseTrustedPrefix accepts", idx)
			}
		}
	}
}
