package httpclient

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/outbound/httpclient/certtest"
)

const caSetting = "EXAMPLE_CA_FILE"

// secretDir returns a temp directory whose name stands in for a deployment
// secret a misconfigured path can carry.
func secretDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tok-s3cr3t-value")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// assertPathFree fails when any rendering of err, or anything errors.As can
// reach, holds the path or a fragment of it.
func assertPathFree(t *testing.T, err error, path string, content []byte) {
	t.Helper()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		text := fmt.Sprintf(verb, err)
		for _, leak := range []string{path, filepath.Base(path), "tok-s3cr3t-value"} {
			if leak != "" && leak != "." && strings.Contains(text, leak) {
				t.Errorf("%s of the error = %q, holds %q", verb, text, leak)
			}
		}
		if len(content) > 0 && strings.Contains(text, string(content)) {
			t.Errorf("%s of the error = %q, holds the file content", verb, text)
		}
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reaches an *fs.PathError in %v", err)
	}
	if _, ok := filesafe.FailedName(err); ok {
		t.Errorf("filesafe.FailedName reads a name from %v", err)
	}
}

func TestReadCAFile_errors_name_the_setting_and_never_the_path(t *testing.T) {
	dir := secretDir(t)
	junk := []byte("SECRET-CONTENT-not-a-certificate")
	notPEM := filepath.Join(dir, "junk.pem")
	writeFile(t, notPEM, junk)
	tooBig := filepath.Join(dir, "big.pem")
	writeFile(t, tooBig, make([]byte, caFileMaxBytes+1))
	missing := filepath.Join(dir, "absent.pem")
	underFile := filepath.Join(notPEM, "ca.pem")

	cases := []struct {
		name    string
		path    string
		content []byte
		want    string
		is      error
	}{
		{name: "missing file", path: missing, want: caSetting + ": cannot read the CA file: " + errnoText(t, missing), is: fs.ErrNotExist},
		{name: "unreadable path", path: underFile, want: caSetting + ": cannot read the CA file: " + errnoText(t, underFile)},
		{name: "oversized file", path: tooBig, want: caSetting + ": the CA file is larger than 1 MiB"},
		{name: "directory", path: dir, want: caSetting + ": the CA file is not a regular file"},
		{name: "relative path", path: "tok-s3cr3t-value/ca.pem", want: caSetting + ": the CA file path is not a valid absolute path"},
		{name: "empty path", path: "", want: caSetting + ": the CA file path is not a valid absolute path"},
		{name: "NUL in path", path: dir + "/ca\x00.pem", want: caSetting + ": the CA file path is not a valid absolute path"},
		{name: "no certificate", path: notPEM, content: junk, want: caSetting + ": the CA file holds no PEM certificate", is: ErrNoCertsInPEM},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pemBytes, err := ReadCAFile(caSetting, tc.path)
			if err == nil {
				t.Fatalf("ReadCAFile = %d bytes, nil error; want an error", len(pemBytes))
			}
			if pemBytes != nil {
				t.Errorf("ReadCAFile returned %d bytes beside its error", len(pemBytes))
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want %q", err, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("errors.Is(%v, %v) = false", err, tc.is)
			}
			assertPathFree(t, err, tc.path, tc.content)
		})
	}
}

// errnoText is the operating system's text for the errno opening path
// fails with, read from a real failure so the test holds on every platform.
func errnoText(t *testing.T, path string) string {
	t.Helper()
	_, err := os.Open(path)
	pe, ok := errors.AsType[*fs.PathError](err)
	if !ok {
		t.Fatalf("os.Open(%q) = %v, want a path error", path, err)
	}
	return pe.Err.Error()
}

func TestReadCAFile_cap(t *testing.T) {
	ca := certtest.SelfSignedCA(t)
	padded := func(size int) []byte {
		return append(bytes.Clone(ca), bytes.Repeat([]byte("\n"), size-len(ca))...)
	}
	dir := secretDir(t)

	t.Run("a file of exactly the cap is read", func(t *testing.T) {
		path := filepath.Join(dir, "at-cap.pem")
		writeFile(t, path, padded(caFileMaxBytes))
		got, err := ReadCAFile(caSetting, path)
		if err != nil {
			t.Fatalf("ReadCAFile: %v", err)
		}
		if len(got) != caFileMaxBytes {
			t.Errorf("read %d bytes, want %d", len(got), caFileMaxBytes)
		}
	})

	t.Run("one byte over the cap is refused", func(t *testing.T) {
		path := filepath.Join(dir, "over-cap.pem")
		writeFile(t, path, padded(caFileMaxBytes+1))
		got, err := ReadCAFile(caSetting, path)
		if want := caSetting + ": the CA file is larger than 1 MiB"; err == nil || err.Error() != want {
			t.Errorf("ReadCAFile = (%d bytes, %v), want error %q", len(got), err, want)
		}
	})
}

func TestReadCAFile_valid_file_yields_a_working_transport(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	serverCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	path := filepath.Join(secretDir(t), "ca.pem")
	writeFile(t, path, serverCA)

	pemBytes, err := ReadCAFile(caSetting, path)
	if err != nil {
		t.Fatalf("ReadCAFile: %v", err)
	}
	if !bytes.Equal(pemBytes, serverCA) {
		t.Errorf("ReadCAFile returned %q, want the file's bytes", pemBytes)
	}
	tr, err := CATransport(pemBytes)
	if err != nil {
		t.Fatalf("CATransport: %v", err)
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get(srv.URL)
	if err != nil {
		t.Fatalf("request through the CA file's transport: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want 204", resp.StatusCode)
	}
}

func TestCAFileReason_unclassified_failure(t *testing.T) {
	reason, cause := caFileReason(errors.New("filesafe: /run/secrets/tok/ca.pem: odd"))
	if reason != "cannot read the CA file" || cause != nil {
		t.Errorf("caFileReason = (%q, %v), want the fixed reason and no cause", reason, cause)
	}
}
