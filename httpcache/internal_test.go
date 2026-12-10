package httpcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The key folds the credential as a digest, so nothing the cache holds carries
// the Authorization value a request sent.
func TestTheCacheHoldsNoCredentialInClear(t *testing.T) {
	const secret = "test-key-credential"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Link", "<next>")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	tr := NewRoundTripper(nil, Config{MaxBytes: 1 << 20, Held: []HeldField{{Name: "Link"}}})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip = %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	tr.cache.mu.Lock()
	defer tr.cache.mu.Unlock()
	if len(tr.cache.index) != 1 {
		t.Fatalf("the cache holds %d entries, want the one read", len(tr.cache.index))
	}
	for key, el := range tr.cache.index {
		e, _ := el.Value.(*cacheEntry)
		held := key + e.key + e.page.ETag + e.page.LastModified + string(e.page.Body) + fmt.Sprint(e.page.Fields)
		if strings.Contains(held, secret) {
			t.Errorf("the cache holds %q, which carries the credential in clear", held)
		}
	}
}

// An entry is immutable once kept, because a reader holds it past the lock: the
// entry a 304 leaves is a copy.
func TestRefreshingAnEntryLeavesTheKeptOneUnchanged(t *testing.T) {
	held := heldTable{{name: "Link"}}
	kept := &pageEntry{ETag: `"v1"`, Fields: [][]string{{"<old>"}}}
	fresh := kept.refreshed(held, http.Header{"Link": {"<new>"}})
	if !slices.Equal(kept.Fields[0], []string{"<old>"}) || !slices.Equal(fresh.Fields[0], []string{"<new>"}) {
		t.Errorf("after a refresh the kept entry holds %q and the fresh one %q, want <old> and <new>", kept.Fields[0], fresh.Fields[0])
	}
}

// An entry is charged every byte the cache holds for it, spare capacity included,
// so the bound holds the memory the entries own, not only their bodies' lengths.
func TestAnEntryIsChargedEverythingItHolds(t *testing.T) {
	const key = "page-key"
	body := make(json.RawMessage, 2, 4096)
	copy(body, "{}")
	link := newHeldTable([]HeldField{{Name: "Link"}})
	p := &pageEntry{ETag: `"v1"`, Fields: link.hold(http.Header{"Link": {"next"}}), Body: body}
	if got, model := pageCost(key, p), int64(len(key)+cap(body)+len(`"v1"`)+len("next")); got < model {
		t.Errorf("a page whose body holds %d bytes is charged %d, want at least %d", cap(body), got, model)
	}
	if got := pageCost(key, &pageEntry{Fields: [][]string{{"next"}}}) - pageCost(key, &pageEntry{Fields: [][]string{{""}}}); got != int64(len("next")) {
		t.Errorf("a held line of %d bytes adds %d to the charge of an empty one, want exactly its length", len("next"), got)
	}
	slots := &pageEntry{ETag: p.ETag, Fields: heldTable(make([]heldField, 4096)).hold(http.Header{})}
	want := int64(len(slots.Fields)) * int64(reflect.TypeFor[[]string]().Size())
	if got := pageCost(key, slots) - pageCost(key, &pageEntry{ETag: p.ETag}); got < want {
		t.Errorf("%d empty held field slots add %d to the charge, want at least the %d bytes their storage takes", len(slots.Fields), got, want)
	}
	lines := &pageEntry{ETag: p.ETag, Fields: [][]string{make([]string, 4096)}}
	want = int64(len(lines.Fields[0])) * int64(reflect.TypeFor[string]().Size())
	if got := pageCost(key, lines) - pageCost(key, &pageEntry{ETag: p.ETag, Fields: [][]string{nil}}); got < want {
		t.Errorf("a held field of %d empty lines adds %d to the charge, want at least the %d bytes their storage takes", len(lines.Fields[0]), got, want)
	}
}

func TestAZeroBoundHoldsTheDefault(t *testing.T) {
	if got := New(Config{}).max; got != 32<<20 {
		t.Errorf("a zero MaxBytes bounds the cache at %d bytes, want the documented 32 MiB", got)
	}
}

// TestZeroCacheHoldsNothing pins the zero Cache's documented behaviour: its
// methods do not panic, it reports nothing held, and Clear is safe.
func TestZeroCacheHoldsNothing(t *testing.T) {
	t.Parallel()
	var c Cache
	c.Clear()
	if st := c.State(); st != (State{}) {
		t.Errorf("zero Cache State = %+v, want the zero State", st)
	}
	if c.on() {
		t.Error("the zero Cache reports it holds answers")
	}

	// A read passes through: no validator is added, nothing is answered from
	// the cache, and Finish reports no hit.
	read := c.Begin(ReadConfig{Variant: "v", Store: true, Resend: true})
	resp, err := read.Send(func(prepare func(*http.Request) *http.Request) (*http.Response, error) {
		req := prepare(httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
		if req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Modified-Since") != "" {
			t.Error("the zero Cache added a validator")
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Etag": {`"v1"`}},
			Body: io.NopCloser(strings.NewReader("x")), Request: req,
		}, nil
	})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("Send through the zero Cache = %v, %v; want the 200", resp, err)
	}
	_ = resp.Body.Close()
	if read.Answered() {
		t.Error("the zero Cache answered a read")
	}
	if hit, err := read.Finish(t.Context(), true); hit || err != nil {
		t.Errorf("Finish = %v, %v; want no hit and no error", hit, err)
	}
	if st := c.State(); st.Bytes != 0 || st.Hits != 0 {
		t.Errorf("zero Cache State after a read = %+v, want nothing held or hit", st)
	}
}

// With no proxy-free clone, a nil next panics where it is built rather than
// send through http.DefaultTransport and its proxy environment.
func TestANilNextPanicsWithoutTheSharedTransport(t *testing.T) {
	saved, savedErr := direct, directErr
	t.Cleanup(func() { direct, directErr = saved, savedErr })
	direct, directErr = nil, errors.New("http.DefaultTransport is not *http.Transport")
	for name, build := range map[string]func(){
		"a_cache_round_tripper": func() { NewRoundTripper(nil, Config{}) },
		"a_guard":               func() { Guard(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("a nil next built a round tripper, want a panic")
				}
			}()
			build()
		})
	}
}
