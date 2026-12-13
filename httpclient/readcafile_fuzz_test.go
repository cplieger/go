package httpclient

import (
	"bytes"
	"path/filepath"
	"testing"
)

func FuzzReadCAFile_fixed_text_or_content(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("garbage"))
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nnotbase64\n-----END CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, content []byte) {
		path := filepath.Join(secretDir(t), "ca.pem")
		writeFile(t, path, content)
		got, err := ReadCAFile(caSetting, path)
		_, poolErr := caCertPool(content)
		switch {
		case len(content) > caFileMaxBytes:
			if err == nil || err.Error() != caSetting+": the CA file is larger than 1 MiB" {
				t.Fatalf("oversized content: err = %v", err)
			}
		case poolErr != nil:
			if err == nil || err.Error() != caSetting+": the CA file holds no PEM certificate" {
				t.Fatalf("content with no certificate: err = %v", err)
			}
		default:
			if err != nil || !bytes.Equal(got, content) {
				t.Fatalf("ReadCAFile = (%q, %v), want the content and nil", got, err)
			}
		}
		if err != nil {
			assertPathFree(t, err, path, nil)
		}
	})
}
