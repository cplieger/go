package health

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// answerOf is what /healthz says with the checks of l.
func answerOf(t *testing.T, l *ConditionLog) string {
	t.Helper()
	w := httptest.NewRecorder()
	CheckHandler(l.Checks()...).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody))
	body := strings.TrimSpace(w.Body.String())
	if name, _, _ := strings.Cut(w.Header().Get("Health-Failing"), ","); body != fine && !strings.Contains(body, `["`+name) {
		t.Errorf("Docker's log would say %q for %s", name, body)
	}
	return body
}

const fine = `{"status":"ok"}`

// The container is red while a condition stands that says so, by the name of its code.
func TestConditionLogChecks(t *testing.T) {
	c := useClock(t)
	l, _ := newConditionLog(t, ConditionLogOptions{})
	red := full(9, 10)
	red.Unhealthy = true
	for i, step := range []struct {
		active  []Condition
		unknown []string
		want    string
	}{
		{nil, nil, fine},
		{[]Condition{full(9, 10)}, nil, fine}, // the same code without the mark
		{[]Condition{red}, nil, `{"status":"unhealthy","reasons":["store_full"]}`},
		{nil, []string{"store_full"}, `{"status":"unhealthy","reasons":["store_full"]}`}, // nobody can ask
		{[]Condition{refusedKey("home", "expired")}, nil, fine},
	} {
		if i == 0 && answerOf(t, l) != fine {
			t.Errorf("before the first look: %s", answerOf(t, l))
		}
		l.Record(step.active, step.unknown...)
		if got := answerOf(t, l); got != step.want {
			t.Errorf("step %d: %s, want %s", i, got, step.want)
		}
		c.advance(time.Minute)
	}
}

// One condition of a code is enough, whichever comes first.
func TestConditionLogChecks_oneOfTwo(t *testing.T) {
	useClock(t)
	l, _ := newConditionLog(t, ConditionLogOptions{})
	home, work := refusedKey("home", "expired"), refusedKey("work", "expired")
	work.Unhealthy = true
	l.Record([]Condition{home, work})
	if got, want := answerOf(t, l), `{"status":"unhealthy","reasons":["key_refused"]}`; got != want {
		t.Errorf("two of one code: %s, want %s", got, want)
	}
	l.Record([]Condition{home})
	if got := answerOf(t, l); got != fine {
		t.Errorf("once the marked one is over: %s", got)
	}
	red := full(9, 10) // a code without a subject, so both have the id ""
	red.Unhealthy = true
	for _, both := range [][]Condition{{full(9, 10), red}, {red, full(9, 10)}} {
		l.Record(both)
		if got, want := answerOf(t, l), `{"status":"unhealthy","reasons":["store_full"]}`; got != want {
			t.Errorf("two alike: %s, want %s", got, want)
		}
		l.Record([]Condition{full(9, 10)})
		if got := answerOf(t, l); got != fine {
			t.Errorf("once the mark is gone: %s", got)
		}
	}
}

// The sentence of the code says what helps, and a code without one is its name alone.
func TestConditionLogChecks_sentence(t *testing.T) {
	useClock(t)
	l, _ := newConditionLog(t, ConditionLogOptions{Detail: func(code string) string {
		return map[string]string{"store_full": "Make room on the disk."}[code]
	}})
	full, refused := full(9, 10), refusedKey("home", "expired")
	full.Unhealthy, refused.Unhealthy = true, true
	l.Record([]Condition{full, refused})
	got := answerOf(t, l)
	for _, want := range []string{`"store_full: Make room on the disk."`, `"key_refused"`} {
		if !strings.Contains(got, want) {
			t.Errorf("%s has no %s", got, want)
		}
	}
}

// The codes of the key file know by themselves, since each app makes their conditions itself.
func TestConditionLogChecks_keyFile(t *testing.T) {
	for _, tt := range []struct {
		code Code
		red  bool
	}{
		{KeyFileMissing(), true},
		{KeyFileForeign(), true},
		{KeyFileOlder(), true},
		{KeyFileUnusable(), true},
		{KeyFileGone(), false}, // the app has the key, and a restart would lose it
	} {
		l, err := NewConditionLog(Codes{tt.code}, ConditionLogOptions{Logger: discard})
		if err != nil {
			t.Fatal(err)
		}
		l.Record([]Condition{{Code: tt.code.Name, Level: LevelProblem}})
		if got := answerOf(t, l) != fine; got != tt.red {
			t.Errorf("%s turns the container red: %v, want %v", tt.code.Name, got, tt.red)
		}
	}
}

// /healthz is asked while the app looks at its conditions.
func TestConditionLogChecks_Concurrent(t *testing.T) {
	l, _ := newConditionLog(t, ConditionLogOptions{Logger: discard})
	red := full(9, 10)
	red.Unhealthy = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			l.Record(nil)
			l.Record([]Condition{red})
		}
	}()
	for range 200 {
		answerOf(t, l)
	}
	<-done
	if got := answerOf(t, l); got == fine {
		t.Error("the last look was red, and the answer is not")
	}
}
