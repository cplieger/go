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
	good := write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	ca, err := ReadCAFile("CA_FILE", good)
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
		"missing":        {filepath.Join(dir, "none.pem"), fs.ErrNotExist},
		"no path":        {"", fs.ErrNotExist},
		"a folder":       {dir, filesafe.ErrNotFile},
		"too large":      {write("big.pem", make([]byte, maxCAFile+1)), filesafe.ErrTooLarge},
		"no certificate": {write("junk.pem", []byte("SECRET")), ErrNoCertsInPEM},
	} {
		_, err := ReadCAFile("CA_FILE", tt.path)
		if !errors.Is(err, tt.is) || !strings.Contains(err.Error(), "CA_FILE") || !strings.Contains(err.Error(), tt.path) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v; want %v with the setting and the path", name, err, tt.is)
		}
	}
}
