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

// teeHandler hands each record to every handler, so one capture renders the
// logs as both text and JSON.
type teeHandler []slog.Handler

func (h teeHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h teeHandler) Handle(ctx context.Context, r slog.Record) error {
	for _, each := range h {
		if err := each.Handle(ctx, r.Clone()); err != nil {
			return err
		}
	}
	return nil
}

func (h teeHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h teeHandler) WithGroup(string) slog.Handler      { return h }

// TestNoInputReachesAnyDiagnostic is the class test for input in error
// text: a canary in every input position (each variable's value, a
// KEY_FILE path, a file's content, an opener's errors, a parser's error and
// declared reason, a callback's panic, a getter's fallback, a KeyOf name)
// never reaches an error, a panic or a log line of any exported call. Each
// case states its outcome, so a branch that stops failing fails the test.
func TestNoInputReachesAnyDiagnostic(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(teeHandler{slog.NewTextHandler(&logs, nil), slog.NewJSONHandler(&logs, nil)}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, canary), 0o700); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"blank": {Data: []byte(" \t\n")},
		"big":   {Data: []byte(strings.Repeat(canary, MaxSecretFileBytes/len(canary)+1))},
	}
	pathErr := &fs.PathError{Op: "open", Path: canary, Err: errors.New(canary)}
	env := map[string]string{
		"C_BOOL": canary, "C_INT": "5" + canary, "C_DUR": "5" + canary,
		"C_KEY": canary, "C_KEY_FILE": "big",
		"C_REJ_FILE": "../" + canary, "C_BLANKPATH_FILE": " ", "C_BLANK_FILE": "blank",
		"C_DIR_FILE": filepath.Join(dir, canary), "C_GONE_FILE": filepath.Join(dir, canary, "gone"),
		"C_INVISIBLE": "\u200b", "C_FO": canary,
		"https_proxy": "http://" + canary + "@proxy:3128",
	}
	mem := Source{Lookup: mapLookup(env), Open: (&fakeOpener{files: files}).Open}
	osFiles := Source{Lookup: mapLookup(env)}
	failing := func(o *fakeOpener) Source {
		o.files = fstest.MapFS{"big": files["big"]}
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
	}{
		"Bool":                                {func() error { mem.Bool(K("C_BOOL"), true); return nil }, aWarn},
		"Int":                                 {func() error { mem.Int(K("C_INT"), canaryNumber); return nil }, aWarn},
		"Duration":                            {func() error { mem.Duration(K("C_DUR"), canaryNumber); return nil }, aWarn},
		"BoolStrict":                          {func() error { _, _, err := mem.BoolStrict(K("C_BOOL")); return err }, anError},
		"IntStrict":                           {func() error { _, _, err := mem.IntStrict(K("C_INT")); return err }, anError},
		"DurationStrict":                      {func() error { _, _, err := mem.DurationStrict(K("C_DUR")); return err }, anError},
		"Require":                             {func() error { _, err := mem.Require(K("C_UNSET")); return err }, anError},
		"MissingError":                        {func() error { return &MissingError{Key: K("C_UNSET")} }, anError},
		"a too large file, KEY set beside it": {secret(mem, "C_KEY"), anError},
		"a rejected path":                     {secret(mem, "C_REJ"), anError},
		"a blank path":                        {secret(mem, "C_BLANKPATH"), anError},
		"a blank file":                        {secret(mem, "C_BLANK"), anError},
		"a directory":                         {secret(osFiles, "C_DIR"), anError},
		"a missing file":                      {secret(osFiles, "C_GONE"), anError},
		"an invisible KEY":                    {secret(mem, "C_INVISIBLE"), anError},
		"FileOnly with KEY set":               {secret(mem, "C_FO", FileOnly()), anError},
		"FileOnly with KEY_FILE unset":        {secret(mem, "C_UNSET", FileOnly()), anError},
		"an open error":                       {secret(failing(&fakeOpener{openErr: func(string) error { return pathErr }}), "C_KEY"), anError},
		"a stat error":                        {secret(failing(&fakeOpener{statErr: func(string) error { return pathErr }}), "C_KEY"), anError},
		"a read error": {secret(failing(&fakeOpener{read: func(string, []byte) (int, error) {
			return 0, fmt.Errorf("%s: %w", canary, pathErr)
		}}), "C_KEY"), anError},
		"a close error":    {secret(failing(&fakeOpener{closeErr: pathErr}), "C_KEY"), anError},
		"OptionalSecret":   {func() error { _, _, err := mem.OptionalSecret(K("C_REJ")); return err }, anError},
		"SecretWithSource": {func() error { _, _, err := mem.SecretWithSource(K("C_INVISIBLE")); return err }, anError},
		"SecretFilePath":   {func() error { _, _, err := mem.SecretFilePath(K("C_REJ")); return err }, anError},
		"Proxy": {func() error {
			_, err := mem.Proxy(func(h, hs, n string) (int, error) {
				return 0, &reasoned{reason: canary, text: canary + h + hs + n}
			})
			return err
		}, anError},
		"KeyOf": {func() error { _, err := KeyOf("C_", canary+"-"); return err }, anError},
		"a lying Lookup": {func() error {
			Source{Lookup: func(string) (string, bool) { return canary, false }}.String(K("C_LIE"))
			return nil
		}, aPanic},
		"a panicking Lookup": {func() error {
			Source{Lookup: func(string) (string, bool) { panic(canary) }}.String(K("C_LIE"))
			return nil
		}, aPanic},
		"a panicking Proxy build": {func() error {
			_, _ = mem.Proxy(func(string, string, string) (int, error) { panic(canary) })
			return nil
		}, aPanic},
	} {
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			var err error
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				err = tc.call()
			}()
			switch tc.want {
			case anError:
				assertErrorOmits(t, err, canary)
			case aPanic:
				if recovered == nil {
					t.Fatal("no panic")
				}
				if msg := fmt.Sprint(recovered); strings.Contains(msg, canary) {
					t.Errorf("panic %q carries the input", msg)
				}
			case aWarn:
				if logs.Len() == 0 {
					t.Fatal("no Warn")
				}
			}
			if recovered != nil && tc.want != aPanic {
				t.Fatalf("panicked: %v", recovered)
			}
			for _, needle := range []string{canary, fmt.Sprint(canaryNumber), time.Duration(canaryNumber).String()} {
				if strings.Contains(logs.String(), needle) {
					t.Errorf("logs %q carry %q", logs.String(), needle)
				}
			}
		})
	}
}
