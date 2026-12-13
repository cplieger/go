package httpwire_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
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

// A record is keyed by its (row, key) alone and carries its credential's
// digest (replay-record "The record").
func TestReplayHashes(t *testing.T) {
	k := httpwire.IdempotencyKey{Credential: "session:7", Row: "jobs.quick", Key: "k"}
	if got, want := k.Sum(), replaySum("jobs.quick", "k"); got != want {
		t.Errorf("Sum is %x, want %x", got, want)
	}
	if other := (httpwire.IdempotencyKey{Credential: "key:7", Row: "jobs.quick", Key: "k"}); other.Sum() != k.Sum() {
		t.Error("one (row, key) under two credentials has two Sums")
	}
	if moved := (httpwire.IdempotencyKey{Row: "jobs.quic", Key: "kk"}); moved.Sum() == k.Sum() {
		t.Error("two (row, key) pairs whose parts join to one string share a Sum")
	}
}

// emptyStore is a zero-size store, whose pointers may share an address.
type emptyStore struct{}

func (*emptyStore) Load(context.Context, httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
}

func (*emptyStore) Confirm(context.Context, httpwire.IdempotencyKey, httpwire.KeptAnswer, bool) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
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
		_, _, err := buildKeyed(t, httpwire.IdempotencyOptions{Store: withoutStore}, nil)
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
	t.Run("a table with no Keyed row binds nothing", func(t *testing.T) {
		s := newMemStore()
		_, err := httpwire.New(prefixTable(), prefixBindings(), httpwire.WithSchema(prefixDoc(t)), httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: s}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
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

// A record lives its Window past the run's budget; at its Expires, by
// the wall clock, the key runs as new (replay-record "The clock",
// "Tests" "Expiry").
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
				if rec := job(); runs() != 2 || rec.Code >= http.StatusBadRequest {
					t.Errorf("at Expires, %d %s after %d runs, want a new run", rec.Code, rec.Body, runs())
				}
			})
		})
	}
}

func TestStoreRecordsTheKeptAnswer(t *testing.T) {
	t.Run("a success", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		send := func(id string) *httptest.ResponseRecorder {
			return kf.do(http.MethodPost, "/api/users", `{"name":"ada"}`, testKey("k"), httpserver.HeaderRequestID, id)
		}
		const runID = "run-0000000000000001"
		first := send(runID)
		ans, ok := kf.store.lastConfirm()
		if !ok {
			t.Fatal("no answer reached Confirm")
		}
		for name, c := range map[string][2]any{
			"Status":      {ans.Status, http.StatusCreated},
			"ContentType": {ans.ContentType, "application/json"},
			"Code":        {ans.Code, errcode.Code("")},
			"RunID":       {ans.RunID, runID},
			"Body":        {string(ans.Body), first.Body.String()},
		} {
			if c[0] != c[1] {
				t.Errorf("the kept %s is %v, want %v", name, c[0], c[1])
			}
		}
		rec := send("run-0000000000000002")
		if rec.Code != http.StatusCreated || rec.Body.String() != first.Body.String() || kf.runsOf("users.register") != 1 {
			t.Errorf("the replay answered %d %q after %d runs, want 201 with the kept body after 1", rec.Code, rec.Body, kf.runsOf("users.register"))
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
	t.Run("the credential's digest", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quickJob(testKey("c"), asCredential("s:c")...)
		if ans, ok := kf.store.lastConfirm(); !ok || ans.Credential != replaySum("s:c") {
			t.Errorf("Confirm was handed Credential %x, want the digest of s:c %x", ans.Credential, replaySum("s:c"))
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
		if codeOf(t, rec) != "store_unavailable" || kf.runsOf("jobs.quick") != 0 || !kf.log.has("ERROR", "row=jobs.quick", "error_type=*errors.errorString") {
			t.Errorf("answered %d %s after %d runs, log %q; want store_unavailable, no run, an ERROR line", rec.Code, rec.Body, kf.runsOf("jobs.quick"), kf.log.all())
		}
	})
	t.Run("confirm", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}}, nil)
		kf.quickJob(testKey("c"))
		if !kf.log.has("ERROR", "row=jobs.quick", "error_type=*errors.errorString") {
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
				Credential: replaySum(c.Key.Credential),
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
