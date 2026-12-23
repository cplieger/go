package fixtures_test

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/apptest/fixtures"
)

// canary is planted in every outside input a failure could quote: a
// route, a request, a file name, a file system's error, a policy's names.
const canary = "canary-7c41"

// canaryFS fails every open, read and directory listing of a name holding
// the canary with an error whose path and cause both quote it, as a remote
// file system's may.
type canaryFS struct{ fstest.MapFS }

type canaryErr struct{}

func (canaryErr) Error() string { return "fetch https://user:" + canary + "@store/" + canary }
func (canaryErr) Unwrap() error { return fs.ErrPermission }

func (c canaryFS) Open(name string) (fs.File, error) {
	if strings.Contains(name, canary) {
		return nil, &fs.PathError{Op: "open", Path: "/" + canary + "/" + name, Err: canaryErr{}}
	}
	return c.MapFS.Open(name)
}

func (c canaryFS) ReadFile(name string) ([]byte, error) {
	if strings.Contains(name, canary) {
		return nil, &fs.PathError{Op: "read", Path: "/" + canary + "/" + name, Err: canaryErr{}}
	}
	return c.MapFS.ReadFile(name)
}

func (c canaryFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if strings.Contains(name, canary) {
		return nil, &fs.PathError{Op: "readdir", Path: "/" + canary + "/" + name, Err: canaryErr{}}
	}
	return c.MapFS.ReadDir(name)
}

// rootListFS fails the listing of its root as canaryFS fails a name.
type rootListFS struct{ canaryFS }

func (r rootListFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == "." {
		return nil, &fs.PathError{Op: "readdir", Path: "/" + canary, Err: canaryErr{}}
	}
	return r.canaryFS.ReadDir(name)
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New(canary) }

// overBody returns MaxRequestBody+1 bytes, with an error in the read that
// returns the last of them.
type overBody struct{ sent int }

func (b *overBody) Read(p []byte) (int, error) {
	n := min(len(p), fixtures.MaxRequestBody+1-b.sent)
	b.sent += copy(p[:n], bytes.Repeat([]byte("x"), n))
	if b.sent > fixtures.MaxRequestBody {
		return n, errors.New(canary)
	}
	return n, nil
}

// assertNoCanary fails t when r recorded no failure or when any failure it
// recorded quotes the canary.
func assertNoCanary(t *testing.T, r *recorder) {
	t.Helper()
	if r.fatal == "" && len(r.errors) == 0 {
		t.Error("no failure was recorded")
	}
	for _, msg := range append([]string{r.fatal}, r.errors...) {
		if strings.Contains(msg, canary) {
			t.Errorf("failure %q quotes an outside value", msg)
		}
	}
}

func TestReplayFailuresQuoteNoRequest(t *testing.T) {
	routes := map[string]fixtures.Answer{"GET /a": {Status: 200}}
	r := run(t, func(tb testing.TB) {
		p := fixtures.NewReplay(tb, routes)
		srv := p.Server(tb)
		do(t, canary, srv.URL+"/"+canary+"?key="+canary, strings.NewReader(canary), http.Header{"X-" + canary: {canary}})
		do(t, http.MethodGet, srv.URL+"/a", bytes.NewReader(bytes.Repeat([]byte(canary), fixtures.MaxRequestBody/len(canary)+1)), nil)
		p.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+canary, failingBody{}))
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/a", &overBody{}))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("an over-limit body whose read failed got status %d, want 413", rec.Code)
		}
		if n := len(p.Requests()[3].Body); n != fixtures.MaxRequestBody {
			t.Errorf("an over-limit body whose read failed kept %d bytes, want %d", n, fixtures.MaxRequestBody)
		}
	})
	want := []string{
		"fixtures: request 1 has no recorded answer: no route is its method and URI",
		"fixtures: request 2 has no recorded answer: its body is longer than MaxRequestBody",
		"fixtures: request 3 has no recorded answer: its body could not be read",
		"fixtures: request 4 has no recorded answer: its body is longer than MaxRequestBody",
	}
	if !slices.Equal(r.errors, want) {
		t.Errorf("errors = %q, want %q", r.errors, want)
	}
	assertNoCanary(t, r)

	for name, tt := range map[string]struct {
		routes map[string]fixtures.Answer
		want   string
	}{
		"a malformed key":    {map[string]fixtures.Answer{"GET /" + canary + " x": {Status: 200}, "GET /a": {Status: 200}}, "fixtures: route 2: "},
		"a refused answer":   {map[string]fixtures.Answer{"GET /" + canary: {Status: 99}}, "fixtures: route 1: "},
		"a refused header":   {map[string]fixtures.Answer{"GET /" + canary: {Status: 200, Header: http.Header{canary + "(": {"x"}}}}, "fixtures: route 1: "},
		"a header with a CR": {map[string]fixtures.Answer{"GET /a": {Status: 200, Header: http.Header{"X": {canary + "\r"}}}}, "fixtures: route 1: "},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(t, func(tb testing.TB) { fixtures.NewReplay(tb, tt.routes) })
			if !strings.HasPrefix(r.fatal, tt.want) {
				t.Errorf("fatal = %q, want it to start %q", r.fatal, tt.want)
			}
			assertNoCanary(t, r)
		})
	}
	t.Run("ReplayAll with a refused header", func(t *testing.T) {
		r := run(t, func(tb testing.TB) {
			fixtures.ReplayAll(tb, fixtures.Answer{Status: 200, Header: http.Header{canary + "(": {canary}}})
		})
		if want := "fixtures: header 1 has a name that is not a token"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
		assertNoCanary(t, r)
	})
}

func TestLoadAndScanFailuresQuoteNoNameOrCause(t *testing.T) {
	fsys := canaryFS{fstest.MapFS{"ok.json": {Data: answerFile(t, nil, nil)}, canary + ".json": {}}}
	r := run(t, func(tb testing.TB) { fixtures.Load(tb, fsys, canary+".json") })
	if want := "fixtures: the file cannot be read: permission denied"; r.fatal != want {
		t.Errorf("Load fatal = %q, want %q", r.fatal, want)
	}
	assertNoCanary(t, r)
	r = run(t, func(tb testing.TB) {
		fixtures.Load(tb, fstest.MapFS{"a.json": {Data: []byte(`{"` + canary + `": 1}`)}}, "a.json")
	})
	if want := "fixtures: the file is not an answer: an unknown member at byte 1"; r.fatal != want {
		t.Errorf("Load fatal = %q, want %q", r.fatal, want)
	}
	assertNoCanary(t, r)

	for name, tt := range map[string]struct {
		fsys fs.FS
		want string
	}{
		"a file read": {fsys, "file 1 cannot be read: permission denied"},
		"a file read after a symlink": {
			canaryFS{fstest.MapFS{"a-link": {Data: []byte("ok.json"), Mode: fs.ModeSymlink}, canary + ".json": {}, "ok.json": {Data: answerFile(t, nil, nil)}}},
			"file 2 cannot be read: permission denied",
		},
		"a directory listing": {
			canaryFS{fstest.MapFS{"a/ok.json": {Data: answerFile(t, nil, nil)}, path.Join("b-"+canary, "x.json"): {Data: answerFile(t, nil, nil)}}},
			"directory 3 cannot be read: permission denied",
		},
		"the root's listing": {rootListFS{fsys}, "directory 1 cannot be read: permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fixtures.Scan(tt.fsys, policy())
			if err == nil || err.Error() != tt.want || !errors.Is(err, fs.ErrPermission) || errors.As(err, new(canaryErr)) {
				t.Errorf("Scan = %v, want %q that is fs.ErrPermission alone", err, tt.want)
			}
			r := run(t, func(tb testing.TB) { fixtures.Check(tb, tt.fsys, policy()) })
			if want := "fixtures: " + tt.want; r.fatal != want {
				t.Errorf("Check fatal = %q, want %q", r.fatal, want)
			}
			assertNoCanary(t, r)
		})
	}

	tree := fstest.MapFS{"a.json": {Data: answerFile(t, nil, nil)}}
	for name, p := range map[string]fixtures.Policy{
		"a shape with no pattern":  {Shapes: []fixtures.Shape{{Name: canary}}},
		"a shape matching nothing": {Shapes: []fixtures.Shape{{Name: canary, Pattern: regexp.MustCompile(`x*`)}}},
		"a field with no form":     {Markers: []string{"token="}, Fields: map[string]*regexp.Regexp{canary: nil}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fixtures.Scan(tree, p)
			if err == nil || strings.Contains(err.Error(), canary) {
				t.Errorf("Scan = %v, want an error quoting no policy name", err)
			}
		})
	}
}
