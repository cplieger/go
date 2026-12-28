package settingsapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/storewire/settingsapi"
)

const (
	envDir  = "SETTINGSAPI_TEST_DIR"
	envKill = "SETTINGSAPI_TEST_KILL"
)

// firstBytes sends a part of the answer and then calls stop.
type firstBytes struct {
	http.ResponseWriter

	stop func()
}

func (w firstBytes) Write(b []byte) (int, error) {
	_, _ = w.ResponseWriter.Write(b[:1])
	_ = http.NewResponseController(w.ResponseWriter).Flush()
	w.stop()
	return len(b), nil
}

// TestProgram is the program that TestAKilledProgram starts and kills. It
// serves until then.
func TestProgram(t *testing.T) {
	dir := os.Getenv(envDir)
	if dir == "" {
		t.Skip("TestAKilledProgram starts it")
	}
	a := appIn(t, dir, sqlitestore.Open)
	db, err := a.set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	stop := func() {
		fmt.Println("\nSTOPPED")
		select {}
	}
	switch os.Getenv(envKill) {
	case "before the save":
		storetest.AtCommit(t, db, stop, nil)
	case "after the save":
		storetest.AtCommit(t, db, nil, stop)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv(envKill) == "in the answer" {
			w = firstBytes{w, stop}
		}
		a.api.ServeHTTP(w, r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true})))
	}))
	defer srv.Close()
	fmt.Println("\nSERVES " + srv.URL)
	select {}
}

// program is one start of TestProgram.
type program struct {
	cmd   *exec.Cmd
	lines *bufio.Scanner
	url   string
}

func start(t *testing.T, dir, kill string) *program {
	t.Helper()
	p := &program{cmd: exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProgram$")} // #nosec G204 G702 -- the test binary starts itself
	p.cmd.Env = append(os.Environ(), envDir+"="+dir, envKill+"="+kill)
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p.lines = bufio.NewScanner(out)
	p.url = p.wait(t, "SERVES ")
	return p
}

func (p *program) wait(t *testing.T, word string) string {
	t.Helper()
	for p.lines.Scan() {
		if rest, ok := strings.CutPrefix(p.lines.Text(), word); ok {
			return rest
		}
	}
	t.Fatalf("the program ended before it said %q", word)
	return ""
}

func (p *program) kill() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

func (p *program) save(ctx context.Context, a *app, t *testing.T, tag string) (int, string, error) {
	r := a.request(t, http.MethodPut, "mail", tag, `{"value":{"host":"one","user":"ada","port":26,"headers":{}},"secrets":{"password":"geheim"}}`)
	out, err := http.NewRequestWithContext(ctx, r.Method, p.url+r.URL.Path, r.Body)
	if err != nil {
		return 0, "", err
	}
	out.Header = r.Header
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(out)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, string(b), err
}

// The program is killed while it answers a save, and started again. The page
// sends the same save once more: the section, its line in the history and what
// Saved writes are there once.
func TestAKilledProgram(t *testing.T) {
	for _, when := range []string{"before the save", "after the save", "in the answer"} {
		t.Run(when, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "live")
			a := appIn(t, dir, sqlitestore.Create)
			tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
			close := func(a *app) {
				t.Helper()
				if err := a.set.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			close(a)
			p := start(t, dir, when)
			lost := make(chan error, 1)
			go func() {
				_, _, err := p.save(t.Context(), a, t, tag)
				lost <- err
			}()
			p.wait(t, "STOPPED")
			p.kill()
			if err := <-lost; err == nil {
				t.Error("the first sending got a whole answer, want none")
			}
			p = start(t, dir, "")
			st, got, err := p.save(t.Context(), a, t, tag)
			p.kill()
			var v settingsapi.View[mail]
			if err != nil || st != http.StatusOK || json.Unmarshal([]byte(got), &v) != nil || v.Value.Host != "one" || v.Secrets["password"] != "usable" {
				t.Fatalf("sent again: %d %s, %v, want the section as it was saved", st, got, err)
			}
			a = appIn(t, dir, sqlitestore.Open)
			defer close(a)
			var lines struct {
				Total int `json:"total"`
			}
			if got := a.call(t, http.MethodGet, "changes", "", ""); json.Unmarshal([]byte(got.body), &lines) != nil || lines.Total != 1 {
				t.Errorf("the history: %s, want one line", got.body)
			}
			if got := a.call(t, http.MethodGet, "export", "", "").body; strings.Count(got, `"name": "one"`) != 1 {
				t.Errorf("what Saved wrote: %s, want it once", got)
			}
		})
	}
}
