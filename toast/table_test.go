package toast_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func kindOf(t *testing.T, tb *toast.Table, name string) *toast.Kind {
	t.Helper()
	for i := range tb.Kinds {
		if tb.Kinds[i].Name == name {
			return &tb.Kinds[i]
		}
	}
	t.Fatalf("no kind %q in the fixture", name)
	return nil
}

func entry(tb *toast.Table, lang, key string, edit func(*toast.Entry)) {
	e := tb.Words.Entries[lang][key]
	edit(&e)
	tb.Words.Entries[lang][key] = e
}

func TestCheckTable(t *testing.T) {
	t.Run("the fixture table passes", func(t *testing.T) {
		if err := toast.CheckTable(testdata.Table()); err != nil {
			t.Errorf("CheckTable(fixture) = %v", err)
		}
	})
	t.Run("a fold with Window 0 passes as 2 minutes", func(t *testing.T) {
		tb := testdata.Table()
		kindOf(t, tb, testdata.KindReleaseFold).Fold.Window = 0
		if err := toast.CheckTable(tb); err != nil {
			t.Errorf("CheckTable = %v", err)
		}
	})
	t.Run("an aligned fold with Window 0 passes", func(t *testing.T) {
		tb := testdata.Table()
		kindOf(t, tb, testdata.KindReviewFold).Fold.Window = 0
		if err := toast.CheckTable(tb); err != nil {
			t.Errorf("CheckTable = %v", err)
		}
	})
	t.Run("a nil table", func(t *testing.T) {
		if err := toast.CheckTable(nil); err == nil {
			t.Error("CheckTable(nil) = nil")
		}
	})
	t.Run("every refusal is reported at once", func(t *testing.T) {
		tb := testdata.Table()
		kindOf(t, tb, testdata.KindImport).Route = ""
		kindOf(t, tb, testdata.KindMention).Read = ""
		err := toast.CheckTable(tb)
		for _, want := range []string{`kind "import.done": no Route`, `kind "mention": no Read`} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("CheckTable = %v, want it to hold %q", err, want)
			}
		}
		var joined interface{ Unwrap() []error }
		if !errors.As(err, &joined) || len(joined.Unwrap()) != 2 {
			t.Errorf("CheckTable = %v, want two joined errors", err)
		}
	})
	for _, c := range refusals(t) {
		t.Run(c.name, func(t *testing.T) {
			tb := testdata.Table()
			c.mutate(tb)
			err := toast.CheckTable(tb)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("CheckTable = %v, want it to hold %q", err, c.want)
			}
		})
	}
}

type refusal struct {
	mutate func(*toast.Table)
	name   string
	want   string
}

func refusals(t *testing.T) []refusal {
	k := func(tb *toast.Table, name string) *toast.Kind { return kindOf(t, tb, name) }
	long := strings.Repeat("x", 41)
	return []refusal{
		{name: "a duplicate name", want: `kind "import.done": duplicate name`, mutate: func(tb *toast.Table) {
			tb.Kinds = append(tb.Kinds, *k(tb, testdata.KindImport))
		}},
		{name: "a malformed name", want: `kind "Import": malformed name`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Name = "Import"
		}},
		{name: "a name over 48 bytes", want: "malformed name", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Name = strings.Repeat("a", 49)
		}},
		{name: "the reserved reply name", want: `kind "reply": the name is toast's built-in kind`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Name = "reply"
		}},
		{name: "the reserved capped name", want: `kind "capped": the name is toast's built-in kind`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Name = "capped"
		}},
		{name: "no Why", want: `kind "import.done": no Why`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Why = " "
		}},
		{name: "no Route", want: `kind "import.done": no Route`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Route = ""
		}},
		{name: "a Route that is not root-relative", want: "is not root-relative", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Route = "//evil.example/{job}"
		}},
		{name: "a Route with a tab before a second slash", want: "is not root-relative", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Route = "/\t/evil.example/{job}"
		}},
		{name: "no Category", want: `kind "import.done": category "" is not declared`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Category = ""
		}},
		{name: "an undeclared category", want: `category "other" is not declared`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Category = "other"
		}},
		{name: "no Read", want: `kind "import.done": no Read`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Read = ""
		}},
		{name: "no default-language words", want: `kind "import.done": no words "import.missing" in the default language`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Words = "import.missing"
		}},
		{name: "no Label", want: `kind "import.done": no Label`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Label = ""
		}},
		{name: "a Label with no default-language words", want: `kind "import.done": no label words "label.missing" in the default language`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Label = "label.missing"
		}},
		{name: "no default-language nameless words", want: `no nameless words "mention.gone"`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindMention).Private = "mention.gone"
		}},
		{name: "a sample title over 40", want: "Title is 41 characters, over 40", mutate: func(tb *toast.Table) {
			entry(tb, "ja", testdata.KindArrDown, func(e *toast.Entry) {
				e.Title = "{arr}" + strings.Repeat("に", 17)
				e.Samples = []map[string]any{{"arr": strings.Repeat("あ", 30), "code": "x"}}
			})
		}},
		{name: "a sample body over 120", want: "Body is 121 characters, over 120", mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindItemFailed, func(e *toast.Entry) { e.Body = strings.Repeat("b", 121) })
		}},
		{name: "a sample clipped at its fact's cap", want: "Title is 41 characters, over 40", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Facts[0].Cap = 34
			entry(tb, "en", testdata.KindItemFailed, func(e *toast.Entry) {
				e.Samples = []map[string]any{{"item": strings.Repeat("i", 100)}}
			})
		}},
		{name: "a sample time with the widest date form", want: "Body is 121 characters, over 120", mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindImport, func(e *toast.Entry) {
				e.Body = strings.Repeat("b", 110) + "{finished}"
				e.Samples = []map[string]any{{"finished": time.Date(2025, time.December, 17, 21, 14, 0, 0, time.UTC)}}
			})
		}},
		{name: "a sample of a fact type a raise cannot carry", want: "has type float64", mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindItemFailed, func(e *toast.Entry) {
				e.Samples = []map[string]any{{"item": 1.5}}
			})
		}},
		{name: "an Action over 16", want: "Action is 17 characters, over 16", mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindItemFailed, func(e *toast.Entry) { e.Action = strings.Repeat("a", 17) })
		}},
		{name: "LockedBoth outside account_security", want: `kind "security.password_changed": LockedBoth outside the account_security category`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPassword).Category = testdata.CategoryJobs
		}},
		{name: "LockedInApp on an app kind", want: "LockedInApp is the reply kind's alone", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Locked = toast.LockedInApp
		}},
		{name: "an undeclared Level", want: "is not Critical, Important or Info", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Level = 0
		}},
		{name: "an undeclared preset", want: `preset "loud" is not declared`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindImport).Preset = "loud"
		}},
		{name: "an undeclared default preset", want: `default preset "loud" is not declared`, mutate: func(tb *toast.Table) {
			tb.Default = "loud"
		}},
		{name: "an undeclared filter", want: `filter "host" is not declared`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPushFailed).Filter = "host"
		}},
		{name: "a Fallback title over 40", want: "en Fallback title is 41 runes, over 40", mutate: func(tb *toast.Table) {
			tb.Words.Fallback["en"] = toast.Entry{Title: long, Body: "Open it."}
		}},
		{name: "a Fallback body over 60", want: "ja Fallback body is 61 runes, over 60", mutate: func(tb *toast.Table) {
			tb.Words.Fallback["ja"] = toast.Entry{Title: "更新", Body: strings.Repeat("本", 61)}
		}},
		{name: "a LateForms string over 40", want: "ja Late form is 41 runes, over 40", mutate: func(tb *toast.Table) {
			l := tb.Words.Late["ja"]
			l.BodyOther = strings.Repeat("遅", 41)
			tb.Words.Late["ja"] = l
		}},
		{name: "no Fallback in the default language", want: "no Fallback words in the default language", mutate: func(tb *toast.Table) {
			delete(tb.Words.Fallback, "en")
		}},
		{name: "no Late forms in the default language", want: "no Late forms in the default language", mutate: func(tb *toast.Table) {
			delete(tb.Words.Late, "en")
		}},
		{name: "no Locked words with a LockedBoth kind", want: "no Locked words in the default language", mutate: func(tb *toast.Table) {
			delete(tb.Words.Locked, "en")
		}},
		{name: "no Capped words in the default language", want: "no Capped words in the default language", mutate: func(tb *toast.Table) {
			delete(tb.Words.Capped, "en")
		}},
		{name: "a Capped title over 60", want: "ja Capped title is 61 runes, over 60", mutate: func(tb *toast.Table) {
			e := tb.Words.Capped["ja"]
			e.TitleOther = strings.Repeat("件", 61)
			tb.Words.Capped["ja"] = e
		}},
		{name: "a Capped body over 160", want: "en Capped body is 161 runes, over 160", mutate: func(tb *toast.Table) {
			e := tb.Words.Capped["en"]
			e.Body = strings.Repeat("b", 161)
			tb.Words.Capped["en"] = e
		}},
		{name: "a Capped slot other than n and app", want: "en Capped words use the slot {title}; only {n} and {app} are filled", mutate: func(tb *toast.Table) {
			e := tb.Words.Capped["en"]
			e.Body = "{title} and {n} more"
			tb.Words.Capped["en"] = e
		}},
		{name: "a language that is no BCP 47 tag", want: `language "not a tag!" is not a BCP 47 tag`, mutate: func(tb *toast.Table) {
			tb.Words.Late["not a tag!"] = toast.LateForms{}
		}},
		{name: "an Event digest with no Fallback", want: `kind "round.digest": an Event digest with no Fallback`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindRoundDigest).Digest.Fallback = toast.LocalTime{}
		}},
		{name: "a digest local time out of range", want: "local time 24:00 out of range", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPickDigest).Digest.At = toast.LocalTime{Hour: 24}
		}},
		{name: "a Material name the words do not use", want: `kind "arr.unreachable": fact "code" is not used`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindArrDown, func(e *toast.Entry) { e.Body = "Check its address and key." })
			entry(tb, "ja", testdata.KindArrDown, func(e *toast.Entry) { e.Body = "アドレスとキーを確認してください。" })
		}},
		{name: "a Material name that is no fact", want: `material "cause" is not a declared fact`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindArrDown).Material = []string{"cause"}
		}},
		{name: "a Facts name the words do not use", want: `kind "item.failed": fact "extra" is not used`, mutate: func(tb *toast.Table) {
			f := k(tb, testdata.KindItemFailed)
			f.Facts = append(f.Facts, toast.Fact{Name: "extra", Cap: 4})
		}},
		{name: "a slot that names no fact", want: `kind "item.failed": slot {why} names no declared fact`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindItemFailed, func(e *toast.Entry) { e.Body = "Failed: {why}." })
		}},
		{name: "a malformed fact", want: `fact "Item": malformed or duplicate name`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Facts[0].Name = "Item"
		}},
		{name: "a fact cap outside 1 to 200", want: "cap 201 outside 1 to 200", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Facts[0].Cap = 201
		}},
		{name: "more than 3 presets", want: "4 presets, want 1 to 3", mutate: func(tb *toast.Table) {
			tb.Presets = append(tb.Presets, toast.Preset{ID: "all", Label: "preset.all"})
		}},
		{name: "no preset", want: "0 presets, want 1 to 3", mutate: func(tb *toast.Table) {
			tb.Presets = nil
		}},
		{name: "more than 200 kinds", want: "201 kinds, over 200", mutate: func(tb *toast.Table) {
			base := *k(tb, testdata.KindItemFailed)
			for i := len(tb.Kinds); i < 201; i++ {
				extra := base
				extra.Name = "extra." + strings.Repeat("x", i%40) + string(rune('a'+i%26)) + string(rune('a'+i/26))
				tb.Kinds = append(tb.Kinds, extra)
			}
		}},
		{name: "a Filter on a LockedBoth kind", want: `kind "security.session_new": a Filter on a LockedBoth kind`, mutate: func(tb *toast.Table) {
			s := k(tb, testdata.KindSession)
			s.Filter = testdata.FilterOwner
			s.Facts = append(s.Facts, toast.Fact{Name: testdata.FilterOwner, Cap: 39})
		}},
		{name: "a Filter the kind does not declare among its Facts", want: `kind "item.failed": filter "owner" is not among its Facts`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Filter = testdata.FilterOwner
		}},
		{name: "a Filter that names a Time fact", want: `kind "push.failed": filter "owner" names a Time fact`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPushFailed).Facts[0].Time = true
		}},
		{name: "a declared filter no kind names", want: `filter "host": no kind names it`, mutate: func(tb *toast.Table) {
			tb.Filters = append(tb.Filters, toast.Filter{ID: "host", Label: "filter.host"})
		}},
		{name: "an Into that names no fold or digest kind", want: `kind "item.failed": Into "import.done" names no fold or digest kind`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Into = testdata.KindImport
		}},
		{name: "an Into on a fold kind", want: `kind "review.hourly": an Into on a fold or digest`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReviewFold).Into = testdata.KindReleaseFold
		}},
		{name: "an Into on a LockedBoth kind", want: `kind "security.session_new": an Into on a LockedBoth kind`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindSession).Into = testdata.KindPickDigest
		}},
		{name: "a Count on a kind with no Into", want: `kind "item.failed": Count with no Into`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindItemFailed).Count = testdata.KindPick
		}},
		{name: "both Fold and Digest", want: `kind "review.hourly": both Fold and Digest`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReviewFold).Digest = &toast.Digest{}
		}},
		{name: "a fold with no member", want: `kind "review.hourly": a fold or digest with no member`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReview).Into = ""
		}},
		{name: "a fold with its own Facts", want: `kind "release.burst": a fold or digest declares Facts`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Facts = []toast.Fact{{Name: "arr", Cap: 24}}
		}},
		{name: "a digest with its own Receivers", want: `kind "pick.daily": a fold or digest declares`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPickDigest).Receivers = toast.RulePerson
		}},
		{name: "a fold with its own Filter", want: `kind "review.hourly": a fold or digest declares`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReviewFold).Filter = testdata.FilterOwner
		}},
		{name: "a fold with RaiseAfterClear", want: `kind "release.burst": a fold or digest declares`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).RaiseAfterClear = true
		}},
		{name: "a member whose Read differs from its fold's", want: `member "release.gone" reads "other.read"`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseGone).Read = "other.read"
		}},
		{name: "a window-fold member in a quieter preset", want: `kind "review.hourly": member "review.requested" is in a quieter preset`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReview).Preset = testdata.PresetEssential
		}},
		{name: "a digest member in a quieter preset than Custom only", want: `kind "pick.daily": member "pick.waiting" is in a quieter preset`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPickDigest).Preset = ""
		}},
		{name: "a Window under 1 minute", want: "Window 30s outside 1 minute to 24 hours", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Fold.Window = 30 * time.Second
		}},
		{name: "a Window over 24 hours", want: "Window 25h0m0s outside 1 minute to 24 hours", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Fold.Window = 25 * time.Hour
		}},
		{name: "an Align whose Window does not divide 24 hours", want: "an Align whose Window 7h0m0s does not divide 24 hours", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReviewFold).Fold.Window = 7 * time.Hour
		}},
		{name: "a Show over 5", want: "Show 6 outside 0 to 5", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPickDigest).Digest.Show = 6
		}},
		{name: "a Show under 0", want: "Show -1 outside 0 to 5", mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Fold.Show = -1
		}},
		{name: "a By a member does not declare", want: `member "release.gone" does not declare fact "arr"`, mutate: func(tb *toast.Table) {
			g := k(tb, testdata.KindReleaseGone)
			g.Facts = g.Facts[1:]
			g.Route = "/releases"
		}},
		{name: "a List a member does not declare", want: `member "pick.waiting" does not declare fact "title"`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPickDigest).Digest.List = "title"
		}},
		{name: "a group fact that names a Time fact", want: `group fact "series" is a Time fact`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPick).Facts[0].Time = true
		}},
		{name: "a Label with no By", want: `kind "review.hourly": a Label with no By`, mutate: func(tb *toast.Table) {
			f := k(tb, testdata.KindReviewFold)
			f.Fold.By = ""
			f.Subject = "review:{window}"
			f.Route = "/reviews"
			for _, lang := range []string{"en", "ja"} {
				entry(tb, lang, testdata.KindReviewFold, func(e *toast.Entry) {
					e.Title, e.TitleOther = "Review requests", "Review requests"
				})
			}
		}},
		{name: "fold words with no TitleOther", want: `kind "release.burst": fold or digest words with no TitleOther or BodyOther`, mutate: func(tb *toast.Table) {
			entry(tb, "ja", testdata.KindReleaseFold, func(e *toast.Entry) { e.TitleOther = "" })
		}},
		{name: "digest words with no BodyOther", want: `kind "pick.daily": fold or digest words with no TitleOther or BodyOther`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindPickDigest, func(e *toast.Entry) { e.BodyOther = "" })
		}},
		{name: "fold words with a slot other than the five", want: `kind "release.burst": fold or digest words use slot {series}`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindReleaseFold, func(e *toast.Entry) { e.Body = "For {series}." })
		}},
		{name: "fold words with {list} and no List", want: `kind "review.hourly": words use {list} with no List`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindReviewFold, func(e *toast.Entry) { e.Body = "For {list}." })
		}},
		{name: "a fold subject with a slot other than By and window", want: `kind "release.burst": subject slot {date} is not {<By>} or {window}`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Subject = "release:{arr}:{date}"
		}},
		{name: "a By the subject does not use", want: `kind "review.hourly": the subject does not use By {owner}`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReviewFold).Subject = "review:{window}"
		}},
		{name: "a digest subject without {date}", want: `kind "pick.daily": a digest subject without {date}`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindPickDigest).Subject = "picks"
		}},
		{name: "a fold subject that can render past 128 bytes", want: `kind "release.burst": the subject can render past 128 bytes`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Subject = strings.Repeat("r", 20) + ":{arr}:{window}"
		}},
		{name: "a digest subject that can render past 128 bytes", want: `kind "round.digest": the subject can render past 128 bytes`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindRoundDigest).Subject = strings.Repeat("r", 21) + ":{profile}:{date}"
		}},
		{name: "a subject whose By is a filter id counts its ASCII width", want: `kind "review.hourly": the subject can render past 128 bytes`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReviewFold).Subject = strings.Repeat("r", 74) + ":{owner}:{window}"
		}},
		{name: "a fold route slot other than By", want: `kind "release.burst": route slot {window} is not {<By>}`, mutate: func(tb *toast.Table) {
			k(tb, testdata.KindReleaseFold).Route = "/arrs/{arr}/{window}"
		}},
		{name: "a count key with no CountOne", want: `kind "release.gone": count key "release.gone" has no CountOne or CountOther`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindReleaseGone, func(e *toast.Entry) { e.CountOne = "" })
		}},
		{name: "a shared count key with no CountOther", want: `kind "release.upgrade": count key "release.better" has no CountOne or CountOther`, mutate: func(tb *toast.Table) {
			entry(tb, "en", testdata.KindReleaseBetter, func(e *toast.Entry) { e.CountOther = "" })
		}},
		{name: "a language with entries and no ListForms", want: `language "ja" has entries and no ListForms`, mutate: func(tb *toast.Table) {
			delete(tb.Words.Lists, "ja")
		}},
		{name: "a language with entries and no DateForms", want: `language "ja" has entries and no DateForms`, mutate: func(tb *toast.Table) {
			delete(tb.Words.Dates, "ja")
		}},
		{name: "a default language with no entries", want: `default language "fr" has no entries`, mutate: func(tb *toast.Table) {
			tb.Words.Default = "fr"
		}},
	}
}
