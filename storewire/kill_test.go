package storewire_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
)

const (
	envDir  = "STOREWIRE_TEST_DIR"
	envKill = "STOREWIRE_TEST_KILL"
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
	open := sqlitestore.Open
	if _, err := os.Stat(dir); err != nil {
		open = sqlitestore.Create
	}
	a := appIn(t, dir, open)
	stop := func() {
		fmt.Println("\nSTOPPED")
		select {}
	}
	switch os.Getenv(envKill) {
	case "before the save":
		storetest.AtCommit(t, a.db(t), stop, nil)
	case "after the save":
		storetest.AtCommit(t, a.db(t), nil, stop)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv(envKill) == "in the answer" {
			w = firstBytes{w, stop}
		}
		a.api.ServeHTTP(w, r.WithContext(covered(r.Context())))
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

func (p *program) add(ctx context.Context) (int, string, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+"/api/notes/add", strings.NewReader(`{"text":"milk"}`))
	if err != nil {
		return 0, "", err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Wire-Version", "1.0")
	r.Header.Set("Idempotency-Key", `"`+strings.Repeat("k", 22)+`"`)
	r.Header.Set("Account-Expect", `"`+strings.Repeat("A", 22)+`"`)
	// Go's own transport sends a request with a key again by itself.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Do(r)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, string(b), err
}

// The program is killed while it answers, and started again. The client sends
// the same request to it: one note, and one success.
func TestAKilledProgram(t *testing.T) {
	for _, when := range []string{"before the save", "after the save", "in the answer"} {
		t.Run(when, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "live")
			p := start(t, dir, when)
			lost := make(chan error, 1)
			go func() {
				_, _, err := p.add(t.Context())
				lost <- err
			}()
			p.wait(t, "STOPPED")
			p.kill()
			if err := <-lost; err == nil {
				t.Error("the first sending got a whole answer, want none")
			}
			notes := func() (n int) {
				t.Helper()
				a := appIn(t, dir, sqlitestore.Open)
				n = count(t, a.db(t), "select count(*) from notes")
				if err := a.set.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n, want := notes(), map[bool]int{true: 0, false: 1}[when == "before the save"]; n != want {
				t.Fatalf("%d notes when it was killed, want %d", n, want)
			}
			p = start(t, dir, "")
			if st, got, err := p.add(t.Context()); err != nil || st != http.StatusOK || !strings.HasPrefix(got, `{"number":1}`) {
				t.Errorf("sent again: %d %s, %v, want 200 and note 1", st, got, err)
			}
			p.kill()
			if n := notes(); n != 1 {
				t.Errorf("%d notes, want 1", n)
			}
		})
	}
}
