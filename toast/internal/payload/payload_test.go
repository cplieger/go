package payload

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/toast/internal/push"
	"github.com/cplieger/go/toast/internal/words"
)

// The scripts of TOAST-LIBRARIES 1.5.3's worst case: a rune of 1, 3 or
// 4 bytes.
const (
	r1 = "a"
	r3 = "あ"
	r4 = "𝄞"
)

func text(title, body int, r string) Text {
	return Text{Title: strings.Repeat(r, title), Body: strings.Repeat(r, body)}
}

func forms(one, other, bodyOne, bodyOther int, r string) Forms {
	return Forms{
		TitleOne: strings.Repeat(r, one), TitleOther: strings.Repeat(r, other),
		BodyOne: strings.Repeat(r, bodyOne), BodyOther: strings.Repeat(r, bodyOther),
	}
}

// The fleet's own English late forms and fallback, in runes.
func fleetForms(r string) Forms   { return forms(29, 32, 7, 21, r) }
func fleetFallback(r string) Text { return text(26, 28, r) }

func capForms(r string) Forms {
	return forms(words.LateCap, words.LateCap, words.LateCap, words.LateCap, r)
}

func capFallback(r string) Text { return text(words.FallbackTitleCap, words.FallbackBodyCap, r) }

// worst is W1: every member at its bound, a Critical replacement, the
// declarative envelope, words in a 3-byte script and names in 4-byte
// runes, Fallback and LateForms at their caps, and 20 closes entries.
func worst() *Input {
	in := &Input{
		Raised:      time.UnixMilli(1765312440000),
		Late:        Late{AfterMS: time.Hour.Milliseconds(), Mode: "fold"},
		Outer:       text(words.TitleCap, words.BodyCap, r3),
		Named:       text(words.TitleCap, words.BodyCap, r4),
		Fallback:    capFallback(r3),
		Forms:       capForms(r3),
		Origin:      strings.Repeat("h", 267),
		Lang:        strings.Repeat("l", 35),
		Tag:         strings.Repeat("t", 128),
		ID:          strings.Repeat("x", 22),
		Binding:     strings.Repeat("b", 22),
		Kind:        strings.Repeat("k", 48),
		Level:       Important,
		Action:      strings.Repeat(r3, words.ActionCap),
		Rev:         9999999999999999999,
		Badge:       10000,
		Declarative: true, RequireInteraction: true, Silent: true,
	}
	in.Last = in.Outer
	for i := range MaxCloses {
		in.Closes = append(in.Closes, Close{ID: fmt.Sprintf("%022d", i), Rev: 9999999999999999999})
	}
	return in
}

func fleetSizes(in *Input) {
	in.Origin, in.Lang, in.Tag, in.Kind = strings.Repeat("h", 40), "l-ang", strings.Repeat("t", 64), strings.Repeat("k", 24)
}

func oneByte(in *Input) {
	in.Outer, in.Action = text(words.TitleCap, words.BodyCap, r1), strings.Repeat(r1, words.ActionCap)
	in.Forms, in.Fallback = fleetForms(r1), fleetFallback(r1)
	in.Last = in.Outer
}

// TestWorstCases builds TOAST-LIBRARIES 1.5.3's W1 to W10 and pins each
// size and the cuts "At send" takes, the figures its budget script gives.
func TestWorstCases(t *testing.T) {
	cases := []struct {
		name          string
		edit          func(*Input)
		with, without int // 0 closes; with is 0 for a case that carries no named copy
		closes        int
		named         bool
		swapped       bool
	}{
		{name: "W1", edit: func(*Input) {}, with: 3456, without: 2545, closes: 0},
		{name: "W2", edit: func(in *Input) { in.Fallback, in.Forms = fleetFallback(r3), fleetForms(r3) }, with: 3105, without: 2194, closes: 7},
		{name: "W3", edit: func(in *Input) {
			in.Fallback, in.Forms, in.Named = fleetFallback(r3), fleetForms(r3), text(words.TitleCap, words.BodyCap, r3)
		}, with: 2885, without: 2194, closes: 7},
		{name: "W4", edit: oneByte, with: 2347, without: 1436, closes: 4, named: true},
		{name: "W5", edit: func(in *Input) {
			oneByte(in)
			in.Named = text(words.TitleCap, words.BodyCap, "b") // 1-byte names that differ from the outer words
		}, with: 1687, without: 1436, closes: 17, named: true},
		{name: "W6", edit: func(in *Input) { in.Declarative = false }, with: 3102, without: 2191, closes: 7},
		{name: "W7", edit: func(in *Input) { in.Named = in.Outer }, without: 2545, closes: 0},
		{name: "W8", edit: func(in *Input) {
			in.Fallback, in.Forms = fleetFallback(r3), fleetForms(r3)
			fleetSizes(in)
		}, with: 2760, without: 1849, closes: 14},
		{name: "W9", edit: func(in *Input) {
			oneByte(in)
			in.Forms, in.Fallback = capForms(r1), capFallback(r1)
		}, with: 2464, without: 1553, closes: 1, named: true},
		{name: "W10", edit: func(in *Input) {
			in.Outer = text(words.TitleCap, words.BodyCap, r4)
			in.Named, in.Last = in.Outer, in.Fallback
		}, without: 2765, closes: 7, swapped: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := worst()
			c.edit(in)
			if c.with != 0 {
				if got := size(t, in, in.Outer, true); got != c.with {
					t.Errorf("with data.cp.words = %d bytes, want %d", got, c.with)
				}
			}
			if got := size(t, in, in.Outer, false); got != c.without {
				t.Errorf("without data.cp.words = %d bytes, want %d", got, c.without)
			}
			p, err := Build(in)
			if err != nil {
				t.Fatalf("Build() = %v", err)
			}
			if len(p.JSON) > push.MaxPayload {
				t.Errorf("sent %d bytes, over %d", len(p.JSON), push.MaxPayload)
			}
			if p.Closes != c.closes || p.Named != c.named || p.Swapped != c.swapped {
				t.Errorf("Build() closes %d, named %v, swapped %v; want %d, %v, %v",
					p.Closes, p.Named, p.Swapped, c.closes, c.named, c.swapped)
			}
			m := decode(t, p.JSON)
			cp := m["notification"].(map[string]any)["data"].(map[string]any)["cp"].(map[string]any)
			if _, ok := cp["words"]; ok != c.named {
				t.Errorf("data.cp.words present %v, want %v", ok, c.named)
			}
			closes := cp["closes"].([]any)
			if len(closes) != c.closes {
				t.Fatalf("closes has %d entries, want %d", len(closes), c.closes)
			}
			for i, e := range closes {
				if id := e.([]any)[0]; id != in.Closes[i].ID {
					t.Errorf("closes[%d] = %v, want %s, the newest kept in order", i, id, in.Closes[i].ID)
				}
			}
			wantTitle := in.Outer.Title
			if c.swapped {
				wantTitle = in.Last.Title
			}
			if got := m["notification"].(map[string]any)["title"]; got != wantTitle {
				t.Errorf("outer title = %v, want %s", got, wantTitle)
			}
		})
	}
}

func TestWorstCaseFitsWithNoCut(t *testing.T) {
	// W10 sent its nameless variant at its caps instead of Fallback.
	in := worst()
	in.Outer = text(words.TitleCap, words.BodyCap, r4)
	in.Named = in.Outer
	in.Last = text(words.TitleCap, words.BodyCap, r3)
	p, err := Build(in)
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}
	if len(p.JSON) != 2545 || p.Closes != 0 || !p.Swapped {
		t.Errorf("Build() = %d bytes, closes %d, swapped %v; want 2545, 0, true", len(p.JSON), p.Closes, p.Swapped)
	}
}

func TestOversize(t *testing.T) {
	in := worst()
	in.Fallback = text(1000, 1000, r4)
	if _, err := Build(in); !errors.Is(err, ErrOversize) {
		t.Errorf("Build() past the caps = %v, want ErrOversize", err)
	}
}

func TestNamedCopy(t *testing.T) {
	kindWords := Text{Title: "Better release for Frieren", Body: "SeaDex lists a better release."}
	nameless := Text{Title: "Better release ready", Body: "SeaDex lists a better release."}
	generic := Text{Title: "Account security notice", Body: "Open access to see it."}
	cases := []struct {
		name         string
		outer, named Text
		want         bool
	}{
		{name: "an unlocked kind that names nothing", outer: kindWords, named: kindWords, want: false},
		{name: "an unlocked kind sent to a private subscription", outer: nameless, named: nameless, want: false},
		{name: "a Private kind", outer: nameless, named: kindWords, want: true},
		{name: "a LockedBoth kind", outer: generic, named: kindWords, want: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := small()
			in.Outer, in.Named, in.Last = c.outer, c.named, c.outer
			p, err := Build(in)
			if err != nil {
				t.Fatalf("Build() = %v", err)
			}
			cp := decode(t, p.JSON)["notification"].(map[string]any)["data"].(map[string]any)["cp"].(map[string]any)
			w, ok := cp["words"].(map[string]any)
			if ok != c.want || p.Named != c.want {
				t.Fatalf("data.cp.words present %v (Named %v), want %v", ok, p.Named, c.want)
			}
			if ok && w["title"] != c.named.Title {
				t.Errorf("data.cp.words.title = %v, want %s", w["title"], c.named.Title)
			}
		})
	}
}

func small() *Input {
	return &Input{
		Raised:   time.UnixMilli(1765312440000),
		Late:     LatePolicy(Important, false),
		Outer:    Text{Title: "Better release for Frieren", Body: "SeaDex lists a better release."},
		Fallback: Text{Title: "seadex-scout has an update", Body: "Open seadex-scout to see it."},
		Forms:    Forms{TitleOne: "1 update", TitleOther: "{n} updates", BodyOne: "{title}", BodyOther: "{title}, and {n} more"},
		Origin:   "https://seadex.example.org",
		Lang:     "en", Tag: "entry:8812", ID: "Q2x8", Binding: "b7Rk", Kind: "release.better",
		Level: Important, Action: "Review", Rev: 1765312440118204611, Badge: 2,
		Closes: []Close{{ID: "Zt0a", Rev: 1765312380042617309}},
	}
}

func TestMembers(t *testing.T) {
	notif := func(t *testing.T, in *Input) (map[string]any, map[string]any, map[string]any) {
		t.Helper()
		p, err := Build(in)
		if err != nil {
			t.Fatalf("Build() = %v", err)
		}
		m := decode(t, p.JSON)
		n := m["notification"].(map[string]any)
		return m, n, n["data"].(map[string]any)["cp"].(map[string]any)
	}
	t.Run("the declarative envelope", func(t *testing.T) {
		in := small()
		in.Declarative = true
		m, n, _ := notif(t, in)
		if m["web_push"] != float64(8030) || m["mutable"] != true {
			t.Errorf("web_push, mutable = %v, %v; want 8030, true", m["web_push"], m["mutable"])
		}
		if got, want := n["navigate"], "https://seadex.example.org/notifications/open/Q2x8"; got != want {
			t.Errorf("navigate = %v, want %s", got, want)
		}
	})
	t.Run("the plain envelope", func(t *testing.T) {
		m, n, _ := notif(t, small())
		for _, k := range []string{"web_push", "mutable"} {
			if _, ok := m[k]; ok {
				t.Errorf("the plain envelope carries %s", k)
			}
		}
		if _, ok := n["navigate"]; ok {
			t.Error("the plain envelope carries navigate")
		}
	})
	t.Run("members the cuts took out", func(t *testing.T) {
		in := small()
		in.Declarative = true
		_, n, cp := notif(t, in)
		for _, k := range []string{"dir", "renotify", "requireInteraction", "silent"} {
			if _, ok := n[k]; ok {
				t.Errorf("notification carries %s", k)
			}
		}
		for _, k := range []string{"update", "raised_at", "route"} {
			if _, ok := cp[k]; ok {
				t.Errorf("data.cp carries %s", k)
			}
		}
	})
	t.Run("requireInteraction and silent when true", func(t *testing.T) {
		in := small()
		in.RequireInteraction, in.Silent = true, true
		_, n, _ := notif(t, in)
		if n["requireInteraction"] != true || n["silent"] != true {
			t.Errorf("requireInteraction, silent = %v, %v; want true, true", n["requireInteraction"], n["silent"])
		}
	})
	t.Run("numbers a page compares as text", func(t *testing.T) {
		_, n, cp := notif(t, small())
		if n["app_badge"] != "2" || cp["rev"] != "1765312440118204611" || n["timestamp"] != float64(1765312440000) {
			t.Errorf("app_badge, rev, timestamp = %v, %v, %v", n["app_badge"], cp["rev"], n["timestamp"])
		}
		pair := cp["closes"].([]any)[0].([]any)
		if pair[0] != "Zt0a" || pair[1] != "1765312380042617309" {
			t.Errorf("closes[0] = %v, want [Zt0a 1765312380042617309]", pair)
		}
	})
	t.Run("no closes entry is an empty list", func(t *testing.T) {
		in := small()
		in.Closes = nil
		_, _, cp := notif(t, in)
		if c, ok := cp["closes"].([]any); !ok || len(c) != 0 {
			t.Errorf("closes = %#v, want []", cp["closes"])
		}
	})
	t.Run("HTML escaping off", func(t *testing.T) {
		in := small()
		in.Outer.Title = "Q&A <draft>"
		p, err := Build(in)
		if err != nil {
			t.Fatalf("Build() = %v", err)
		}
		if !strings.Contains(string(p.JSON), `"title":"Q&A <draft>"`) {
			t.Errorf("payload escapes HTML: %s", p.JSON)
		}
	})
	t.Run("at most MaxCloses entries", func(t *testing.T) {
		in := small()
		in.Closes = nil
		for i := range MaxCloses + 5 {
			in.Closes = append(in.Closes, Close{ID: fmt.Sprint(i), Rev: uint64(i)})
		}
		p, err := Build(in)
		if err != nil {
			t.Fatalf("Build() = %v", err)
		}
		if p.Closes != MaxCloses {
			t.Errorf("closes = %d, want %d", p.Closes, MaxCloses)
		}
	})
}

func TestLatePolicy(t *testing.T) {
	cases := []struct {
		level  string
		locked bool
		want   Late
	}{
		{level: Critical, want: Late{AfterMS: 3_600_000, Mode: "fold"}},
		{level: Important, want: Late{AfterMS: 900_000, Mode: "fold"}},
		{level: Info, want: Late{AfterMS: 300_000, Mode: "fold"}},
		{level: Critical, locked: true, want: Late{AfterMS: 3_600_000, Mode: "own"}},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%s locked %v", c.level, c.locked), func(t *testing.T) {
			if got := LatePolicy(c.level, c.locked); got != c.want {
				t.Errorf("LatePolicy() = %+v, want %+v", got, c.want)
			}
		})
	}
}

func size(t *testing.T, in *Input, outer Text, named bool) int {
	t.Helper()
	b, err := encode(in, outer, named, 0)
	if err != nil {
		t.Fatalf("encode() = %v", err)
	}
	return len(b)
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	return m
}
