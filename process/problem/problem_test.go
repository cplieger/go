package problem

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/process/measure"
)

var kinds = []ProblemKind{
	{Code: "slow", About: "A site is slow."},
	{Code: "key_refused", About: "A site refuses the key.", Grave: true},
	{Code: "disk_full", About: "No room.", Grave: true},
}

func names(open []Problem) string {
	var all []string
	for _, p := range open {
		all = append(all, p.Code+":"+p.ID)
	}
	return strings.Join(all, " ")
}

func TestList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		var told []string
		var saved []Problem
		c := Config{
			Kinds:   kinds,
			Log:     slog.New(slog.NewTextHandler(&out, nil)),
			Changed: func(p Problem, open bool) { told = append(told, fmt.Sprint(p.Code, " ", p.ID, " ", open)) },
			Save:    func(all []Problem) error { saved = all; return nil },
		}
		l := New(c)
		begin := time.Now()
		l.Set("slow", "a", nil)
		time.Sleep(time.Hour)
		l.Set("key_refused", "b", map[string]string{"site": "B"})
		l.Set("slow", "a", nil)                                    // nothing new
		l.Set("key_refused", "b", map[string]string{"site": "B"})  // nothing new
		l.Set("key_refused", "b", map[string]string{"site": "B2"}) // renamed
		time.Sleep(time.Hour)
		l.Set("disk_full", "", nil)
		l.Clear("disk_full", "x") // another one
		if got := names(l.Open()); got != "key_refused:b disk_full: slow:a" {
			t.Errorf("open = %q, want the grave ones first, then the oldest", got)
		}
		if p := l.Open()[0]; !p.Since.Equal(begin.Add(time.Hour)) || p.Values["site"] != "B2" || !p.Grave {
			t.Errorf("%+v; want the first time and the last values", p)
		}
		if want := []string{"slow a true", "key_refused b true", "key_refused b true", "disk_full  true"}; !slices.Equal(told, want) {
			t.Errorf("told %q, want %q", told, want)
		}
		// A new version knows one kind less; the rest goes on with its time.
		c.State, c.Kinds, c.Save, told = saved, kinds[:2], func([]Problem) error { return errors.New("disk full") }, nil
		l = New(c)
		if got := names(l.Open()); got != "key_refused:b slow:a" || !l.Open()[1].Since.Equal(begin) {
			t.Errorf("after a restart: %q since %v", got, l.Open()[1].Since)
		}
		l.Set("slow", "c", nil)
		l.Keep("slow", "c", "d")
		l.Clear("slow", "a") // is over already
		if got := names(l.Open()); got != "key_refused:b slow:c" {
			t.Errorf("after Keep: %q", got)
		}
		if want := []string{"slow c true", "slow a false"}; !slices.Equal(told, want) {
			t.Errorf("told %q, want %q", told, want)
		}
		log := out.String()
		for text, times := range map[string]int{"a problem began": 4, "a problem is over": 1, "lasted=2h0m0s": 1, "not saved": 2} {
			if n := strings.Count(log, text); n != times {
				t.Errorf("the log says %q %d times, want %d:\n%s", text, n, times, log)
			}
		}
	})
}

func TestUnknownCode(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a code nobody declared was taken")
		}
	}()
	New(Config{Kinds: kinds}).Set("other", "", nil)
}

func TestNumbers(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	l := New(Config{Kinds: kinds, Log: quiet})
	r := measure.New("app", "1", quiet)
	l.Numbers(r)
	l.Set("slow", "a", nil)
	l.Set("slow", "b", nil)
	l.Set("disk_full", "", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	var got []string
	for line := range strings.Lines(w.Body.String()) {
		if strings.HasPrefix(line, "app_condition{") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	want := []string{`app_condition{code="disk_full",id=""} 1`, `app_condition{code="key_refused",id=""} 0`, `app_condition{code="slow",id="a"} 1`, `app_condition{code="slow",id="b"} 1`}
	if !slices.Equal(got, want) {
		t.Errorf("numbers = %q, want %q", got, want)
	}
}

func TestTogether(t *testing.T) {
	var last []Problem
	l := New(Config{Kinds: kinds, Log: slog.New(slog.DiscardHandler), Save: func(all []Problem) error { last = all; return nil }})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			for range 100 {
				l.Set("slow", id, nil)
				l.Clear("slow", id)
			}
			l.Set("slow", id, nil)
		})
	}
	wg.Wait()
	if len(l.Open()) != 8 || len(last) != 8 {
		t.Errorf("%d open, %d saved; want 8", len(l.Open()), len(last))
	}
}
