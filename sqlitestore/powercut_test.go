package sqlitestore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

// The power-cut tests record what a program does to its folder and open every
// state a cut can leave. They need strace and take minutes, so they run only
// when asked: go test -run TestPowerCut -powercut 40.
var (
	powercut = flag.Int("powercut", 0, "random cuts for each kind of look the disk can have, 0 leaves the power-cut tests out")
	part     = flag.String("powercut-part", "", "run only one part of the power-cut tests, such as 2/8")
	leaves   int // tests begun so far, in their order
)

const (
	jobEnv   = "SQLITESTORE_JOB"
	dirEnv   = "SQLITESTORE_DIR"
	ackEnv   = "SQLITESTORE_ACK"
	fromEnv  = "SQLITESTORE_FROM"
	limitEnv = "SQLITESTORE_LIMIT"
)

func TestMain(m *testing.M) {
	if job := os.Getenv(jobEnv); job != "" {
		var from int
		fmt.Sscan(os.Getenv(fromEnv), &from)
		if err := work(job, os.Getenv(dirEnv), os.Getenv(ackEnv), from); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	flag.Parse()
	os.Exit(m.Run())
}

// The store of the tests: two files, and a third that version 2 brings.
func version(dir string, v int) sqlitestore.Config {
	first := []sqlitestore.Step{{SQL: `create table rows(id integer primary key autoincrement, n int not null unique, body text not null) strict;
create table total(id int primary key, n int not null) strict, without rowid; insert into total values(1, 0);`}}
	second := append(slices.Clone(first), sqlitestore.Step{SQL: `create table rows_new(id integer primary key autoincrement, n int not null unique, body text not null, twice int not null) strict;
insert into rows_new select id, n, body, 2 * n from rows; drop table rows; alter table rows_new rename to rows;`})
	c := sqlitestore.Config{Dir: dir, Version: fmt.Sprint(v), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if v == 1 {
		c.Files = []sqlitestore.File{file("accounts", first...), file("app", first...)}
	} else {
		c.Files = []sqlitestore.File{file("accounts", second...), file("app", second...), file("chats", first...)}
	}
	return c
}

// Save n goes to one of the two files, and takes an older row away now and
// then. The body makes it more than a page every few saves.
func saveN(s *sqlitestore.Set, n int) error {
	d, err := s.DB(fileOf(n))
	if err != nil {
		return err
	}
	return d.Save(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		cols, vals := "n, body", "?1, ?2"
		var twice int
		if err := tx.QueryRowContext(ctx, "select count(*) from sqlite_schema where name = 'rows' and sql like '%twice%'").Scan(&twice); err != nil {
			return err
		}
		if twice > 0 {
			cols, vals = "n, body, twice", "?1, ?2, 2 * ?1"
		}
		if _, err := tx.ExecContext(ctx, "insert into rows("+cols+") values("+vals+")", n, body(n)); err != nil {
			return err
		}
		if n%5 == 0 {
			if _, err := tx.ExecContext(ctx, "delete from rows where n = ?", n-4); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "update total set n = n + ?", n)
		return err
	})
}

func fileOf(n int) string {
	if n%2 == 0 {
		return "accounts"
	}
	return "app"
}

func body(n int) string { return strings.Repeat(fmt.Sprint(n, ","), 1+n*97%700) }

func row(n int, body string) string {
	h := sha256.Sum256([]byte(body))
	return fmt.Sprintf("%d/%x", n, h[:4])
}

// model is what a file holds after k saves.
func model(name string, k int) string {
	var rows []string
	total := 0
	for n := 1; n <= k; n++ {
		if fileOf(n) != name {
			continue
		}
		total += n
		if n+4 <= k && (n+4)%5 == 0 && fileOf(n+4) == name {
			continue
		}
		rows = append(rows, row(n, body(n)))
	}
	return fmt.Sprint(rows, total)
}

func content(s *sqlitestore.Set, name string) (string, error) {
	d, err := s.DB(name)
	if err != nil {
		return "", err
	}
	var rows []string
	total := 0
	err = d.Read(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		r, err := tx.QueryContext(ctx, "select n, body from rows order by n")
		if err != nil {
			return err
		}
		for r.Next() {
			var n int
			var b string
			if err := r.Scan(&n, &b); err != nil {
				return err
			}
			rows = append(rows, row(n, b))
		}
		return errors.Join(r.Err(), tx.QueryRowContext(ctx, "select n from total").Scan(&total))
	})
	return fmt.Sprint(rows, total), err
}

const (
	saves  = 24
	paired = 8 // so many saves beside each backup
)

// work is what the recorded program does. After an error it goes on in the same
// process, as an app does that may not end itself.
func work(job, dir, ack string, from int) error {
	runtime.LockOSThread() // strace counts the calls of each thread apart
	narrow := func(n uint64) {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: n, Max: math.MaxUint64}); err != nil {
			fmt.Fprintln(os.Stderr, "limit:", err)
		}
	}
	if n, err := strconv.ParseUint(os.Getenv(limitEnv), 10, 64); err == nil {
		signal.Ignore(syscall.SIGXFSZ)
		narrow(n)
	}
	out, err := os.OpenFile(ack, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	say := func(what string, n int) {
		for range 2 { // the fault can hit this line as well
			if _, err := fmt.Fprintf(out, "%s %d\n", what, n); err == nil {
				return
			}
		}
	}
	ctx := context.Background()
	v := 1
	switch job {
	case "update":
		v = 2
	case "back":
		if err := sqlitestore.Back(ctx, version(dir, 1), ""); err != nil {
			fmt.Fprintln(os.Stderr, "back:", err)
			// Whether it was done shows in the files.
			if err := whyNot(version(dir, 1), "app"); errors.Is(err, sqlitestore.ErrNewer) {
				if err := sqlitestore.Back(ctx, version(dir, 1), ""); err != nil {
					return err
				}
			}
		}
	}
	again := func() (s *sqlitestore.Set, err error) {
		for range 3 {
			if job == "create" {
				s, err = sqlitestore.Create(ctx, version(dir, 1))
			}
			if job != "create" || errors.Is(err, sqlitestore.ErrExists) {
				s, err = sqlitestore.Open(ctx, version(dir, v))
			}
			if err == nil {
				_, e1 := s.DB("app")
				_, e2 := s.DB("accounts")
				if err = errors.Join(e1, e2); err == nil {
					return s, nil
				}
				s.Close(ctx)
			}
			fmt.Fprintln(os.Stderr, "open:", err)
			narrow(math.MaxUint64)
		}
		return nil, err
	}
	if job == "restore" || job == "unread" {
		both := []sqlitestore.Restoring{{File: "app", Backup: filepath.Join(dir, "backups", "0.db")}, {File: "accounts", Backup: filepath.Join(dir, "backups", "accounts.db")}}
		if err := sqlitestore.Restore(ctx, version(dir, 1), both...); err != nil {
			fmt.Fprintln(os.Stderr, "restore:", err)
			both[0].WithoutToday = job == "unread" && errors.Is(err, sqlitestore.ErrToday)
			if err := sqlitestore.Restore(ctx, version(dir, 1), both...); err != nil {
				return err
			}
		}
	}
	if job == "wish" {
		return wish(ctx, dir, say, again)
	}
	s, err := again()
	if err != nil {
		return err
	}
	say("done", 0)
	if job == "restore" || job == "unread" || job == "undo" {
		if err := s.Close(ctx); err != nil { // told, and what was restored is there
			fmt.Fprintln(os.Stderr, "close:", err)
		}
		return nil
	}
	made := make(chan struct{})
	if job == "beside" {
		go func() {
			defer close(made)
			for i := 1; ; i++ {
				d, err := s.DB("app")
				if err == nil {
					err = d.Backup(ctx, filepath.Join(dir, "backups", fmt.Sprint("beside-", i, ".db")))
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, "backup beside:", err)
					return
				}
				say("beside", i)
				made <- struct{}{} // the next one begins together with the next saves
			}
		}()
		go func() {
			for {
				if _, err := content(s, "accounts"); err != nil {
					fmt.Fprintln(os.Stderr, "read beside:", err)
					return
				}
			}
		}()
	}
	for n := from + 1; n <= from+saves; n++ {
		say("start", n)
		err := saveN(s, n)
		if err != nil {
			narrow(math.MaxUint64)
		}
		if errors.Is(err, sqlitestore.ErrUnknown) {
			fmt.Fprintln(os.Stderr, "save:", err)
			if err := s.Close(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "close:", err)
			}
			if s, err = again(); err != nil {
				return err
			}
			var there bool
			if there, err = has(s, n); err == nil && !there {
				err = saveN(s, n)
			}
		} else if err != nil { // nothing was saved
			fmt.Fprintln(os.Stderr, "save:", err)
			err = saveN(s, n)
		}
		if err != nil {
			return err
		}
		say("saved", n)
		if job == "beside" && (n-from)%paired == 0 {
			<-made
		}
		if job == "rewrite" && n%5 == 0 {
			d, err := s.DB(fileOf(n))
			if err == nil {
				err = d.Rewrite(ctx)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "rewrite:", err)
			}
		}
		if job == "backup" && n%6 == 0 {
			d, err := s.DB("app")
			if err != nil {
				return err
			}
			if err := d.Backup(ctx, filepath.Join(dir, "backups", fmt.Sprint(n, ".db"))); err != nil {
				fmt.Fprintln(os.Stderr, "backup:", err)
				continue
			}
			say("backup", n)
		}
	}
	if job == "saves" || job == "beside" { // stopped as if killed: the log is left as it is
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}
	if err := s.Close(ctx); err != nil { // told, and everything saved is still there
		fmt.Fprintln(os.Stderr, "close:", err)
	}
	return nil
}

func has(s *sqlitestore.Set, n int) (there bool, err error) {
	d, err := s.DB(fileOf(n))
	if err != nil {
		return false, err
	}
	err = d.Read(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, "select exists(select 1 from rows where n = ?)", n).Scan(&there)
	})
	return there, err
}

func record(t *testing.T, job, dir string, from int, inject ...string) (*recording, error) {
	t.Helper()
	top := filepath.Dir(dir)
	base, err := load(top)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	trace, ack := filepath.Join(tmp, "trace"), filepath.Join(tmp, "ack")
	calls := straceCalls
	if strings.Contains(fmt.Sprint(inject), "pread64") {
		calls += ",pread64"
	}
	args := []string{"-f", "-qq", "-xx", "-s", "100000000", "-o", trace, "-e", "trace=" + calls, "-e", "signal=none"}
	for _, i := range inject {
		args = append(args, "-e", "inject="+i)
	}
	cmd := exec.Command("strace", append(args, os.Args[0], "-test.run=^$")...)
	cmd.Env = append(os.Environ(), jobEnv+"="+job, dirEnv+"="+dir, ackEnv+"="+ack, fmt.Sprint(fromEnv, "=", from))
	var said bytes.Buffer
	cmd.Stderr = &said
	runErr := cmd.Run()
	r, err := readRecording(trace, top, ack, base)
	if err != nil {
		t.Fatalf("%s: %v\n%s", job, err, said.String())
	}
	if err := r.same(top); err != nil {
		t.Fatalf("%s: %v\n%s", job, err, said.String())
	}
	asKilled := (job == "saves" || job == "beside") && runErr != nil && strings.Contains(runErr.Error(), "killed")
	if runErr != nil && !asKilled {
		return r, fmt.Errorf("%w: %s", runErr, said.String())
	}
	return r, nil
}

// back in place: a file keeps its number through a power cut, a file of the
// judge has a new one, so the mark in it is set to that.
func settle(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.db"))
	for _, p := range files {
		f, e := os.OpenFile(p, os.O_RDWR, 0)
		if e != nil {
			return e
		}
		var b [4]byte
		if n, _ := f.ReadAt(b[:], 68); n == 4 && binary.BigEndian.Uint32(b[:]) != 0 {
			st, e := f.Stat()
			if e != nil {
				return e
			}
			binary.BigEndian.PutUint32(b[:], uint32(st.Sys().(*syscall.Stat_t).Ino&0x3fffffff|0x40000000))
			_, e = f.WriteAt(b[:], 68)
			err = errors.Join(err, e)
		}
		err = errors.Join(err, f.Close())
	}
	return err
}

// moments are all that a sync or an answer has just made certain, the ones just
// before them, and some between.
func (r *recording) moments(random int, seed uint64) []int {
	rnd := rand.New(rand.NewPCG(seed, 1))
	var all []int
	for _, m := range r.marks {
		all = append(all, m, m-1)
	}
	for range random {
		all = append(all, 1+rnd.IntN(r.last))
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// judge opens every state and hands it to check.
func judge(t *testing.T, r *recording, check func(at int, dir string) error) {
	t.Helper()
	n, faults := cuts(r, r.moments(*powercut, 7), 6, check)
	for _, err := range faults {
		t.Error(err)
	}
	t.Logf("%d power cuts", n)
}

// noticed holds that a sync the library would leave out is found by the same
// judge.
func noticed(t *testing.T, r *recording, what string, check func(at int, dir string) error) {
	t.Helper()
	if r.forget(what) == 0 {
		t.Fatalf("there was no sync of the %s", what)
	}
	n, faults := cuts(r, r.moments(*powercut, 7), 1, check)
	if len(faults) == 0 {
		t.Errorf("without the syncs of the %s none of %d power cuts did harm", what, n)
		return
	}
	t.Logf("found after %d power cuts: %.200v", n, faults[0])
}

// cuts opens the states until enough faults are found.
func cuts(r *recording, moments []int, enough int, check func(at int, dir string) error) (int64, []error) {
	type cut struct {
		at   int
		how  string
		seed uint64
	}
	todo := make(chan cut)
	var n atomic.Int64
	var mu sync.Mutex
	var faults []error
	full := func() bool { mu.Lock(); defer mu.Unlock(); return len(faults) >= enough }
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for c := range todo {
				if full() {
					continue
				}
				top, err := os.MkdirTemp("", "powercut-")
				dir := filepath.Join(top, "sqlite-live")
				if err == nil {
					err = r.cut(c.at, c.how, c.seed).put(top)
				}
				if err == nil {
					err = settle(dir)
				}
				if err == nil {
					err = check(c.at, dir)
				}
				if n.Add(1); err != nil {
					mu.Lock()
					faults = append(faults, fmt.Errorf("cut at %d of %d, %s, seed %d: %w", c.at, r.last, c.how, c.seed, err))
					mu.Unlock()
				}
				os.RemoveAll(top)
			}
		})
	}
	for _, at := range moments {
		for _, how := range ways {
			todo <- cut{at, how, 0}
			if how == "some" || how == "torn" {
				todo <- cut{at, how, 1}
			}
		}
	}
	close(todo)
	wg.Wait()
	return n.Load(), faults
}

// holds opens version v and says whether both files hold the saves answered at
// that moment, and at most the one that was under way.
func holds(r *recording, at, v, from int, dir string) error {
	s, err := sqlitestore.Open(context.Background(), version(dir, v))
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer s.Close(context.Background())
	lo, hi := from+r.told("saved", at), from+r.told("start", at)
	var got [2]string
	for i, n := range []string{"accounts", "app"} {
		if got[i], err = content(s, n); err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	for k := lo; k <= hi; k++ {
		if got[0] == model("accounts", k) && got[1] == model("app", k) {
			return saveN(s, 1000) // and it can go on
		}
	}
	return fmt.Errorf("answered %d, begun %d, but the files hold %.300v", lo, hi, got)
}

func whyNot(c sqlitestore.Config, name string) error {
	s, err := sqlitestore.Open(context.Background(), c)
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	_, err = s.DB(name)
	return err
}

func needsStrace(t *testing.T) {
	t.Helper()
	if *powercut == 0 {
		t.Skip("run with -powercut 40")
	}
	if _, err := exec.LookPath("strace"); err != nil {
		t.Fatal(err)
	}
}

// ofThisPart begins a test that is a piece of work by itself. All parts together
// are the whole suite.
func ofThisPart(t *testing.T) {
	t.Helper()
	needsStrace(t)
	if *part == "" {
		return
	}
	var i, n int
	if _, err := fmt.Sscanf(*part, "%d/%d", &i, &n); err != nil || i < 1 || i > n {
		t.Fatalf("-powercut-part %q is no part such as 2/8", *part)
	}
	if leaves++; leaves%n != i%n {
		t.Skip("in another part")
	}
}

func TestPowerCut_create(t *testing.T) {
	ofThisPart(t)
	dir := filepath.Join(t.TempDir(), "sqlite-live")
	r, err := record(t, "create", dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at int, dir string) error {
		err := holds(r, at, 1, 0, dir)
		if errors.Is(err, sqlitestore.ErrMissing) && r.told("done", at) == 0 {
			s, err := sqlitestore.Create(context.Background(), version(dir, 1))
			if err != nil {
				return fmt.Errorf("create after a birth cut short: %w", err)
			}
			return s.Close(context.Background())
		}
		if past, e := sqlitestore.Earlier(context.Background(), version(dir, 1)); e != nil || len(past) > 0 {
			return errors.Join(err, e, fmt.Errorf("before a birth there was %v", past))
		}
		return err
	}
	judge(t, r, check)
	noticed(t, r, "folder", check)
	noticed(t, r, "folder above", check)
}

// grown makes a store with n saves whose program was killed.
func grown(t *testing.T) (dir string, n int) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "sqlite-live")
	s, err := sqlitestore.Create(t.Context(), version(dir, 1))
	if err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), jobEnv+"=saves", dirEnv+"="+dir, ackEnv+"="+filepath.Join(t.TempDir(), "ack"), fromEnv+"=0")
	cmd.Run()
	return dir, saves
}

func TestPowerCut_saves(t *testing.T) {
	ofThisPart(t)
	dir, n := grown(t)
	r, err := record(t, "saves", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at int, dir string) error { return holds(r, at, 1, n, dir) }
	judge(t, r, check)
	noticed(t, r, "log", check)
}

// TestPowerCut_rewrite writes a file anew between the saves, each of the two in turn.
func TestPowerCut_rewrite(t *testing.T) {
	ofThisPart(t)
	dir, n := grown(t)
	r, err := record(t, "rewrite", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at int, dir string) error { return holds(r, at, 1, n, dir) }
	judge(t, r, check)
	noticed(t, r, "log", check)
	dir, n = grown(t)
	r, err = record(t, "rewrite", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	noticed(t, r, "file", check)
}

func TestPowerCut_update(t *testing.T) {
	needsStrace(t)
	dir, n := grown(t)
	r, err := record(t, "update", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"copies", "mark", "folder", "file"} {
		t.Run("without the syncs of the "+what, func(t *testing.T) {
			ofThisPart(t)
			dir, n := grown(t)
			r, err := record(t, "update", dir, n)
			if err != nil {
				t.Fatal(err)
			}
			noticed(t, r, what, func(at int, dir string) error { return holds(r, at, 2, n, dir) })
		})
	}
	// Whoever starts next may be the old version or the new one.
	for v := 1; v <= 2; v++ {
		t.Run(fmt.Sprint("then version ", v), func(t *testing.T) {
			ofThisPart(t)
			judge(t, r, func(at int, dir string) error {
				err := holds(r, at, v, n, dir)
				if v == 1 && errors.Is(err, sqlitestore.ErrNewer) {
					for _, name := range []string{"accounts", "app"} { // both are on the new form, not one
						if e := settle(dir); e != nil { // the log held the old mark
							return e
						}
						if e := whyNot(version(dir, 1), name); !errors.Is(e, sqlitestore.ErrNewer) {
							return fmt.Errorf("one file is new and %s is not: %w", name, e)
						}
					}
					if e := settle(dir); e != nil {
						return e
					}
					return holds(r, at, 2, n, dir)
				}
				if err != nil && v == 1 && r.told("done", at) > 0 {
					return fmt.Errorf("after the update: %w", err)
				}
				if err == nil && v == 2 && r.told("done", at) == 0 { // and the way back is open
					if err := sqlitestore.Back(context.Background(), version(dir, 1), ""); err != nil {
						return fmt.Errorf("back after it: %w", err)
					}
					return holds(&recording{}, 0, 1, n, dir)
				}
				return err
			})
		})
	}
}

// TestPowerCut_undo cuts the power a second time, while a start puts back what
// the first one had left half done.
func TestPowerCut_undo(t *testing.T) {
	ofThisPart(t)
	first, n := grown(t)
	r, err := record(t, "update", first, n)
	if err != nil {
		t.Fatal(err)
	}
	end := slices.IndexFunc(r.marks, func(at int) bool { return r.told("done", at) > 0 })
	const states = 12
	for i := range states {
		at := r.marks[i*end/states]
		dir := filepath.Join(t.TempDir(), "sqlite-live")
		if err := errors.Join(r.cut(at, "some", uint64(i)).put(filepath.Dir(dir)), settle(dir)); err != nil {
			t.Fatal(err)
		}
		undo, err := record(t, "undo", dir, n)
		if err != nil && !strings.Contains(err.Error(), sqlitestore.ErrNewer.Error()) {
			t.Errorf("after a cut at %d: %v", at, err)
			continue
		}
		judge(t, undo, func(at int, dir string) error {
			err := holds(undo, at, 1, n, dir)
			if errors.Is(err, sqlitestore.ErrNewer) { // the update had come to its end
				err = errors.Join(settle(dir), holds(undo, at, 2, n, dir))
			}
			return err
		})
	}
}

func TestPowerCut_back(t *testing.T) {
	ofThisPart(t)
	dir, n := grown(t)
	s, err := sqlitestore.Open(t.Context(), version(dir, 2))
	if err != nil {
		t.Fatal(err)
	}
	for i := n + 1; i <= n+3; i++ { // these are lost by going back
		if err := saveN(s, i); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	r, err := record(t, "back", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	judge(t, r, func(at int, dir string) error {
		err := holds(r, at, 1, n, dir)
		if errors.Is(err, sqlitestore.ErrNewer) && r.told("done", at) == 0 { // not gone back yet
			if e := settle(dir); e != nil {
				return e
			}
			return holds(&recording{}, 0, 2, n+3, dir)
		}
		return err
	})
}

// TestPowerCut_failingDisk lets one call of the program fail, each in its turn,
// and cuts the power afterwards. A sync that failed may have lost what it was
// for, whatever a later one answers.
func TestPowerCut_failingDisk(t *testing.T) {
	needsStrace(t)
	for _, job := range []string{"create", "saves", "moved", "rewrite", "update", "back", "backup", "restore", "wish"} {
		for _, fault := range []string{"fsync:error=EIO", "fdatasync:error=EIO", "pwrite64:error=ENOSPC", "pwrite64:error=EIO", "ftruncate:error=EIO", "write:error=ENOSPC", "renameat:error=EIO", "unlinkat:error=EIO"} {
			t.Run(job+"/"+fault, func(t *testing.T) { failing(t, job, fault, "") })
		}
	}
}

// TestPowerCut_deadDisk goes on failing from one call on. The program cannot do
// its work then, and what it had answered has to be there all the same.
func TestPowerCut_deadDisk(t *testing.T) {
	needsStrace(t)
	for _, job := range []string{"saves", "update"} {
		for _, fault := range []string{"fsync,fdatasync:error=EIO", "pwrite64:error=EIO", "pread64:error=EIO"} {
			t.Run(job+"/"+fault, func(t *testing.T) { failing(t, job, fault, "+") })
		}
	}
}

func failing(t *testing.T, job, fault, lasts string) {
	ofThisPart(t)
	runs, all := 0, int64(0)
	for nth := 1; ; nth++ {
		dir, n := filepath.Join(t.TempDir(), "sqlite-live"), 0
		switch job {
		case "create":
		case "wish":
			dir, n = wished(t)
		default:
			dir, n = grown(t)
		}
		switch job {
		case "back":
			s, err := sqlitestore.Open(t.Context(), version(dir, 2))
			if err != nil {
				t.Fatal(err)
			}
			closed(t, s)
		case "backup", "restore":
			saved(t, dir)
		}
		if job == "restore" {
			further(t, dir, n)
		}
		does := job
		if job == "moved" { // after an orderly end, and without the logs
			does = "saves"
			closed(t, open(t, version(dir, 1)))
			logs, err := filepath.Glob(filepath.Join(dir, "*.db-wal"))
			for _, p := range logs {
				err = errors.Join(err, os.Remove(p))
			}
			if err != nil || len(logs) != 2 {
				t.Fatal("the logs left behind:", logs, err)
			}
		}
		r, err := record(t, does, dir, n, fmt.Sprint(fault, ":when=", nth, lasts))
		if r.hit == 0 {
			if err != nil {
				t.Errorf("without a failing call: %v", err)
			}
			break
		}
		// The fault can hit a write of Go's own runtime, which ends the program.
		// Its files have to be right all the same.
		if err != nil && lasts == "" && !strings.Contains(err.Error(), "netpollBreak") {
			t.Errorf("call %d: the program could not go on: %v", nth, err)
			continue
		}
		runs++
		rnd := rand.New(rand.NewPCG(uint64(nth), 3))
		moments := []int{r.last, r.hit, r.hit + 1}
		// What the program does next is where a failure it has heard of goes wrong.
		const next = 3
		after := slices.DeleteFunc(slices.Clone(r.marks), func(m int) bool { return m <= r.hit })
		slices.Sort(after)
		moments = append(moments, after[:min(next, len(after))]...)
		for range max(1, *powercut/4) {
			moments = append(moments, r.hit+rnd.IntN(r.last-r.hit+1))
		}
		v := 1
		if job == "update" {
			v = 2
		}
		cut, faults := cuts(r, moments, 2, func(at int, dir string) error {
			switch job {
			case "restore":
				return restored(r, at, n, dir)
			case "wish":
				return granted(r, at, n, dir)
			}
			err := holds(r, at, v, n, dir)
			if job == "backup" {
				return errors.Join(r.backups(at, dir), err)
			}
			if job == "create" && errors.Is(err, sqlitestore.ErrMissing) && r.told("done", at) == 0 {
				return nil
			}
			if job == "back" && errors.Is(err, sqlitestore.ErrNewer) && r.told("done", at) == 0 {
				return nil
			}
			return err
		})
		all += cut
		for _, err := range faults {
			t.Errorf("call %d failed, then %v", nth, err)
		}
		if t.Failed() && nth > 3 {
			break
		}
	}
	t.Logf("%d runs with a failing call, %d power cuts after it", runs, all)
}

// saved makes the folder of the backups, with one of each file after n saves.
func saved(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := open(t, version(dir, 1))
	for file, name := range map[string]string{"app": "0.db", "accounts": "accounts.db"} {
		if err := db(t, s, file).Backup(t.Context(), filepath.Join(dir, "backups", name)); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
}

// backups says whether every backup the program had answered with yes is there
// and holds its moment.
func (r *recording) backups(at int, dir string) error {
	for _, x := range r.says {
		if x.what != "backup" || x.enter > at {
			continue
		}
		got, err := backupHolds(filepath.Join(dir, "backups", fmt.Sprint(x.n, ".db")))
		if err != nil {
			return fmt.Errorf("backup %d: %w", x.n, err)
		}
		if got != model("app", x.n) {
			return fmt.Errorf("backup %d holds %.200s", x.n, got)
		}
	}
	return nil
}

func TestPowerCut_backup(t *testing.T) {
	ofThisPart(t)
	dir, n := grown(t)
	saved(t, dir)
	r, err := record(t, "backup", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at int, dir string) error {
		return errors.Join(r.backups(at, dir), holds(r, at, 1, n, dir))
	}
	judge(t, r, check)
	noticed(t, r, "copies", check)
}

func restored(r *recording, at, n int, dir string) error {
	s, err := sqlitestore.Open(context.Background(), version(dir, 1))
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	accounts, e1 := content(s, "accounts")
	app, e2 := content(s, "app")
	if err := errors.Join(e1, e2, r.setAside(at, dir)); err != nil {
		return err
	}
	if accounts == model("accounts", n) && app == model("app", n) || accounts == model("accounts", n+3) && app == model("app", n+3) && r.told("done", at) == 0 {
		return nil
	}
	return fmt.Errorf("the restored files hold %.200s and %.200s", accounts, app)
}

func TestPowerCut_restore(t *testing.T) {
	ofThisPart(t)
	dir, n := grown(t)
	saved(t, dir)
	further(t, dir, n)
	r, err := record(t, "restore", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	judge(t, r, func(at int, dir string) error { return restored(r, at, n, dir) })
}

// A disk can fail to give back one place of a file that SQLite opens.
func TestRestore_placeNobodyCanRead(t *testing.T) {
	needsStrace(t)
	dir, n := grown(t)
	saved(t, dir)
	further(t, dir, n)
	ack := filepath.Join(t.TempDir(), "ack")
	const calls = "read,copy_file_range,sendfile,splice" // SQLite reads with pread64
	cmd := exec.Command("strace", "-f", "-qq", "-o", filepath.Join(t.TempDir(), "trace"), "-P", filepath.Join(dir, "app.db"), "-e", "trace="+calls, "-e", "inject="+calls+":error=EIO", os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), jobEnv+"=unread", dirEnv+"="+dir, ackEnv+"="+ack, fmt.Sprint(fromEnv, "=", n))
	said, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(said), sqlitestore.ErrToday.Error()) {
		t.Fatalf("Restore() error = %v, and it said %q, want a question first and then the backup", err, said)
	}
	if err := restored(&recording{}, 0, n, dir); err != nil {
		t.Error(err)
	}
	// A failed sync says nothing about what can be read, so nobody is asked to give
	// up the file of today.
	cmd = exec.Command("strace", "-f", "-qq", "-o", filepath.Join(t.TempDir(), "trace"), "-P", filepath.Join(dir, "app.db"), "-e", "trace=fsync,fdatasync", "-e", "inject=fsync,fdatasync:error=EIO:when=1", os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), jobEnv+"=unread", dirEnv+"="+dir, ackEnv+"="+ack, fmt.Sprint(fromEnv, "=", n))
	if said, err := cmd.CombinedOutput(); err != nil || strings.Contains(string(said), sqlitestore.ErrToday.Error()) || !strings.Contains(string(said), "restore:") {
		t.Errorf("Restore() with a failed sync error = %v, and it said %q, want the failure alone", err, said)
	}
	past, err := sqlitestore.Earlier(context.Background(), version(dir, 1))
	if err != nil || len(past) != 3 {
		t.Fatalf("Earlier() = %+v, %v, want what all three have replaced", past, err)
	}
	if err := sqlitestore.Back(t.Context(), version(dir, 1), past[1].Name); err != nil {
		t.Fatal(err)
	}
	if got, err := content(open(t, version(dir, 1)), "app"); err != nil || got != model("app", n+3) {
		t.Errorf("the file with that place is %.200s, %v, want it kept as it was", got, err)
	}
}

// further restores the backup once, and then saves three times more.
func further(t *testing.T, dir string, n int) {
	t.Helper()
	if err := sqlitestore.Restore(t.Context(), version(dir, 1), sqlitestore.Restoring{File: "app", Backup: filepath.Join(dir, "backups", "0.db")}); err != nil {
		t.Fatal(err)
	}
	s := open(t, version(dir, 1))
	for i := n + 1; i <= n+3; i++ {
		if err := saveN(s, i); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
}

// setAside says whether what the restore before this one had replaced is still
// there, and after the end what this one has.
func (r *recording) setAside(at int, dir string) error {
	if r.base == nil {
		return nil
	}
	first := r.base.first["sqlite-live"].first["before-1"].first["app.db"].base
	all, err := sqlitestore.Earlier(context.Background(), version(dir, 1))
	if err != nil {
		return err
	}
	found := false
	for _, x := range all {
		b, err := os.ReadFile(filepath.Join(dir, x.Name, "app.db"))
		if err != nil {
			return err
		}
		found = found || bytes.Equal(b, first)
	}
	if !found || r.told("done", at) > 0 && len(all) != 2 {
		return fmt.Errorf("what the restores have replaced: %+v, the first one's is there: %v", all, found)
	}
	return nil
}

// TestPowerCut_shortWrites lets the system cut a write short in the middle, as
// it does on a full disk.
func TestPowerCut_shortWrites(t *testing.T) {
	ofThisPart(t)
	runs, all := 0, int64(0)
	for limit := 3000; limit < 90_000; limit += 4973 {
		dir, n := grown(t)
		t.Setenv(limitEnv, strconv.Itoa(limit))
		r, err := record(t, "saves", dir, n)
		if err != nil {
			t.Errorf("limit %d: %v", limit, err)
			continue
		}
		runs++
		done, faults := cuts(r, r.moments(max(1, *powercut/8), uint64(limit)), 2, func(at int, dir string) error { return holds(r, at, 1, n, dir) })
		all += done
		for _, err := range faults {
			t.Errorf("limit %d, then %v", limit, err)
		}
		os.Unsetenv(limitEnv)
	}
	t.Logf("%d runs with a write cut short, %d power cuts", runs, all)
}

// TestPowerCut_beside cuts the power while a backup and a reader are at work
// beside the saves.
func TestPowerCut_beside(t *testing.T) {
	ofThisPart(t)
	dir, n := grown(t)
	saved(t, dir)
	r, err := record(t, "beside", dir, n)
	if err != nil {
		t.Fatal(err)
	}
	made := r.told("beside", r.last)
	if made < saves/paired {
		t.Fatalf("%d backups were made beside the saves, want %d", made, saves/paired)
	}
	judge(t, r, func(at int, dir string) error {
		for i := 1; i <= r.told("beside", at); i++ {
			got, err := backupHolds(filepath.Join(dir, "backups", fmt.Sprint("beside-", i, ".db")))
			if err != nil {
				return fmt.Errorf("backup %d: %w", i, err)
			}
			one := false
			for k := n; k <= n+r.told("start", at); k++ {
				one = one || got == model("app", k)
			}
			if !one {
				return fmt.Errorf("backup %d holds no single moment: %.200s", i, got)
			}
		}
		return holds(r, at, 1, n, dir)
	})
	t.Logf("%d backups beside %d saves", made, saves)
}

// backupHolds restores a backup into an empty store and reads it.
func backupHolds(p string) (string, error) {
	top, err := os.MkdirTemp("", "backup-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(top)
	c := version(filepath.Join(top, "sqlite-live"), 1)
	if err := sqlitestore.Restore(context.Background(), c, sqlitestore.Restoring{File: "app", Backup: p}); err != nil {
		return "", err
	}
	s, err := sqlitestore.Open(context.Background(), c)
	if err != nil {
		return "", err
	}
	got, err := content(s, "app")
	return got, errors.Join(err, s.Close(context.Background()))
}

// TestPowerCut_eachSync leaves out one sync after the other and lists those whose
// loss no power cut shows: nothing needs them, or the judge does not see it.
func TestPowerCut_eachSync(t *testing.T) {
	needsStrace(t)
	for _, job := range []string{"create", "saves", "update", "backup", "restore"} {
		t.Run(job, func(t *testing.T) {
			ofThisPart(t)
			dir, n := filepath.Join(t.TempDir(), "sqlite-live"), 0
			if job != "create" {
				dir, n = grown(t)
			}
			if job == "backup" || job == "restore" {
				saved(t, dir)
			}
			if job == "restore" {
				further(t, dir, n)
			}
			r, err := record(t, job, dir, n)
			if err != nil {
				t.Fatal(err)
			}
			check := func(at int, dir string) error {
				switch job {
				case "restore":
					return restored(r, at, n, dir)
				case "backup":
					return errors.Join(r.backups(at, dir), holds(r, at, 1, n, dir))
				case "update":
					return holds(r, at, 2, n, dir)
				}
				err := holds(r, at, 1, n, dir)
				if job == "create" && errors.Is(err, sqlitestore.ErrMissing) && r.told("done", at) == 0 {
					return nil
				}
				return err
			}
			all, silent := 0, []string{}
			for k, p := range r.paths() {
				syncs := k.syncs
				for i, s := range syncs {
					all++
					var after []int
					for _, m := range r.marks {
						if m > s.exit {
							after = append(after, m-1, m)
						}
					}
					const most = 40
					if len(after) > most { // the loss shows soon, or at the end
						after = append(after[:most-2:most-2], after[len(after)-2:]...)
					}
					k.syncs = slices.Concat(syncs[:i:i], syncs[i+1:])
					if _, faults := cuts(r, after, 1, check); len(faults) == 0 {
						silent = append(silent, fmt.Sprintf("%d %s", s.exit, p))
					}
				}
				k.syncs = syncs
			}
			t.Logf("%d of %d syncs can be left out and nothing shows:\n%s", len(silent), all, strings.Join(silent, "\n"))
		})
	}
}
