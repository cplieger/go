package storewire_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/storewire"
)

func code(t *testing.T, body string) string {
	t.Helper()
	env, err := httpwire.DecodeEnvelope([]byte(body))
	if err != nil {
		t.Fatalf("%s is no refusal: %v", body, err)
	}
	return string(env.Code)
}

func TestARepeatGetsTheFirstAnswer(t *testing.T) {
	a := newApp(t)
	st, first := a.post(t, "k", "milk")
	if st != http.StatusOK {
		t.Fatalf("the first sending: %d %s", st, first)
	}
	for _, when := range []string{"at once", "after a restart"} {
		if st, got := a.post(t, "k", "milk"); st != http.StatusOK || got != first {
			t.Errorf("sent again %s: %d %s, want 200 %s", when, st, got, first)
		}
		a.again(t)
	}
	if st, got := a.post(t, "k", "bread"); st != http.StatusUnprocessableEntity || code(t, got) != "idempotency_key_reused" {
		t.Errorf("other content under the key: %d %s, want idempotency_key_reused", st, got)
	}
	if n := count(t, a.db(t), "select count(*) from notes"); n != 1 {
		t.Errorf("%d notes, want 1", n)
	}
}

// Nobody knows how the first save ended. The app opens its files again, and
// the repeat finds the answer or runs, whichever is true.
func TestARepeatAfterASaveNobodyKnowsOf(t *testing.T) {
	for name, stored := range map[string]bool{"stored": storetest.Stored, "lost": storetest.Lost} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			storetest.LoseTrack(t, a.db(t), stored)
			if st, got := a.post(t, "k", "milk"); st != http.StatusBadGateway || code(t, got) != "outcome_unknown" {
				t.Fatalf("the first sending: %d %s, want outcome_unknown", st, got)
			}
			if st, got := a.post(t, "k", "milk"); st != http.StatusServiceUnavailable || code(t, got) != "store_unavailable" {
				t.Errorf("before the files are open again: %d %s, want store_unavailable", st, got)
			}
			a.again(t)
			if n, was := count(t, a.db(t), "select count(*) from notes"), stored; (n == 1) != was {
				t.Fatalf("%d notes before the repeat, and stored is %v", n, was)
			}
			if st, got := a.post(t, "k", "milk"); st != http.StatusOK {
				t.Errorf("sent again: %d %s, want 200", st, got)
			}
			if n := count(t, a.db(t), "select count(*) from notes"); n != 1 {
				t.Errorf("%d notes, want 1", n)
			}
		})
	}
}

func TestADiskThatRefusesSavesNothingAndIsNotKept(t *testing.T) {
	a := newApp(t)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{sqlitestore.ErrFull, http.StatusInsufficientStorage, "store_full"},
		{sqlitestore.ErrDisk, http.StatusServiceUnavailable, "store_saves_failing"},
	} {
		undo := storetest.RefuseSaves(t, a.db(t), tc.err)
		if st, got := a.post(t, "k", "milk"); st != tc.status || code(t, got) != tc.code {
			t.Errorf("%v: %d %s, want %s", tc.err, st, got, tc.code)
		}
		undo()
	}
	if n := count(t, a.db(t), "select (select count(*) from notes) + (select count(*) from storewire_answers)"); n != 0 {
		t.Errorf("the full disk holds %d rows, want none", n)
	}
	if st, got := a.post(t, "k", "milk"); st != http.StatusOK {
		t.Errorf("once there is room: %d %s, want 200", st, got)
	}
	if n := count(t, a.db(t), "select count(*) from notes"); n != 1 {
		t.Errorf("%d notes, want 1", n)
	}
}

// Somebody moves the data folder away while the app runs, and later back.
func TestASaveIntoAFileThatHasGoneSavesNothing(t *testing.T) {
	a := newApp(t)
	if st, got := a.post(t, "k", "milk"); st != http.StatusOK {
		t.Fatalf("%d %s", st, got)
	}
	if err := os.Rename(a.dir, a.dir+"-away"); err != nil {
		t.Fatal(err)
	}
	if st, got := a.post(t, "n", "bread"); st != http.StatusServiceUnavailable || code(t, got) != "store_unavailable" {
		t.Errorf("without its folder: %d %s, want store_unavailable", st, got)
	}
	if err := os.Rename(a.dir+"-away", a.dir); err != nil {
		t.Fatal(err)
	}
	if st, got := a.post(t, "n", "bread"); st != http.StatusOK {
		t.Errorf("sent again with the folder back: %d %s, want 200", st, got)
	}
	if n := count(t, a.db(t), "select count(*) from notes"); n != 2 {
		t.Errorf("%d notes, want 2", n)
	}
}

// A clock that goes back can bring an answer to life between the lookup and
// the save. The save then fails as a whole.
func TestAnAnswerThatStandsStopsTheSave(t *testing.T) {
	a := newApp(t)
	s := storewire.Answers(func(string) (*sqlitestore.DB, error) { return a.set.DB("app") })
	a.first = func() {
		if _, _, err := s.Confirm(t.Context(), key("k"), kept(time.Now().Add(time.Hour)), true); err != nil {
			t.Error(err)
		}
	}
	if st, got := a.post(t, "k", "milk"); st != http.StatusBadGateway || code(t, got) != "outcome_unknown" {
		t.Errorf("%d %s, want outcome_unknown, since the answer is another request's", st, got)
	}
	if n := count(t, a.db(t), "select count(*) from notes"); n != 0 {
		t.Errorf("%d notes, want none", n)
	}
}

func TestAClosedFileRunsNothing(t *testing.T) {
	a := newApp(t)
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st, got := a.post(t, "k", "milk"); st != http.StatusServiceUnavailable || code(t, got) != "store_unavailable" {
		t.Errorf("%d %s, want store_unavailable", st, got)
	}
}

func key(name string) httpwire.IdempotencyKey {
	return httpwire.IdempotencyKey{Row: "notes.add", Key: strings.Repeat(name, 22)}
}

func kept(expires time.Time) httpwire.KeptAnswer {
	return httpwire.KeptAnswer{
		Expires: expires.Truncate(time.Millisecond), ContentType: "application/json", ETag: `"e"`, Location: "/api/notes/1", Code: "note_missing", RunID: "run",
		Body: []byte(`{"number":1}`), RetryAfter: 3 * time.Second, Status: 404, Fingerprint: sha256.Sum256([]byte("f")), Credential: sha256.Sum256([]byte("c")),
	}
}

func same(a, b httpwire.KeptAnswer) bool {
	ok := a.Expires.Equal(b.Expires)
	a.Expires, b.Expires = time.Time{}, time.Time{}
	return ok && reflect.DeepEqual(a, b)
}

func TestAnswersGiveBackWhatWasKept(t *testing.T) {
	db := storetest.DB(t, storewire.Part())
	s := storewire.Answers(func(string) (*sqlitestore.DB, error) { return db, nil })
	want, ctx := kept(time.Now().Add(time.Hour)), t.Context()
	if _, found, err := s.Confirm(ctx, key("k"), want, false); err != nil || found {
		t.Fatalf("Confirm of nothing = %v, %v, want none", found, err)
	}
	if got, found, err := s.Confirm(ctx, key("k"), want, true); err != nil || !found || !same(got, want) {
		t.Fatalf("Confirm = %+v, %v, %v, want %+v", got, found, err, want)
	}
	other := want
	other.Status, other.Body = 200, nil
	if got, _, err := s.Confirm(ctx, key("k"), other, true); err != nil || !same(got, want) {
		t.Errorf("a second Confirm = %+v, %v, want what stands", got, err)
	}
	if got, found, err := s.Load(ctx, key("k")); err != nil || !found || !same(got, want) {
		t.Errorf("Load = %+v, %v, %v, want %+v", got, found, err, want)
	}
	if _, found, err := s.Load(ctx, httpwire.IdempotencyKey{Row: "notes.remove", Key: key("k").Key}); err != nil || found {
		t.Errorf("Load under another call = %v, %v, want none", found, err)
	}
	if got, found, err := s.Confirm(ctx, key("n"), other, true); err != nil || !found || len(got.Body) != 0 {
		t.Errorf("an answer without a body: %+v, %v, %v", got, found, err)
	}
}

func TestAnswersGoWhenTheirTimeIsOver(t *testing.T) {
	db := storetest.DB(t, storewire.Part())
	s := storewire.Answers(func(string) (*sqlitestore.DB, error) { return db, nil })
	ctx := t.Context()
	keep := func(name string, expires time.Time) bool {
		t.Helper()
		_, found, err := s.Confirm(ctx, httpwire.IdempotencyKey{Row: "r", Key: name}, kept(expires), true)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	soon := time.Now().Add(2 * time.Second)
	for i := range 40 {
		if !keep(strconv.Itoa(i), soon.Add(time.Duration(i-40)*time.Millisecond)) {
			t.Fatal("an answer went before its time")
		}
	}
	time.Sleep(time.Until(soon) + 2*time.Millisecond)
	if _, found, err := s.Load(ctx, httpwire.IdempotencyKey{Row: "r", Key: "39"}); err != nil || found {
		t.Errorf("Load after the time = %v, %v, want none", found, err)
	}
	later := time.Now().Add(time.Hour)
	if !keep("39", later) {
		t.Error("the place of an old answer is not free")
	}
	for i, want := range []int{24, 9, 3} {
		if n := count(t, db, "select count(*) from storewire_answers"); n != want {
			t.Errorf("after %d new answers %d stand, want %d: each clears 16 old ones", i+1, n, want)
		}
		keep("new"+strconv.Itoa(i), later)
	}
}

// Each file keeps the answers of its own calls.
func TestAnswersInTwoFiles(t *testing.T) {
	a, b := storetest.DB(t, storewire.Part()), storetest.DB(t, storewire.Part())
	closed := errors.New("closed")
	s := storewire.Answers(func(row string) (*sqlitestore.DB, error) {
		if row == "third" {
			return nil, closed
		}
		return map[string]*sqlitestore.DB{"first": a, "second": b}[row], nil
	})
	for i, row := range []string{"first", "second"} {
		k := httpwire.IdempotencyKey{Row: row, Key: "k"}
		if _, _, err := s.Confirm(t.Context(), k, kept(time.Now().Add(time.Hour)), true); err != nil {
			t.Fatal(err)
		}
		if _, found, err := s.Load(t.Context(), k); err != nil || !found {
			t.Errorf("Load of the %s call = %v, %v", row, found, err)
		}
		if x, y := count(t, a, "select count(*) from storewire_answers"), count(t, b, "select count(*) from storewire_answers"); x != 1 || y != i {
			t.Errorf("after the %s call: %d and %d answers, want 1 and %d", row, x, y, i)
		}
	}
	if _, _, err := s.Load(t.Context(), httpwire.IdempotencyKey{Row: "third"}); !errors.Is(err, closed) {
		t.Errorf("Load of a file that is not open = %v", err)
	}
	if _, _, err := s.Confirm(t.Context(), httpwire.IdempotencyKey{Row: "third"}, httpwire.KeptAnswer{}, true); !errors.Is(err, closed) {
		t.Errorf("Confirm of a file that is not open = %v", err)
	}
}

// A refusal that the call does not list is not kept, so what it did is not
// saved either: its repeat would do it again.
func TestAnAnswerThatIsNotKeptStopsTheSave(t *testing.T) {
	a := newApp(t)
	a.refusal = &httpwire.Error{Code: "note_unknown", Message: "nobody declared this"}
	if st, got := a.post(t, "k", "milk"); st != http.StatusBadGateway || code(t, got) != "outcome_unknown" {
		t.Errorf("%d %s, want outcome_unknown", st, got)
	}
	if n := count(t, a.db(t), "select count(*) from notes"); n != 0 {
		t.Errorf("%d notes, want none", n)
	}
}

func TestKeepOutsideACall(t *testing.T) {
	db := storetest.DB(t, storewire.Part())
	err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { return storewire.Keep(ctx, tx, made{1}, nil) })
	if n := count(t, db, "select count(*) from storewire_answers"); err != nil || n != 0 {
		t.Errorf("Keep in a job = %v and %d answers, want neither", err, n)
	}
}

func TestTheTable(t *testing.T) {
	storetest.Rules(t, storewire.Part())
	db := storetest.DB(t, storewire.Part())
	storetest.Schema(t, db, "testdata/schema.sql")
	storetest.Queries(t, db, ".")
	storetest.NoScan(t, db, "storewire_answers", "select 1 from storewire_answers where call = ? and expires_at > ?", []byte("k"), 1)
	s := storewire.Answers(func(string) (*sqlitestore.DB, error) { return db, nil })
	if _, _, err := s.Confirm(t.Context(), key("k"), kept(time.Now().Add(time.Hour)), true); err != nil {
		t.Fatal(err)
	}
	storetest.Backup(t, db, "testdata/backup.txt")
}
