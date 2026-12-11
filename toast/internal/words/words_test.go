package words

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestClip(t *testing.T) {
	cases := []struct {
		name, in, want string
		n              int
	}{
		{name: "within its cap", in: "Sonarr", n: 8, want: "Sonarr"},
		{name: "at its cap", in: "abcd", n: 4, want: "abcd"},
		{name: "over its cap", in: "abcdef", n: 4, want: "abc…"},
		{name: "four-byte runes on a rune boundary", in: "😀😀😀😀😀", n: 3, want: "😀😀…"},
		{name: "a newline", in: "one\ntwo", n: 32, want: "one two"},
		{name: "a carriage return", in: "one\rtwo", n: 32, want: "one two"},
		{name: "a control character", in: "a\x1b[31mb", n: 32, want: "a [31mb"},
		{name: "a bidi override", in: "abc\u202Edef", n: 32, want: "abc def"},
		{name: "a line separator", in: "a\u2028b", n: 32, want: "a b"},
		{name: "a zero cap", in: "abc", n: 0, want: ""},
		{name: "a cap of one over it", in: "ab", n: 1, want: "…"},
		{name: "a long value bounded", in: strings.Repeat("é", 1000), n: 5, want: "éééé…"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Clip(c.in, c.n); got != c.want {
				t.Errorf("Clip(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
			}
		})
	}
}

func TestRender(t *testing.T) {
	cases := []struct {
		name, tpl, want string
		slots           map[string]string
	}{
		{name: "fills each slot", tpl: "{n} from {arr}", slots: map[string]string{"n": "4", "arr": "Sonarr"}, want: "4 from Sonarr"},
		{name: "a value holding a slot is not filled again", tpl: "{a} {b}", slots: map[string]string{"a": "{b}", "b": "x"}, want: "{b} x"},
		{name: "a slot with no value renders empty", tpl: "[{gone}]", slots: nil, want: "[]"},
		{name: "a brace that opens no slot stays", tpl: "{ x } {X} {} {a", slots: map[string]string{"a": "y"}, want: "{ x } {X} {} {a"},
		{name: "a brace before a slot", tpl: "{{a}}", slots: map[string]string{"a": "y"}, want: "{y}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Render(c.tpl, c.slots); got != c.want {
				t.Errorf("Render(%q) = %q, want %q", c.tpl, got, c.want)
			}
		})
	}
}

func TestSlots(t *testing.T) {
	got := Slots("{n} {arr_name} {n} {0} {Bad} {list}")
	want := []string{"n", "arr_name", "0", "list"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Slots = %q, want %q", got, want)
	}
}

var english = DateForms{
	Weekdays: [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
	Months:   [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
	Week:     "{weekday} {time}",
	Date:     "{day} {month}",
	Year:     "{day} {month} {year}",
}

func TestDate(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 18, 10, 0, 0, 0, paris) // a Friday
	at := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 21, 14, 0, 0, paris) }
	cases := []struct {
		at   time.Time
		name string
		want string
	}{
		{name: "the reader's today", at: at(2026, time.December, 18), want: "21:14"},
		{name: "3 days off", at: at(2026, time.December, 15), want: "Tue 21:14"},
		{name: "6 days ahead", at: at(2026, time.December, 24), want: "Thu 21:14"},
		{name: "7 days off", at: at(2026, time.December, 11), want: "11 Dec"},
		{name: "10 days off", at: at(2026, time.December, 8), want: "8 Dec"},
		{name: "another year", at: at(2025, time.December, 7), want: "7 Dec 2025"},
		{name: "rendered in the reader's zone", at: time.Date(2026, time.December, 18, 20, 14, 0, 0, time.UTC), want: "21:14"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Date(c.at, now, paris, &english); got != c.want {
				t.Errorf("Date = %q, want %q", got, c.want)
			}
		})
	}
	t.Run("23 hours off on another date takes the week form", func(t *testing.T) {
		early := time.Date(2026, time.December, 18, 0, 30, 0, 0, paris)
		got := Date(early.Add(-23*time.Hour), early, paris, &english)
		if got != "Thu 01:30" {
			t.Errorf("Date = %q, want %q", got, "Thu 01:30")
		}
	})
}

var lists = ListForms{Two: "{0} and {1}", Middle: "{0}, {1}", End: "{0} and {1}", More: "{list} and {more} more"}

func TestJoin(t *testing.T) {
	cases := []struct {
		name  string
		want  string
		items []string
	}{
		{name: "none", items: nil, want: ""},
		{name: "one", items: []string{"a"}, want: "a"},
		{name: "two", items: []string{"a", "b"}, want: "a and b"},
		{name: "four", items: []string{"a", "b", "c", "d"}, want: "a, b, c and d"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Join(c.items, lists); got != c.want {
				t.Errorf("Join = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCounts(t *testing.T) {
	got := Counts([]Count{
		{N: 4, One: "{n} imported", Other: "{n} imported"},
		{N: 0, One: "{n} failed", Other: "{n} failed"},
		{N: 1, One: "{n} ignored", Other: "{n} ignored ones"},
		{N: 2, One: "{n} gone one", Other: "{n} gone"},
	}, lists)
	if want := "4 imported, 1 ignored and 2 gone"; got != want {
		t.Errorf("Counts = %q, want %q", got, want)
	}
}

func TestList(t *testing.T) {
	t.Run("no value left over", func(t *testing.T) {
		if got := List([]string{"x", "y"}, 0, lists, ""); got != "x and y" {
			t.Errorf("List = %q", got)
		}
	})
	t.Run("and 1 more", func(t *testing.T) {
		if got := List([]string{"x", "y"}, 1, lists, ""); got != "x and y and 1 more" {
			t.Errorf("List = %q", got)
		}
	})
	t.Run("an entry's more form replaces the language's", func(t *testing.T) {
		if got := List([]string{"x"}, 3, lists, "{list} (+{more})"); got != "x (+3)" {
			t.Errorf("List = %q", got)
		}
	})
}

func FuzzRender(f *testing.F) {
	f.Add("{fact} was imported", "Sonarr")
	f.Add("{fact}", "line\nbreak\u202E\x1b")
	f.Add("{fact}{fact}{fact}", strings.Repeat("😀", 100))
	f.Add("\u2029{fact}", "{fact}")
	f.Fuzz(func(t *testing.T, tpl, fact string) {
		out := Clip(Render(tpl, map[string]string{"fact": Clip(fact, 32)}), TitleCap)
		if n := utf8.RuneCountInString(out); n > TitleCap {
			t.Fatalf("%d runes, over the %d cap", n, TitleCap)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8: %q", out)
		}
		for _, r := range out {
			if r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f || r >= 0x202a && r <= 0x202e ||
				r >= 0x2066 && r <= 0x2069 || r == 0x2028 || r == 0x2029 || r == 0x200e || r == 0x200f || r == 0x061c {
				t.Fatalf("unsafe rune %U in %q", r, out)
			}
		}
	})
}

func TestWidest(t *testing.T) {
	cases := []struct {
		at   time.Time
		name string
		want string
	}{
		{name: "the year form is widest", at: time.Date(2026, time.December, 28, 21, 14, 0, 0, time.UTC), want: "28 Dec 2026"},
		{name: "a week form wider than the year form", at: time.Date(2026, time.January, 2, 21, 14, 0, 0, time.UTC), want: "a long weekday Fri 21:14"},
	}
	wide := english
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &english
			if c.at.Month() == time.January {
				wide.Week = "a long weekday {weekday} {time}"
				f = &wide
			}
			if got := Widest(c.at, f); got != c.want {
				t.Errorf("Widest = %q, want %q", got, c.want)
			}
		})
	}
}
