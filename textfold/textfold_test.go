package textfold_test

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/textfold"
	"golang.org/x/text/unicode/norm"
)

// Stores keep folds, so a pair here changes only with a new main version.
func TestFold(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                            "",
		"already plain 123 - _ %":     "already plain 123 - _ %",
		"Pokémon":                     "pokemon",
		"POKE\u0301MON":               "pokemon",
		"Ocean's Eleven":              "oceans eleven",
		"Ocean’s ‘Eleven’ rock ʼn":    "oceans eleven rock n",
		"Straße STRASSE ẞ":            "strasse strasse ss",
		"Ångström naïve façade Čapek": "angstrom naive facade capek",
		"Việt Nam":                    "viet nam",
		"İstanbul DIŞ dış":            "istanbul dis dis",
		"ὈΔΥΣΣΕΎΣ Ὀδυσσεύς":           "οδυσσευσ οδυσσευσ",
		"ᾳ ΐ":                         "α ι",
		"SPY×FAMILY ×\u0308":          "spyxfamily x",
		"Kış Uykusu":                  "kis uykusu",
		"Æon Flux":                    "aeon flux",
		"Le Cœur des hommes":          "le coeur des hommes",
		"Wołyń":                       "wolyn",
		"Đất phương Nam":              "dat phuong nam",
		"Ǿǽ Þór Guðrún ħŧ":            "oae thor gudrun ht",
		"Ї ї Ў е\u0306\u0308":         "ї ї ў \u04d7",
		"a\u20dd a\u302e'\u0334":      "a a",
		"Ø ø Ł ł Đ đ Æ":               "o o l l d d ae",
		"が か パン ハン ガ":                 "が か パン ハン ガ",
		"か\u3099 ｶﾞ":                  "が ガ",
		"Йод иод ёлка Ё":              "йод иод елка е",
		"한국 \u1112\u1161\u11ab":       "한국 한",
		"ไม่ है":                      "ไม่ है",
		"\u05e9\u05c1\u05b8\u05dc\u05d5\u05b9\u05dd \u05e9\u05c2":                                "\u05e9\u05dc\u05d5\u05dd \u05e9",
		"\u0627\u0644\u0631\u0651\u0650\u0633\u0627\u0644\u0629 \u0623\u062d\u0645\u062f \u0622": "\u0627\u0644\u0631\u0633\u0627\u0644\u0629 \u0623\u062d\u0645\u062f \u0622",
		"замо\u0301к ѓ ќ е\u0301 ѐ":                                                              "замок ѓ ќ е ѐ",
		"I ❤\ufe0f NY ❤":                                                                         "i ❤ ny ❤",
		"a\u200bb \u200fא\u200e co\u00adop":                                                      "ab א coop",
		"〜 \uff5e ~":                                                                             "~ ~ ~",
		"〜\u0301":                                                                                "~\u0301",
		"Hawai\u02bbi Hawai'i Ocean\u00b4s Ocean`s":                                              "hawaii hawaii oceans oceans",
		"ג\u05f3ורג\u05f3 ג'ורג'":                                                                "גורג גורג",
		"Spider\u2010Man Spider\u2011Man":                                                        "spider-man spider-man",
		"Impossible \u2013 Fallout \u2014 \u22121":                                               "impossible - fallout - -1",
		"צה\u05f4ל צה\"ל":                                                                        "צה\"ל צה\"ל",
		"«So» \u301dso\u301f":                                                                    "\"so\" \"so\"",
		"a\u2e3ab \u05d0\u05be\u05d1 \u2015":                                                     "a-b \u05d0-\u05d1 -",
		"\u201cSo\u201d \u201eso\u201f 5\u2033":                                                  "\"so\" \"so\" 5",
		"Ｆａｔｅ／ｓｔａｙ":                                                                              "fate/stay",
		"ﬁlm №5 x² ½ …":                                                                          "film no5 x2 1/2 ...",
		"≠ =\u0338":                                                                              "≠ ≠",
		"Spider-Man: No. 1 (2021) Wall·E":                                                        "spider-man: no. 1 (2021) wall·e",
		"a\xffb":                                                                                 "a\ufffdb",
		"\u0301e":                                                                                "\u0301e",
	} {
		if got := textfold.Fold(in); got != want {
			t.Errorf("Fold(%q) = %q, want %q", in, got, want)
		}
	}
}

// The tables of Unicode decide what a fold is, and apps store folds. When this fails, a
// new version of them has come: hold the fold of every character the old one had against
// the last release, and keep each that differs, before you write the new number here.
func TestUnicodeVersion(t *testing.T) {
	t.Parallel()
	if unicode.Version != "17.0.0" || norm.Version != "17.0.0" {
		t.Errorf("Unicode %s in Go and %s in x/text, want 17.0.0, for which every fold was looked at", unicode.Version, norm.Version)
	}
}

// Every character folds to a text that stays, and its capital folds to the same.
func TestFoldOfEveryCharacter(t *testing.T) {
	t.Parallel()
	for r := range unicode.MaxRune + 1 {
		if !utf8.ValidRune(r) || r == 0x345 { // a mark whose capital is a letter
			continue
		}
		got := textfold.Fold(string(r))
		for name, other := range map[string]string{"its fold": got, "its capital": string(unicode.ToUpper(r)), "its small form": string(unicode.ToLower(r))} {
			if o := textfold.Fold(other); o != got {
				t.Errorf("Fold(%q U+%04X) = %q, and of %s %q = %q", r, r, got, name, other, o)
			}
		}
	}
}

func TestFoldGivesAPlainTextBack(t *testing.T) {
	const plain = "nothing here has to change"
	if n := testing.AllocsPerRun(100, func() { textfold.Fold(plain) }); n != 0 {
		t.Errorf("Fold of a plain text allocates %v times, want 0", n)
	}
}

// FuzzFold holds that a fold is its own, and that neither case nor the way an accent is
// written changes it.
func FuzzFold(f *testing.F) {
	for _, s := range []string{"Pokémon", "Straße", "ὈΔΥΣΣΕΎΣ", "ｶﾞ", "İı", "\u0345", "ŉǰ", "ﷺ", "a\xff\u0301", "\u1e9e\u0301", "'\u0301", "A'\u0651", "\xf0\u0155", "\u0f73\u0f71", "a\u302e'\u0334", "か\u302e'\u0334", "е\u0306\u0308", "×\u0308", "〜\u0301", "❤\ufe0f", "a\u00ad\u0301", "か\u200b\u3099", "\u00b4\u0301", "\u0634\u064e\u0654", "\u05e9\u05c1", "\u034f\u0301", "\u1ffd", "к\u0301\u00b4\u0301"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := textfold.Fold(s)
		if !utf8.ValidString(got) || !norm.NFC.IsNormalString(got) {
			t.Fatalf("Fold(%q) = %q, not UTF-8 in one form", s, got)
		}
		if strings.ContainsAny(got, "'‘’‛ʼʻ′׳`\u00b4\u00ad\u200d\ufe0f") {
			t.Fatalf("Fold(%q) = %q, with an apostrophe", s, got)
		}
		if again := textfold.Fold(got); again != got {
			t.Fatalf("Fold(%q) = %q, and of that %q", s, got, again)
		}
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0x345) {
			return // U+0345 is a mark whose capital is a letter
		}
		for name, other := range map[string]string{"lower": strings.ToLower(s), "upper": strings.ToUpper(s), "composed": norm.NFC.String(s), "taken apart": norm.NFD.String(s)} {
			if o := textfold.Fold(other); o != got {
				t.Fatalf("Fold(%q) = %q, and %s %q = %q", s, got, name, other, o)
			}
		}
	})
}
