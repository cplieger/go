package httpclient_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cplieger/go/httpclient/v2"
)

// FuzzRedactSecretString_no_standard_spelling_stays checks that a secret is
// taken out of a text that Go's own JSON or URL encoder wrote it into. A byte
// that is no UTF-8 is left out: a JSON writer replaces it, which is a transform
// the caller redacts on both sides of. So is a secret over 256 bytes, since a run
// of backslashes costs the cube of its length.
func FuzzRedactSecretString_no_standard_spelling_stays(f *testing.F) {
	for _, secret := range []string{"abc123", `p"a\s<s`, "a/b+c=", "a b&c", "k\U0001F600!", "\\k\\", "-----\nMII/a\n", "%2F"} {
		f.Add(secret)
	}
	f.Fuzz(func(t *testing.T, secret string) {
		if secret == "" || len(secret) > 256 || strings.Contains(secret, "|") || !utf8.ValidString(secret) {
			return
		}
		inJSON, err := json.Marshal(secret)
		if err != nil {
			t.Fatal(err)
		}
		for encoder, text := range map[string]string{
			"none":            secret,
			"json.Marshal":    string(inJSON[1 : len(inJSON)-1]),
			"url.QueryEscape": url.QueryEscape(secret),
			"url.PathEscape":  url.PathEscape(secret),
		} {
			if got := httpclient.RedactSecretString("|"+text+"|", httpclient.Secret(secret)); got != "|REDACTED|" {
				t.Errorf("RedactSecretString over %s of %q = %q, want |REDACTED|", encoder, secret, got)
			}
		}
	})
}
