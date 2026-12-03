package httpwire_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

const (
	kib = 1 << 10
	mib = 1 << 20
)

// padded makes jobs.quick answer a body of about n bytes.
func padded(kf *keyedFixture, n int) {
	kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{ID: c.Body.Kind, Pad: strings.Repeat("p", n)}, nil
	}
}

func asCredential(c string) []string { return []string{"Credential", c} }

// replaySum is SHA-256 over "httpwire-replay-2" and parts, each led by its
// length as a uvarint.
func replaySum(parts ...string) [32]byte {
	var b []byte
	for _, p := range append([]string{"httpwire-replay-2"}, parts...) {
		b = binary.AppendUvarint(b, uint64(len(p)))
		b = append(b, p...)
	}
	return sha256.Sum256(b)
}

func TestSlotHashes(t *testing.T) {
	k := httpwire.IdempotencyKey{Credential: "session:7", Row: "jobs.quick", Key: "k"}
	if got, want := k.Sum(), replaySum("session:7", "jobs.quick", "k"); got != want {
		t.Errorf("Sum is %x, want %x", got, want)
	}
	if got, want := httpwire.HolderSum("jobs.quick", "k"), replaySum("jobs.quick", "k"); got != want {
		t.Errorf("HolderSum is %x, want %x", got, want)
	}
	if got, want := httpwire.CredentialSum("session:7"), replaySum("session:7"); got != want {
		t.Errorf("CredentialSum is %x, want %x", got, want)
	}
	moved := httpwire.IdempotencyKey{Credential: "session:7j", Row: "obs.quick", Key: "k"}
	if moved.Sum() == k.Sum() {
		t.Error("two slots whose parts join to one string share a Sum")
	}
	if a, b := (httpwire.IdempotencyKey{Credential: "session:1", Row: "r", Key: "k"}), (httpwire.IdempotencyKey{Credential: "key:1", Row: "r", Key: "k"}); a.Sum() == b.Sum() {
		t.Error("a session and an API key with one textual id share a slot")
	}
}

// emptyStore is a zero-size store, whose pointers may share an address.
type emptyStore struct{}

func (*emptyStore) Load(context.Context, httpwire.IdempotencyKey, time.Time) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
}

func (*emptyStore) Holder(context.Context, string, string, time.Time) ([32]byte, bool, error) {
	return [32]byte{}, false, nil
}

func (*emptyStore) Confirm(context.Context, httpwire.IdempotencyKey, httpwire.KeptAnswer, bool, time.Time) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
}
func (*emptyStore) Sweep(context.Context, time.Time) error { return nil }
func (*emptyStore) Mark(context.Context) (time.Time, error) {
	return time.Time{}, nil
}

func (*emptyStore) LatestExpiry(context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

// valueStore is a store passed by value.
type valueStore struct{ *memStore }

func TestNewBindsOneStorePerAPI(t *testing.T) {
	refused := func(t *testing.T, opts httpwire.IdempotencyOptions, want string) {
		t.Helper()
		_, _, err := buildKeyed(t, opts, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New answered %v, want a refusal holding %q", err, want)
		}
	}
	t.Run("no store", func(t *testing.T) {
		tb, bs, opts := spoolOptions(t, t.TempDir(), func(http.ResponseWriter, *http.Request) {}, slog.New(&logSink{}))
		_, err := httpwire.New(tb, bs, append(opts, httpwire.WithIdempotency(httpwire.IdempotencyOptions{}))...)
		if err == nil || !strings.Contains(err.Error(), "needs IdempotencyOptions.Store") {
			t.Errorf("New answered %v, want a refusal naming IdempotencyOptions.Store", err)
		}
	})
	t.Run("a nil pointer", func(t *testing.T) {
		refused(t, httpwire.IdempotencyOptions{Store: (*memStore)(nil)}, "needs IdempotencyOptions.Store")
	})
	t.Run("a store that is not a pointer", func(t *testing.T) {
		refused(t, httpwire.IdempotencyOptions{Store: valueStore{newMemStore()}}, "not a pointer")
	})
	t.Run("a pointer to a zero-size store", func(t *testing.T) {
		refused(t, httpwire.IdempotencyOptions{Store: &emptyStore{}}, "zero-size")
	})
	t.Run("a second New over one store", func(t *testing.T) {
		s := newMemStore()
		newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		refused(t, httpwire.IdempotencyOptions{Store: s}, "bound to another API")
	})
	t.Run("two stores over equal values", func(t *testing.T) {
		s := newMemStore()
		newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		newKeyed(t, httpwire.IdempotencyOptions{Store: s.again()}, nil)
	})
	t.Run("a failed New binds nothing", func(t *testing.T) {
		s := newMemStore()
		refused(t, httpwire.IdempotencyOptions{Store: s, MaxAnswer: 1}, "MaxAnswer")
		newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	})
	t.Run("a store whose mark fails binds nothing", func(t *testing.T) {
		s := &faultStore{memStore: newMemStore(), mark: errors.New("disk gone")}
		refused(t, httpwire.IdempotencyOptions{Store: s}, "disk gone")
		s.mark = nil
		newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	})
	t.Run("a table with no Keyed row binds nothing", func(t *testing.T) {
		s := newMemStore()
		_, err := httpwire.New(prefixTable(), prefixBindings(), httpwire.WithSchema(prefixDoc(t)), httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: s}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		if len(s.sweeps) != 1 {
			t.Errorf("the store was swept %d times, want once, by the Keyed table's New", len(s.sweeps))
		}
	})
	t.Run("a failed sweep is logged", func(t *testing.T) {
		s := &faultStore{memStore: newMemStore(), sweep: errors.New("sweep failed")}
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		if !kf.log.has("ERROR", "sweep failed") {
			t.Errorf("log %q, want an ERROR line naming the sweep's error", kf.log.all())
		}
	})
}

func TestNewRefusesIdempotencyOptionsOutOfBounds(t *testing.T) {
	for name, tc := range map[string]struct {
		opts httpwire.IdempotencyOptions
		want string
	}{
		"a small MaxAnswer":      {httpwire.IdempotencyOptions{MaxAnswer: kib - 1}, "MaxAnswer"},
		"a large MaxAnswer":      {httpwire.IdempotencyOptions{MaxAnswer: mib + 1}, "MaxAnswer"},
		"a negative count":       {httpwire.IdempotencyOptions{MaxPerCredential: -1}, "MaxPerCredential"},
		"a count past the store": {httpwire.IdempotencyOptions{MaxPerCredential: 10_001}, "MaxPerCredential"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := buildKeyed(t, tc.opts, nil)
			if err == nil || !strings.Contains(err.Error(), "WithIdempotency") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New answered %v, want a WithIdempotency refusal naming %s", err, tc.want)
			}
		})
	}
	for name, opts := range map[string]httpwire.IdempotencyOptions{
		"the defaults":    {},
		"the low bounds":  {MaxAnswer: kib, MaxPerCredential: 1},
		"the high bounds": {MaxAnswer: mib, MaxPerCredential: 10_000},
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if _, _, err := buildKeyed(t, opts, nil); err != nil {
				t.Errorf("New: %v", err)
			}
		})
	}
}

// The store's mark ahead of the wall clock is the binder's time: New
// sweeps by it, every store call and the handler are handed it, and
// Expires is it plus the run's budget, 2 minutes with no server, plus the
// row's Window.
func TestTheBindersTimeNeverRunsBackOverTheMark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newMemStore()
		mark := time.Now().Add(time.Hour)
		s.mark = mark
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		if len(s.sweeps) != 1 || !s.sweeps[0].Equal(mark) {
			t.Errorf("New swept at %v, want once at the mark %v", s.sweeps, mark)
		}
		var call httpwire.IdempotencyCall
		kf.quick = func(ctx context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			call, _ = httpwire.Idempotency(ctx)
			return jobAnswer{ID: c.Body.Kind}, nil
		}
		kf.quickJob(testKey("m"))
		if !s.loadAt.Equal(mark) {
			t.Errorf("Load was handed %v, want the mark %v", s.loadAt, mark)
		}
		if want := mark.Add(2*time.Minute + 10*time.Minute); !call.Now.Equal(mark) || !call.Expires.Equal(want) {
			t.Errorf("Idempotency answered Now %v and Expires %v, want %v and %v", call.Now, call.Expires, mark, want)
		}
		if ans, ok := s.lastConfirm(); !ok || !ans.Expires.Equal(call.Expires) {
			t.Errorf("Confirm was handed Expires %v, want %v", ans.Expires, call.Expires)
		}
		if want := (httpwire.IdempotencyKey{Credential: "s:a", Row: "jobs.quick", Key: strings.Trim(testKey("m"), `"`)}); call.Key != want {
			t.Errorf("Idempotency answered the slot %+v, want %+v", call.Key, want)
		}
	})
}

func TestTheStoreIsSweptHourly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newMemStore()
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		kf.quickJob(testKey("1"))
		time.Sleep(59 * time.Minute)
		kf.quickJob(testKey("2"))
		if len(s.sweeps) != 1 {
			t.Errorf("before an hour, %d sweeps, want New's alone", len(s.sweeps))
		}
		time.Sleep(time.Minute)
		kf.quickJob(testKey("3"))
		if len(s.sweeps) != 2 {
			t.Errorf("after an hour, %d sweeps, want 2", len(s.sweeps))
		}
	})
}

// A record lives its Window past the run's budget, then is a tombstone
// until the slot's end, 30 days on, and only then may the key run again.
func TestWindowBoundsTheKeptAnswer(t *testing.T) {
	ownWindow := func(tb *httpwire.Table) { tb.Window = 5 * time.Minute; row(tb, "jobs.quick").Window = time.Minute }
	const budget = 2 * time.Minute
	for name, tc := range map[string]struct {
		edit   func(*httpwire.Table)
		target string
		window time.Duration
	}{
		"the row's own":     {ownWindow, "/api/jobs/quick", time.Minute},
		"the table default": {nil, "/api/jobs/quick", 10 * time.Minute},
		"the table's":       {func(tb *httpwire.Table) { tb.Window = 5 * time.Minute }, "/api/jobs", 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kf := newKeyed(t, httpwire.IdempotencyOptions{}, tc.edit)
				job := func() *httptest.ResponseRecorder {
					return kf.do(http.MethodPost, tc.target, `{"kind":"a","size":1}`, testKey("w"))
				}
				runs := func() int { return kf.runsOf("jobs.quick") + kf.runsOf("jobs.start") }
				job()
				time.Sleep(budget + tc.window - time.Second)
				if rec := job(); runs() != 1 || rec.Code >= http.StatusBadRequest {
					t.Errorf("a second before Expires, %d %s after %d runs, want the replay", rec.Code, rec.Body, runs())
				}
				time.Sleep(time.Second)
				if rec := job(); runs() != 1 || codeOf(t, rec) != "idempotency_record_expired" || rec.Code != http.StatusUnprocessableEntity {
					t.Errorf("at Expires, %d %s after %d runs, want 422 idempotency_record_expired and no run", rec.Code, rec.Body, runs())
				}
				time.Sleep(httpwire.SlotGrace - time.Second)
				if rec := job(); runs() != 1 || codeOf(t, rec) != "idempotency_record_expired" {
					t.Errorf("a second before the slot's end, %d %s after %d runs, want idempotency_record_expired", rec.Code, rec.Body, runs())
				}
				time.Sleep(time.Second)
				if job(); runs() != 2 {
					t.Errorf("at the slot's end, %d runs, want a new run", runs())
				}
			})
		})
	}
}

func TestStoreRecordsTheKeptAnswer(t *testing.T) {
	t.Run("a success", func(t *testing.T) {
		s := newMemStore()
		h := func(w http.ResponseWriter, r *http.Request) {
			_, _ = r.Body.Read(make([]byte, 64))
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Location", "/api/archives/1")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("imported"))
			keepRaw(w, r, s)
		}
		tb, bs, opts := spoolOptions(t, t.TempDir(), h, slog.New(&logSink{}))
		api, err := httpwire.New(tb, bs, append(opts, httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: s}))...)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		send := func(id string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, keyedRequest(http.MethodPost, "/api/import", "archive", testKey("k"), "Content-Type", "application/octet-stream",
				"Wire-Version", docVersion(t, "testdata/openapi/spool.json"), httpserver.HeaderRequestID, id))
			return rec
		}
		const runID = "run-0000000000000001"
		send(runID)
		ans, ok := s.lastConfirm()
		if !ok {
			t.Fatal("no answer reached Confirm")
		}
		for name, c := range map[string][2]any{
			"Status":   {ans.Status, http.StatusCreated},
			"ETag":     {ans.ETag, `"v1"`},
			"Location": {ans.Location, "/api/archives/1"},
			"Code":     {ans.Code, httpserver.ErrorCode("")},
			"RunID":    {ans.RunID, runID},
			"Body":     {string(ans.Body), "imported"},
			"BodySum":  {ans.BodySum, sha256.Sum256([]byte("imported"))},
		} {
			if c[0] != c[1] {
				t.Errorf("the kept %s is %v, want %v", name, c[0], c[1])
			}
		}
		rec := send("run-0000000000000002")
		if rec.Code != http.StatusCreated || rec.Header().Get("ETag") != `"v1"` || rec.Header().Get("Location") != "/api/archives/1" || rec.Body.String() != "imported" {
			t.Errorf("the replay answered %d %v %q, want 201 with the kept ETag, Location and body", rec.Code, rec.Header(), rec.Body)
		}
	})
	t.Run("a refusal keeps its code", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
		}
		kf.quickJob(testKey("r"))
		if ans, ok := kf.store.lastConfirm(); !ok || ans.Code != "queue_full" || ans.Status != http.StatusServiceUnavailable {
			t.Errorf("Confirm was handed %+v, want the refusal with Code queue_full", ans)
		}
	})
	t.Run("a Raw answer past MaxAnswer keeps its digest", func(t *testing.T) {
		s := newMemStore()
		h := func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("o", 2*kib)))
			keepRaw(w, r, s)
		}
		tb, bs, opts := spoolOptions(t, t.TempDir(), h, slog.New(&logSink{}))
		api, err := httpwire.New(tb, bs, append(opts, httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: s, MaxAnswer: kib}))...)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		first := httptest.NewRecorder()
		api.ServeHTTP(first, keyedRequest(http.MethodPost, "/api/import", "archive", testKey("o"), "Content-Type", "application/octet-stream",
			"Wire-Version", docVersion(t, "testdata/openapi/spool.json")))
		ans, ok := s.lastConfirm()
		if !ok || !ans.Oversize || ans.Body != nil || ans.BodySum != sha256.Sum256(first.Body.Bytes()) {
			t.Errorf("Confirm was handed Oversize %v, %d body bytes, BodySum %x; want Oversize, no body and the sent body's digest", ans.Oversize, len(ans.Body), ans.BodySum)
		}
	})
}

func TestARecordTheTableCannotReplayIsStale(t *testing.T) {
	slot := func(key string) httpwire.IdempotencyKey {
		return httpwire.IdempotencyKey{Credential: "s:a", Row: "jobs.quick", Key: strings.Trim(testKey(key), `"`)}
	}
	for name, ans := range map[string]httpwire.KeptAnswer{
		"an Unconfirmed record":             {Status: http.StatusOK, Unconfirmed: true},
		"a refusal outside the row's union": {Status: http.StatusConflict, Code: "gone_code", ContentType: "application/json", Body: []byte(`{}`)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
				ans.Expires = time.Now().Add(time.Hour)
				ans.Fingerprint = [32]byte{1}
				kf.store.put(slot("s"), ans)
				for range 2 {
					if rec := kf.quickJob(testKey("s")); codeOf(t, rec) != "idempotency_record_stale" || rec.Code != http.StatusUnprocessableEntity || kf.runsOf("jobs.quick") != 0 {
						t.Errorf("answered %d %s after %d runs, want 422 idempotency_record_stale under any fingerprint and no run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
					}
				}
			})
		})
	}
	t.Run("a stale refusal is logged once per row", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		for _, key := range []string{"a", "b"} {
			kf.store.put(slot(key), httpwire.KeptAnswer{Status: http.StatusConflict, Code: "gone_code", Expires: time.Now().Add(time.Hour)})
			kf.quickJob(testKey(key))
		}
		n := 0
		for _, line := range kf.log.all() {
			if strings.Contains(line, "gone_code") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d log lines name the stale code, want 1: %q", n, kf.log.all())
		}
	})
}

func TestStoreErrors(t *testing.T) {
	t.Run("load", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), load: errors.New("disk gone")}}, nil)
		rec := kf.quickJob(testKey("l"))
		if codeOf(t, rec) != "store_unavailable" || kf.runsOf("jobs.quick") != 0 || !kf.log.has("ERROR", "row=jobs.quick", "disk gone") {
			t.Errorf("answered %d %s after %d runs, log %q; want store_unavailable, no run, an ERROR line", rec.Code, rec.Body, kf.runsOf("jobs.quick"), kf.log.all())
		}
	})
	t.Run("confirm", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}}, nil)
		kf.quickJob(testKey("c"))
		if !kf.log.has("ERROR", "row=jobs.quick", "disk full") {
			t.Errorf("log %q, want an ERROR line naming the Confirm error", kf.log.all())
		}
	})
}

// A handler that commits its record in its effect's transaction, under
// the slot and time Idempotency answers, has its record replayed.
func TestAnswerCommittedThroughIdempotencyIsReplayed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			c, ok := httpwire.Idempotency(ctx)
			if !ok {
				t.Error("Idempotency answered false inside a Keyed handler")
			}
			if !kf.store.commit(c, httpwire.KeptAnswer{
				Fingerprint: c.Fingerprint, Status: http.StatusOK, ContentType: "application/json",
				Body: []byte("{\"id\":\"tx\",\"pad\":\"\"}\n"), Expires: c.Expires, RunID: httpserver.RequestIDFromContext(ctx),
			}) {
				t.Error("the handler's insert failed")
			}
			<-ctx.Done()
			return jobAnswer{}, ctx.Err()
		}
		kf.quickJob(testKey("tx"))
		rec := kf.quickJob(testKey("tx"))
		if rec.Code != http.StatusOK || rec.Body.String() != "{\"id\":\"tx\",\"pad\":\"\"}\n" || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("resend answered %d %q after %d runs, want the committed answer and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
		if _, ok := httpwire.Idempotency(t.Context()); ok {
			t.Error("Idempotency answered true outside a handler")
		}
	})
}

// MaxPerCredential counts a credential's runs in flight; a settled run
// frees its count, so sequential successes past it run.
func TestStoreFullAtTheCredentialsRunsInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{MaxPerCredential: 2}, nil)
		release := make(chan struct{})
		var mu sync.Mutex
		gated := true
		kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			mu.Lock()
			g := gated
			mu.Unlock()
			if g {
				<-release
			}
			return jobAnswer{ID: c.Body.Kind}, nil
		}
		a := asCredential("s:a")
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() { kf.quickJob(testKey("held"+strconv.Itoa(i)), a...) })
		}
		synctest.Wait()
		rec := kf.quickJob(testKey("3"), a...)
		if rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != "idempotency_store_full" || rec.Header().Get("Retry-After") != "60" || kf.runsOf("jobs.quick") != 2 {
			t.Errorf("a third key in flight answered %d %s Retry-After %q after %d runs, want 503 idempotency_store_full, Retry-After 60, no run", rec.Code, rec.Body, rec.Header().Get("Retry-After"), kf.runsOf("jobs.quick"))
		}
		mu.Lock()
		gated = false
		mu.Unlock()
		if rec := kf.quickJob(testKey("1"), asCredential("s:b")...); rec.Code != http.StatusOK {
			t.Errorf("another credential answered %d %s, want its run", rec.Code, rec.Body)
		}
		close(release)
		wg.Wait()
		for i := range 5 {
			if rec := kf.quickJob(testKey("seq"+strconv.Itoa(i)), a...); rec.Code != http.StatusOK {
				t.Errorf("sequential key %d answered %d %s, want its run", i, rec.Code, rec.Body)
			}
		}
	})
}
