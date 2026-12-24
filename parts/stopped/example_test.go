package stopped_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/api"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/parts/jobs"
	"github.com/cplieger/go/parts/jobtable"
	"github.com/cplieger/go/parts/stopped"
	"github.com/cplieger/go/process/command"
	"github.com/cplieger/go/process/job"
)

const (
	store   = "/data/shelf.db"
	keyFile = "/data/keys/shelf.key"
	socket  = "/data/run/shelf.sock"
)

var (
	schema    = bolttable.Must(bolttable.NewSchema("shelf"))
	own       = bolttable.Must(schema.Namespace("own", bolttable.NamespaceOptions{ID: "shelf"}))
	kept      = bolttable.Must(jobtable.Define(own, "shelf.jobs"))
	passwords = bolttable.Must(bolttable.DefineTable(own, "passwords", bolttable.StringKey{}, bolttable.JSON[string](), bolttable.TableOptions{ID: "shelf.passwords"}))
)

// description is the file api's Generate wrote:
//
//	//go:embed openapi.json
var description []byte

// shelf is the app with its files open.
type shelf struct {
	db     *bolttable.DB
	runner *job.Runner
	calls  *api.API
}

type scanStart struct {
	Body struct {
		Folder string `json:"folder"`
	}
}

func open(ctx context.Context) (*shelf, error) {
	key, err := sealed.OpenKeyFile(keyFile)
	if _, none := os.Stat(store); errors.Is(err, fs.ErrNotExist) && errors.Is(none, fs.ErrNotExist) {
		key, err = sealed.CreateKeyFile(keyFile) // only for a new app: with data there, the lost key must come back
	}
	if err != nil {
		return nil, err
	}
	db, err := bolttable.Open(ctx, store, schema, bolttable.Options{Name: "shelf", Key: bolttable.Key{ID: key.ID(), Has: key.Has}})
	if err != nil {
		return nil, err
	}
	runner, jobCalls, err := jobs.New(ctx, job.Config{Store: kept.In(db), Kinds: []job.Kind{{Name: "scan", Work: scan}}}, nil)
	if err != nil {
		return nil, errors.Join(err, db.Close(ctx))
	}
	start := jobs.Start(runner, "scan", "/api/scans", "shelf.scan", "Counts what is in a folder.",
		func(_ context.Context, in scanStart) (target string, input any, err error) {
			return in.Body.Folder, nil, nil
		})
	calls, err := api.New(api.Config{
		Title: "shelf", Version: "1.0", Description: description, Guard: server, Calls: slices.Concat(jobCalls, []api.Call{start}),
		Permissions: []api.Permission{jobs.Read, jobs.Stop, {Name: "shelf.scan", About: "Scan a folder."}},
	})
	if err != nil {
		return nil, errors.Join(err, db.Close(ctx))
	}
	return &shelf{db: db, runner: runner, calls: calls}, nil
}

func scan(_ context.Context, run *job.Run) error {
	all, err := os.ReadDir(run.Job().Target)
	if err != nil {
		return job.Fail("folder_away", err)
	}
	run.Progress(len(all), len(all))
	return nil
}

// server is who calls over the socket: only the app's own user can.
func server(r *http.Request, need string) (*api.Who, error) {
	return &api.Who{Context: r.Context(), ID: "server", Name: "server", Holds: []string{need}}, nil
}

// begin opens the files and lets the jobs run. It serves the running app, and
// a command when no app runs.
func begin(ctx context.Context) (http.Handler, func() error, error) {
	s, err := open(ctx)
	if err != nil {
		return nil, nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	var work sync.WaitGroup
	work.Go(func() { s.runner.Run(ctx) })
	return s.calls.For(server), func() error {
		stop()
		work.Wait()
		return s.db.Close(context.WithoutCancel(ctx))
	}, nil
}

// newKey seals every password again.
func newKey(ctx context.Context, both, fresh *sealed.Sealer) error {
	options := bolttable.Options{Name: "shelf", Key: bolttable.Key{ID: fresh.ID(), Has: both.Has}}
	return bolttable.Rewrite(ctx, store, schema, options, func(_ context.Context, tx *bolttable.Tx) error {
		again := map[string]string{}
		if err := passwords.Scan(tx.Read(), bolttable.Range{}, func(name string, text *string) (bool, error) {
			plain, err := both.Open(sealed.Purpose("password/"+name), *text)
			if err != nil {
				return false, fmt.Errorf("%s: %w", name, err)
			}
			again[name], err = fresh.Seal(sealed.Purpose("password/"+name), plain)
			return true, err
		}); err != nil {
			return err
		}
		for name, text := range again {
			if err := passwords.Put(tx, name, &text); err != nil {
				return err
			}
		}
		return nil
	})
}

// A whole app without a page: "shelf" serves, and beside it or without it
//
//	shelf calls
//	shelf run scan.start '{"folder": "/media"}'
//	shelf new-key
func Example() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 {
		os.Exit(command.Run(ctx, command.Env{ //nolint:gocritic // the process ends here
			In: os.Stdin, Out: os.Stdout, Err: os.Stderr, Describe: description, Socket: socket, Open: begin,
			Stopped: []command.Stopped{stopped.NewKey("new-key", "Gives the stored passwords a new key.", keyFile, stopped.Sealed{Path: store, Change: newKey})},
		}, os.Args[1:]))
	}
	calls, end, err := begin(ctx)
	if err == nil {
		err = errors.Join(command.Serve(ctx, socket, calls, slog.Default()), end())
	}
	if err != nil {
		slog.Error("the app ended", "error", err)
	}
}
