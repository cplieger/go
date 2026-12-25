package httpclient

import (
	"encoding/pem"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

func TestReadCAFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if err := os.Symlink("ca.pem", filepath.Join(dir, "link.pem")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop.pem", filepath.Join(dir, "loop.pem")); err != nil {
		t.Fatal(err)
	}
	ca, err := ReadCAFile("CA_FILE", filepath.Join(dir, "link.pem"))
	if err != nil {
		t.Fatal(err)
	}
	tr, err := CATransport(ca)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: tr}).Get(srv.URL)
	if err != nil {
		t.Fatalf("a request that trusts the file: %v", err)
	}
	resp.Body.Close()
	for name, tt := range map[string]struct {
		path string
		is   error
	}{
		"missing":          {filepath.Join(dir, "none.pem"), fs.ErrNotExist},
		"no path":          {"", nil},
		"a key":            {"ghp_16C7e42F292c69", nil},
		"a link to itself": {filepath.Join(dir, "loop.pem"), nil},
		"a folder":         {dir, filesafe.ErrNotFile},
		"too large":        {write("big.pem", make([]byte, maxCAFile+1)), filesafe.ErrTooLarge},
		"no certificate":   {write("junk.pem", []byte("SECRET")), ErrNoCertsInPEM},
	} {
		_, err := ReadCAFile("CA_FILE", tt.path)
		if name == "a link to itself" && errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want what is wrong", name, err)
		}
		if err == nil || tt.is != nil && !errors.Is(err, tt.is) || !strings.Contains(err.Error(), "CA_FILE") {
			t.Errorf("%s: %v; want %v with the setting", name, err, tt.is)
		} else if tt.path != "" && strings.Contains(err.Error(), tt.path) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v shows what stands in the setting or the file", name, err)
		}
	}
}
