package envx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// canary marks every input in TestNoInputReachesAnyDiagnostic; no fixed
// text holds it. canaryNumber marks the numeric fallbacks.
const (
	canary       = "c4n4ry"
	canaryNumber = 7357735
)

// teeHandler hands each record, without its time, to every handler, so one
// default logger feeds the text and JSON renderers and the recorder, and no
// clock digit in a rendering matches a check that a number is absent.
type teeHandler []slog.Handler

func (teeHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h teeHandler) Handle(ctx context.Context, r slog.Record) error {
	r.Time = time.Time{} // the built-in handlers leave a zero time out
	for _, each := range h {
		if err := each.Handle(ctx, r.Clone()); err != nil {
			return err
		}
	}
	return nil
}

func (h teeHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h teeHandler) WithGroup(string) slog.Handler      { return h }

// assertOneWarn fails unless rec holds exactly one record with message
// event, logged at Warn with key as its key attribute, and the text and the
// JSON rendering each hold that message once.
func assertOneWarn(t *testing.T, rec *recorder, text, jsonLogs, event, key string) {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var found []int
	for i, msg := range rec.msgs {
		if msg == event {
			found = append(found, i)
		}
	}
	if len(found) != 1 {
		t.Fatalf("logged %d %s records, want 1", len(found), event)
	}
	i := found[0]
	if rec.levels[i] != slog.LevelWarn {
		t.Errorf("%s logged at %v, want WARN", event, rec.levels[i])
	}
	if got := rec.attrs[i]["key"]; got != key {
		t.Errorf("%s key = %q, want %q", event, got, key)
	}
	for _, r := range []struct{ name, out, msg string }{
		{"text", text, "msg=" + event},
		{"JSON", jsonLogs, `"msg":"` + event + `"`},
	} {
		if got := strings.Count(r.out, r.msg); got != 1 {
			t.Errorf("the %s logs %q hold %d %s records, want 1", r.name, r.out, got, event)
		}
	}
}

// TestNoInputReachesAnyDiagnostic is the class test for input in error
// text: a canary in every input position (each variable's value, a
// KEY_FILE path, a file's content, an opener's errors, a parser's error and
// declared reason, a callback's panic, a getter's fallback, a KeyOf name)
// never reaches an error, a panic or a log line of any exported call. Each
// case states its outcome, so a branch that stops failing fails the test.
func TestNoInputReachesAnyDiagnostic(t *testing.T) {
	// text and jsonLogs keep each renderer's output apart, so a record one
	// renderer drops fails the test; rendered is both.
	var text, jsonLogs bytes.Buffer
	rendered := func() string { return text.String() + jsonLogs.String() }
	rec := &recorder{}
	installDefaultLogger(t, teeHandler{slog.NewTextHandler(&text, nil), slog.NewJSONHandler(&jsonLogs, nil), rec})
	// The package-level calls read the process environment.
	t.Setenv("C_PKG_BOOL", canary)
	t.Setenv("C_PKG", canary)
	t.Setenv("C_PKG_FILE", "../"+canary)
	t.Setenv("https_proxy", "http://"+canary+"@proxy:3128")

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, canary), 0o700); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"blank": {Data: []byte(" \t\n")},
		"big":   {Data: []byte(strings.Repeat(canary, MaxSecretFileBytes/len(canary)+1))},
		"small": {Data: []byte(canary)},
	}
	pathErr := &fs.PathError{Op: "open", Path: canary, Err: errors.New(canary)}
	env := map[string]string{
		"C_BOOL": canary, "C_INT": "5" + canary, "C_DUR": "5" + canary,
		"C_KEY": canary, "C_KEY_FILE": "big", "C_SMALL_FILE": "small",
		"C_REJ_FILE": "../" + canary, "C_BLANKPATH_FILE": " ", "C_BLANK_FILE": "blank",
		"C_DIR_FILE": filepath.Join(dir, canary), "C_GONE_FILE": filepath.Join(dir, canary, "gone"),
		"C_INVISIBLE": "\u200b", "C_FO": canary,
		"https_proxy": "http://" + canary + "@proxy:3128",
	}
	mem := Source{Lookup: mapLookup(env), Open: (&fakeOpener{files: files}).Open}
	osFiles := Source{Lookup: mapLookup(env)}
	failing := func(o *fakeOpener) Source {
		o.files = fstest.MapFS{"big": files["big"], "small": files["small"]}
		return Source{Lookup: mapLookup(env), Open: o.Open}
	}
	secret := func(s Source, k string, opts ...SecretOption) func() error {
		return func() error { _, err := s.Secret(K(keyName(k)), opts...); return err }
	}
	type outcome int
	const (
		anError outcome = iota + 1
		aPanic
		aWarn
	)
	for name, tc := range map[string]struct {
		call func() error
		want outcome
		// is, reason and errHas are what the error must also be: its class,
		// the operating-system reason it keeps and text it holds (the failed
		// step or the key), so a row that fails earlier than it claims fails
		// the test. event is the message of the one Warn record the call logs,
		// rendered once as text and once as JSON, envx.value.malformed for an
		// aWarn row, and key that record's key attribute. omit lists values
		// read, besides the canary, that neither the error nor the logs may
		// hold.
		is     error
		reason error
		errHas string
		event  string
		key    string
		omit   []string
	}{
		"Bool":                                {call: func() error { mem.Bool(K("C_BOOL"), true); return nil }, want: aWarn, key: "C_BOOL"},
		"Int":                                 {call: func() error { mem.Int(K("C_INT"), canaryNumber); return nil }, want: aWarn, key: "C_INT"},
		"Duration":                            {call: func() error { mem.Duration(K("C_DUR"), canaryNumber); return nil }, want: aWarn, key: "C_DUR"},
		"BoolStrict":                          {call: func() error { _, _, err := mem.BoolStrict(K("C_BOOL")); return err }, want: anError},
		"IntStrict":                           {call: func() error { _, _, err := mem.IntStrict(K("C_INT")); return err }, want: anError},
		"DurationStrict":                      {call: func() error { _, _, err := mem.DurationStrict(K("C_DUR")); return err }, want: anError},
		"Require":                             {call: func() error { _, err := mem.Require(K("C_UNSET")); return err }, want: anError},
		"MissingError":                        {call: func() error { return &MissingError{Key: K("C_UNSET")} }, want: anError},
		"a too large file, KEY set beside it": {call: secret(mem, "C_KEY"), want: anError, is: ErrSecretFileTooLarge, event: "envx.secret.key_ignored", key: "C_KEY", omit: []string{strconv.Itoa(len(files["big"].Data))}},
		"a rejected path":                     {call: secret(mem, "C_REJ"), want: anError, is: ErrSecretFilePathRejected},
		"a blank path":                        {call: secret(mem, "C_BLANKPATH"), want: anError, is: ErrBlankSecretFilePath},
		"a blank file":                        {call: secret(mem, "C_BLANK"), want: anError, is: ErrBlankSecret, errHas: "secret file is blank"},
		"a directory":                         {call: secret(osFiles, "C_DIR"), want: anError, is: ErrSecretFileUnreadable, errHas: "not a regular file"},
		"a missing file":                      {call: secret(osFiles, "C_GONE"), want: anError, is: ErrSecretFileUnreadable, reason: fs.ErrNotExist, errHas: ": open: "},
		"an invisible KEY":                    {call: secret(mem, "C_INVISIBLE"), want: anError, is: ErrBlankSecret, errHas: "C_INVISIBLE: secret is blank"},
		"FileOnly with KEY set":               {call: secret(mem, "C_FO", FileOnly()), want: anError},
		"FileOnly with KEY_FILE unset":        {call: secret(mem, "C_UNSET", FileOnly()), want: anError},
		"an open error":                       {call: secret(failing(&fakeOpener{openErr: func(string) error { return pathErr }}), "C_KEY"), want: anError, is: ErrSecretFileUnreadable, errHas: ": open: "},
		"a stat error":                        {call: secret(failing(&fakeOpener{statErr: func(string) error { return pathErr }}), "C_KEY"), want: anError, is: ErrSecretFileUnreadable, errHas: ": stat: "},
		"a read error": {call: secret(failing(&fakeOpener{read: func(string, []byte) (int, error) {
			return 0, fmt.Errorf("%s: %w", canary, pathErr)
		}}), "C_SMALL"), want: anError, is: ErrSecretFileUnreadable, errHas: ": read: "},
		"a close error":    {call: secret(failing(&fakeOpener{closeErr: pathErr}), "C_SMALL"), want: anError, is: ErrSecretFileUnreadable, errHas: ": close: "},
		"OptionalSecret":   {call: func() error { _, _, err := mem.OptionalSecret(K("C_REJ")); return err }, want: anError},
		"SecretWithSource": {call: func() error { _, _, err := mem.SecretWithSource(K("C_INVISIBLE")); return err }, want: anError},
		"SecretFilePath":   {call: func() error { _, _, err := mem.SecretFilePath(K("C_REJ")); return err }, want: anError},
		"Proxy": {call: func() error {
			_, err := mem.Proxy(func(h, hs, n string) (int, error) {
				return 0, &reasoned{reason: canary, text: canary + h + hs + n}
			})
			return err
		}, want: anError, errHas: proxyReason},
		"KeyOf": {call: func() error { _, err := KeyOf("C_", canary+"-"); return err }, want: anError, is: errKeyOfName},
		"a KeyOf key": {call: func() error {
			k, err := KeyOf("C_", "OF")
			if err != nil {
				return err
			}
			_, err = mem.Require(k)
			return err
		}, want: anError, errHas: "C_OF"},
		"package Bool":   {call: func() error { Bool(K("C_PKG_BOOL"), true); return nil }, want: aWarn, key: "C_PKG_BOOL"},
		"package Secret": {call: func() error { _, err := Secret(K("C_PKG")); return err }, want: anError, is: ErrSecretFilePathRejected, event: "envx.secret.key_ignored", key: "C_PKG"},
		"package Proxy": {call: func() error {
			_, err := Proxy(func(h, hs, n string) (int, error) { return 0, errors.New(canary + h + hs + n) })
			return err
		}, want: anError, errHas: proxyReason},
		"a lying Lookup": {call: func() error {
			Source{Lookup: func(string) (string, bool) { return canary, false }}.String(K("C_LIE"))
			return nil
		}, want: aPanic},
		"a panicking Lookup": {call: func() error {
			Source{Lookup: func(string) (string, bool) { panic(canary) }}.String(K("C_LIE"))
			return nil
		}, want: aPanic},
		"a panicking Proxy build": {call: func() error {
			_, _ = mem.Proxy(func(string, string, string) (int, error) { panic(canary) })
			return nil
		}, want: aPanic},
	} {
		t.Run(name, func(t *testing.T) {
			text.Reset()
			jsonLogs.Reset()
			rec.reset()
			var err error
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				err = tc.call()
			}()
			switch tc.want {
			case anError:
				for _, needle := range append([]string{canary}, tc.omit...) {
					assertErrorOmits(t, err, needle)
				}
			case aPanic:
				if recovered == nil {
					t.Fatal("no panic")
				}
				if msg := fmt.Sprint(recovered); strings.Contains(msg, canary) {
					t.Errorf("panic %q carries the input", msg)
				}
			case aWarn:
				// The rendered text and JSON name no fallback.
				if strings.Contains(rendered(), "fallback") {
					t.Errorf("logs %q carry a fallback attribute", rendered())
				}
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("err = %v, want errors.Is %v", err, tc.is)
			}
			if tc.reason != nil && !errors.Is(err, tc.reason) {
				t.Errorf("err = %v, want errors.Is %v", err, tc.reason)
			}
			if tc.errHas != "" && (err == nil || !strings.Contains(err.Error(), tc.errHas)) {
				t.Errorf("err = %v, want text holding %q", err, tc.errHas)
			}
			event := tc.event
			if tc.want == aWarn {
				event = "envx.value.malformed"
			}
			if event != "" {
				assertOneWarn(t, rec, text.String(), jsonLogs.String(), event, tc.key)
			}
			if recovered != nil && tc.want != aPanic {
				t.Fatalf("panicked: %v", recovered)
			}
			for _, needle := range append([]string{canary, fmt.Sprint(canaryNumber), time.Duration(canaryNumber).String()}, tc.omit...) {
				if strings.Contains(rendered(), needle) {
					t.Errorf("logs %q carry %q", rendered(), needle)
				}
			}
		})
	}
}
