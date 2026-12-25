package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const description = `{"x-common-codes": ["busy"], "x-codes": [{"code": "busy", "about": "Try again."}, {"code": "taken", "about": "Somebody has this name."}], "paths": {
  "/api/pictures/{id}": {"put": {"operationId": "pictures.save", "description": "Saves a picture.", "x-permission": "admin",
      "parameters": [{"name": "id", "in": "path", "required": true}],
      "requestBody": {"content": {"image/jpeg": {}, "image/png": {}}}}},
  "/api/people": {
    "get": {"operationId": "people.list", "description": "Lists people.", "x-permission": "people.read",
      "parameters": [{"name": "limit", "in": "query"}, {"name": "role", "in": "query"}]},
    "post": {"operationId": "people.make", "description": "Makes a person.", "x-permission": "people.manage", "x-codes": ["taken", "busy"],
      "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/NewPerson"}}}}}},
  "/api/people/{id}": {
    "put": {"operationId": "people.save", "description": "Saves a person.", "x-permission": "people.manage",
      "parameters": [{"name": "id", "in": "path", "required": true}, {"name": "If-Match", "in": "header"}],
      "requestBody": {"content": {"application/json": {}}}}},
  "/api/moved": {"post": {"operationId": "app.moved", "description": "Sends on.", "x-permission": "admin",
      "requestBody": {"content": {"application/json": {}}}}},
  "/api/gone": {"get": {"operationId": "app.gone", "description": "Ends in the middle.", "x-permission": "admin", "parameters": [{"name": "token", "in": "query"}]}},
  "/api/roles/{role}": {"put": {"operationId": "roles.save", "description": "Saves a role.", "x-permission": "admin",
      "parameters": [{"name": "role", "in": "path", "required": true}],
      "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/NewPerson"}}}}}},
  "/api/broken": {"post": {"operationId": "app.break", "description": "Fails.", "x-permission": "admin"}}},
  "components": {"schemas": {
    "NewPerson": {"properties": {"role": {"$ref": "#/components/schemas/Role"}}}, "Role": {"enum": ["a"]}, "Other": {}}}}`

// echo answers what reached it, so a test sees where each field went.
func echo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.URL.Path == "/api/moved":
		http.Redirect(w, r, "/api/people", http.StatusTemporaryRedirect)
	case r.URL.Path == "/api/gone":
		panic(http.ErrAbortHandler)
	case r.URL.Path == "/api/broken":
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"code":"internal_error"}`)
	case bytes.Contains(body, []byte("taken")):
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"code":"taken"}`)
	default:
		_ = json.NewEncoder(w).Encode(map[string]string{"type": r.Header.Get("Content-Type"), "line": r.Method + " " + r.URL.RequestURI(), "match": r.Header.Get("If-Match"), "body": string(body)})
	}
}

// serve starts Serve on a socket of its own and returns its path.
func serve(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cmd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "run", "app.sock")
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Serve(ctx, path, http.HandlerFunc(echo), slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("Serve = %v, want nil after its context ended", err)
		}
	})
	for range 200 {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the socket did not appear")
	return ""
}

func run(socket, stdin string, args ...string) (code int, out, errs string) {
	return runIn(Env{Socket: socket}, stdin, args...)
}

func runIn(env Env, stdin string, args ...string) (code int, out, errs string) {
	var o, e bytes.Buffer
	env.In, env.Out, env.Err, env.Describe = strings.NewReader(stdin), &o, &e, []byte(description)
	code = Run(context.Background(), env, args)
	return code, o.String(), e.String()
}

func TestCall(t *testing.T) {
	t.Run("running", func(t *testing.T) { testCall(t, Env{Socket: serve(t)}) })
	t.Run("stopped", func(t *testing.T) {
		opened, closed := 0, 0
		testCall(t, Env{Open: func(context.Context) (http.Handler, func() error, error) {
			opened++
			return http.HandlerFunc(echo), func() error { closed++; return nil }, nil
		}})
		if opened == 0 || closed != opened {
			t.Errorf("the files were opened %d times and closed %d times", opened, closed)
		}
	})
}

// A call to a stopped app fails when the app's files cannot be had, and is
// not sure when they do not close.
func TestCallStoppedApp(t *testing.T) {
	held := Env{Open: func(context.Context) (http.Handler, func() error, error) {
		return nil, nil, errors.New("the app is running: stop it first")
	}}
	if code, out, errs := runIn(held, "", "call", "people.list"); code != NotReached || out != "" || !strings.Contains(errs, "stop it first") {
		t.Errorf("held files: %d, %q, %q; want %d and why", code, out, errs, NotReached)
	}
	full := Env{Open: func(context.Context) (http.Handler, func() error, error) {
		return http.HandlerFunc(echo), func() error { return errors.New("no space left") }, nil
	}}
	if code, _, errs := runIn(full, "", "call", "people.list"); code != NotSure || !strings.Contains(errs, "no space left") {
		t.Errorf("files that do not close: %d, %q; want %d and why", code, errs, NotSure)
	}
}

func testCall(t *testing.T, env Env) {
	tests := []struct {
		name, stdin string
		args        []string
		code        int
		want        string // in the answer, or in the words about the command
	}{
		{"no input", "", []string{"call", "people.list"}, Done, `GET /api/people"`},
		{"query", "", []string{"call", "people.list", `{"limit": 12345678901234567, "role": ["a", "b c"]}`}, Done, `limit=12345678901234567\u0026role=a\u0026role=b+c`},
		{"body from a pipe", `{"name": "Ann", "password": "x"}`, []string{"call", "people.make", "-"}, Done, `{\"name\":\"Ann\",\"password\":\"x\"}`},
		{"address, header and body", "", []string{"call", "people.save", `{"id": "a/b", "If-Match": "\"3\"", "name": "Bo"}`}, Done, `PUT /api/people/a%2Fb`},
		{"refused", "", []string{"call", "people.make", `{"name": "taken"}`}, Refused, `{"code":"taken"}`},
		{"failed", "", []string{"call", "app.break"}, NotSure, `internal_error`},
		{"no redirect is followed", "", []string{"call", "app.moved", `{"secret": 1}`}, NotSure, ""},
		{"ended in the middle", "", []string{"call", "app.gone", `{"token": "geheim"}`}, NotSure, ""},
		{"a name in the address and the body", "", []string{"call", "roles.save", `{"role": "a"}`}, WrongUse, "give the body apart"},
		{"the body apart", "", []string{"call", "roles.save", `{"role": "a", "body": {"role": "b"}}`}, Done, `"body":"{\"role\":\"b\"}"`},
		{"something beside the body", "", []string{"call", "roles.save", `{"role": "a", "x": 1, "body": {}}`}, WrongUse, "does not take x"},
		{"a body nobody takes", "", []string{"call", "people.list", `{"body": {}}`}, WrongUse, "does not take a body"},
		{"unknown call", "", []string{"call", "people.kill"}, WrongUse, "near it are people.list, people.make, people.save, and"},
		{"a typo in the area", "", []string{"call", "peopel.save"}, WrongUse, "near it are people.save, pictures.save, roles.save, and"},
		{"a typo in the end", "", []string{"call", "people.mak"}, WrongUse, "near it are people.make, and"},
		{"its words another way", "", []string{"call", "make-people"}, WrongUse, "near it are people.make, and"},
		{"a key in the wrong place", "", []string{"call", "k9XyQ2"}, WrongUse, "no such call; \"calls\" lists all"},
		{"missing part of the address", "", []string{"call", "people.save", `{"name": "Bo"}`}, WrongUse, "id is missing"},
		{"way out of the address", "", []string{"call", "people.save", `{"id": ".."}`}, WrongUse, "cannot stand in an address"},
		{"field nobody takes", "", []string{"call", "people.list", `{"limt": 3}`}, WrongUse, "does not take limt"},
		{"not JSON", "", []string{"call", "people.list", `limit=3`}, WrongUse, "not a JSON object"},
		{"two objects", "", []string{"call", "people.list", `{} {}`}, WrongUse, "after the JSON object"},
		{"a file", "\x89PNG\r\n\x1a\nrest", []string{"call", "pictures.save", `{"id": 7}`}, Done, `"type":"image/png"`},
		{"a file of an unknown kind", "text", []string{"call", "pictures.save", `{"id": 7}`}, Done, `"type":"image/jpeg"`},
		{"no file", "", []string{"call", "pictures.save", `{"id": 7}`}, WrongUse, "< file"},
		{"a field beside a file", "x", []string{"call", "pictures.save", `{"id": 7, "x": 1}`}, WrongUse, "does not take x"},
		{"nothing", "", nil, WrongUse, "use: calls"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errs := runIn(env, tt.stdin, tt.args...)
			if code != tt.code || !strings.Contains(out+errs, tt.want) {
				t.Errorf("Run(%q) = %d, out %q, err %q; want %d with %q", tt.args, code, out, errs, tt.code, tt.want)
			}
			if strings.Contains(out+errs, "geheim") {
				t.Errorf("out %q, err %q show a part of the input", out, errs)
			}
			if tt.code == WrongUse && out != "" {
				t.Errorf("out = %q, want words about the command on Err only", out)
			}
		})
	}
	if _, out, _ := runIn(env, "", "call", "people.save", `{"id": 7, "If-Match": "\"3\"", "name": "Bo"}`); !strings.Contains(out, `"match":"\"3\""`) || !strings.Contains(out, `{\"name\":\"Bo\"}`) {
		t.Errorf("out = %q, want the header sent as one and only the rest in the body", out)
	}
}

func TestCallWithoutApp(t *testing.T) {
	code, out, errs := run(filepath.Join(t.TempDir(), "none.sock"), "", "call", "people.list")
	if code != NotReached || out != "" || !strings.Contains(errs, "the app was not reached") {
		t.Errorf("Run = %d, %q, %q; want %d and why", code, out, errs, NotReached)
	}
}

// With a socket and Open, the running app answers, and Open only without one.
func TestCallFallsBackToTheFiles(t *testing.T) {
	opened := 0
	env := Env{Open: func(context.Context) (http.Handler, func() error, error) {
		opened++
		return http.HandlerFunc(echo), func() error { return nil }, nil
	}}
	for i, socket := range []string{serve(t), filepath.Join(t.TempDir(), "none.sock")} {
		env.Socket = socket
		if code, out, errs := runIn(env, "", "call", "people.make", `{"name": "Bo"}`); code != Done || !strings.Contains(out, `Bo`) || opened != i {
			t.Errorf("Run = %d, %q, %q, opened %d times; want %d with the body and %d", code, out, errs, opened, Done, i)
		}
	}
	if code, _, errs := runIn(env, "", "run", "people.list"); code != WrongUse || !strings.Contains(errs, "starts a job") {
		t.Errorf("run of a call without a job = %d, %q; want %d and why", code, errs, WrongUse)
	}
	ended, stop := context.WithCancel(t.Context())
	stop()
	var said strings.Builder
	if code := Run(ended, Env{Out: io.Discard, Err: &said, Describe: []byte(description), Open: func(context.Context) (http.Handler, func() error, error) {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), func() error { return nil }, nil
	}}, []string{"call", "people.list"}); code != NotSure || !strings.Contains(said.String(), "stopped before") {
		t.Errorf("a command that was stopped = %d, %q; want %d and why", code, said.String(), NotSure)
	}
	if code, _, errs := runIn(Env{}, "", "call", "people.list"); code != NotReached {
		t.Errorf("an app without socket and Open = %d, %q; want %d", code, errs, NotReached)
	}
	if _, _, errs := runIn(env, "", "call", "hunter2"); strings.Contains(errs, "hunter2") {
		t.Errorf("a call nobody knows is said again: %q", errs)
	}
}

// The list and the explanation need no running app.
func TestCalls(t *testing.T) {
	code, out, _ := run("/nowhere", "", "calls")
	if want := "app.break\tadmin\tFails.\napp.gone\tadmin\tEnds in the middle.\napp.moved\tadmin\tSends on.\npeople.list\tpeople.read\tLists people.\n"; code != Done || !strings.HasPrefix(out, want) {
		t.Errorf("calls = %d, %q; want it to begin %q", code, out, want)
	}
	code, out, _ = run("/nowhere", "", "calls", "people.make")
	if code != Done || !strings.Contains(out, `"Role"`) || !strings.Contains(out, `"taken": "Somebody has this name."`) || strings.Count(out, `"busy"`) != 1 || strings.Contains(out, `"Other"`) {
		t.Errorf("calls people.make = %d, %s; want its codes and every schema it reaches, no other", code, out)
	}
}

// A call that does not end in time is told, so that the app does not close
// what it uses.
func TestServeWithoutEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "app.sock")
	if len(path) > 100 {
		t.Skip("the path of the test is too long for a socket")
	}
	drain = 50 * time.Millisecond
	defer func() { drain = 5 * time.Second }()
	ctx, stop := context.WithCancel(context.Background())
	began, end, over := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		over <- Serve(ctx, path, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(began); <-end }), slog.New(slog.DiscardHandler))
	}()
	go func() {
		for {
			if code, _, _ := run(path, "", "call", "people.list"); code != NotReached {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	<-began
	stop()
	if err := <-over; err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Errorf("Serve = %v, want that a command still runs", err)
	}
	close(end)
}

func TestStopped(t *testing.T) {
	env := Env{Socket: "/nowhere", Stopped: []Stopped{{Name: "restore", Args: "[<copy>]", About: "Brings back a copy.", Run: func(_ context.Context, args []string, out io.Writer) error {
		switch len(args) {
		case 0:
			fmt.Fprintln(out, "one\ntwo")
			return nil
		case 1:
			return errors.New("no copy is called " + args[0])
		}
		return ErrUse
	}}}}
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"restore"}, Done, "one\ntwo\n"},
		{[]string{"restore", "x"}, Refused, "restore: no copy is called x\n"},
		{[]string{"restore", "x", "y"}, WrongUse, "use: restore [<copy>]\n"},
		{[]string{"other"}, WrongUse, "use: calls | calls <name> | call <name> ['{json}' | -] | run <name> ['{json}' | -] | restore [<copy>]\n"},
	} {
		if code, out, errs := runIn(env, "", tt.args...); code != tt.code || out+errs != tt.want {
			t.Errorf("%q = %d %q, want %d %q", tt.args, code, out+errs, tt.code, tt.want)
		}
	}
	if _, out, _ := runIn(env, "", "calls"); !strings.HasSuffix(out, "restore [<copy>]\tapp stopped\tBrings back a copy.\n") {
		t.Errorf("calls = %q, want it to end with the command", out)
	}
}

// An answer that is not the job started says nothing about it.
func TestRunAnotherAnswer(t *testing.T) {
	const description = `{"paths": {"/api/scan": {"post": {"operationId": "scan.start"}}, "/api/jobs/{id}/wait": {"get": {"operationId": "jobs.wait", "parameters": [{"name": "id", "in": "path", "required": true}]}}}}`
	for _, answer := range []string{`{"job": {"id": "J1", "state": "running"}}`, `{"id": "J2", "state": "done"}`, `{"id": "J1"}`} {
		var out, errs strings.Builder
		code := Run(t.Context(), Env{Out: &out, Err: &errs, Describe: []byte(description), Open: func(context.Context) (http.Handler, func() error, error) {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					fmt.Fprint(w, `{"job": {"id": "J1", "state": "running"}}`)
					return
				}
				fmt.Fprint(w, answer)
			}), func() error { return nil }, nil
		}}, []string{"run", "scan.start"})
		if code != NotSure || !strings.Contains(errs.String(), "something else") {
			t.Errorf("run with the answer %s = %d, %q; want %d and why", answer, code, errs.String(), NotSure)
		}
	}
}

// What is saved with the ETag of the last read says so when it is read, and
// what is sent back like that is taken. Nothing else says it.
func TestSaveWithTag(t *testing.T) {
	const description = `{"paths": {"/api/look": {"get": {"operationId": "look.get"}, "put": {"operationId": "look.save", "parameters": [{"name": "If-Match", "in": "header", "required": true}], "requestBody": {"content": {"application/json": {}}}}},
  "/api/list": {"get": {"operationId": "look.list"}}}}`
	saved := ""
	env := Env{Describe: []byte(description), Open: func(context.Context) (http.Handler, func() error, error) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"7"`)
			saved = r.Header.Get("If-Match")
			fmt.Fprint(w, `{}`)
		}), func() error { return nil }, nil
	}}
	do := func(args ...string) string {
		var errs strings.Builder
		env.Out, env.Err = io.Discard, &errs
		if code := Run(t.Context(), env, args); code != Done {
			t.Fatalf("%v = %d, %s", args, code, errs.String())
		}
		return errs.String()
	}
	const said = `to save it, send along `
	line := do("call", "look.get")
	field, ok := strings.CutPrefix(strings.TrimSpace(line), said)
	if !ok {
		t.Fatalf("look.get says %q, want how to save it", line)
	}
	if do("call", "look.save", `{`+field+`, "dark": true}`); saved != `"7"` {
		t.Errorf("sent as said, the app got If-Match %q, want %q", saved, `"7"`)
	}
	if line := do("call", "look.list"); line != "" {
		t.Errorf("look.list says %q, want nothing: nobody saves that", line)
	}
}
