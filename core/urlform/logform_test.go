package urlform_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

const withheld = "[url withheld]"

func TestAnAddressInALogLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, origin, url string }{
		{"https://nas.example/api/v3/series?apikey=secret#secret", "https://nas.example", "https://nas.example/api/v3/series"},
		{"https://bob:secret@nas.example/x", "https://nas.example", "https://nas.example/x"},
		{"https://secret@nas.example/x", "https://nas.example", "https://nas.example/x"},
		{"http://nas.example:8989", "http://nas.example:8989", "http://nas.example:8989"},
		{"https://Nas.example:443/A", "https://Nas.example", "https://Nas.example/A"},
		{"http://nas.example:443/", "http://nas.example:443", "http://nas.example:443/"},
		{"http://[2001:db8::1]:8080/x", "http://[2001:db8::1]:8080", "http://[2001:db8::1]:8080/x"},
		{"http://[fe80::1%25eth0]/x", "http://[fe80::1%25eth0]", "http://[fe80::1%25eth0]/x"},
		{"socks5://bob:secret@proxy.example:1080", "socks5://proxy.example:1080", "socks5://proxy.example:1080"},
		{"https://b\u00fccher.example/\u3042 b", "https://b%C3%BCcher.example", "https://b%C3%BCcher.example/%E3%81%82%20b"},
		{"https://nas.example/a%2Fb", "https://nas.example", "https://nas.example/a%2Fb"},

		// An '@' that is a path's own.
		{"https://proxy.golang.example/github.com/a/b/@v/list", "https://proxy.golang.example", "https://proxy.golang.example/github.com/a/b/@v/list"},
		{"http://athens:3000/github.com/a/b/@v/list", "http://athens:3000", "http://athens:3000/github.com/a/b/@v/list"},
		{"https://bob:secret@athens.example/a/@latest", "https://athens.example", "https://athens.example/a/@latest"},
		{"https://registry.example/@scope/name", "https://registry.example", "https://registry.example/@scope/name"},
		{"https://cdn.example/npm/name@1.2.3/index.js", "https://cdn.example", "https://cdn.example/npm/name@1.2.3/index.js"},
		{"https://nas.example/x?mail=a@b.example", "https://nas.example", "https://nas.example/x"},

		// An '@' that can be the end of a password.
		{"https://bob:p/secret@nas.example/x.git", withheld, withheld},
		{"https://bob:12/secret@nas.example/x.git", withheld, withheld},
		{"https://bob:12/@nas.example/x", withheld, withheld},
		{"https://bob:/secret@nas.example/x", withheld, withheld},
		{"https://bob:12/a/secret@nas.example/x", withheld, withheld},
		{"https://user:12#secret@nas.example/p", withheld, withheld},
		{"https://user:12?secret@nas.example/p", withheld, withheld},
		{"https://user:12#a/secret@nas.example/p", withheld, withheld},
		{"https://user:12/a?secret@nas.example/p", withheld, withheld},
		{`https://user:12\secret@nas.example/p`, withheld, withheld},
		{"https://bob:se@cret/secret/x@nas.example/", withheld, withheld},
		{"https://secret#secret@nas.example/", withheld, withheld},
		{"https://secret/secret@nas.example/", withheld, withheld},
		{"redis://:12#secret@nas.example/0", withheld, withheld},
		{"https://dept/team/bob:secret@nas.example/", withheld, withheld},
		{"https://secret@a/secret/secret@nas.example/", withheld, withheld},

		{`https://CORP\bob:pa/secret@nas.example/x`, withheld, withheld},
		{`https://CORP\bob:pa?secret@nas.example/x`, withheld, withheld},
		{"https://bob:se@cret/secret/@nas.example/", withheld, withheld},
		{"https://bob:12/a/@nas.example:8080/", withheld, withheld},
		{"https://bob:12/a/@[::1]/", withheld, withheld},

		// A token with slashes in it, whose first part reads as a host.
		{"https://secret/a/b@nas.example/x", withheld, withheld},
		{"https://sec/ret/more@nas.example/a.tgz", withheld, withheld},
		{"https://secret/@nas.example/x", withheld, withheld},
		{"https://secret/a/@nas.example/x", withheld, withheld},
		{"https://secret/a?b@nas.example/x", withheld, withheld},
		{"http://nas/@scope/name", withheld, withheld}, // reads the same
		{"http://nas/x", "http://nas", "http://nas/x"},
		{"http://[2001:db8::1]/a/b@c", "http://[2001:db8::1]", "http://[2001:db8::1]/a/b@c"},

		// More than one host, as a database driver takes them.
		{"mongodb://bob:secret@a:27017,b:27017/db", "mongodb://a:27017,b:27017", "mongodb://a:27017,b:27017/db"},
		{"https://nas.example:/x", "https://nas.example", "https://nas.example/x"},

		// A key behind the host, where the "/?" was forgotten.
		{"https://plex.example&X-Plex-Token=secret", withheld, withheld},
		{"https://plex.example;secret", withheld, withheld},
		{"https://plex.example,secret/x", withheld, withheld},
		{"https://plex.example=secret", withheld, withheld},
		{"https://plex.example$secret", withheld, withheld},
		{"https://plex.example~secret", withheld, withheld},
		{`https://plex.example"secret`, withheld, withheld},
		{"http://192.0.2.5&X-Plex-Token=secret", withheld, withheld},
		{"http://192.0.2.5:32400&X-Plex-Token=secret", withheld, withheld},
		{"wss://plex.example&token=secret", withheld, withheld},
		{"redis://plex.example&token=secret", withheld, withheld},
		{"http://[fe80::1%25eth0&token=secret]", withheld, withheld},
		{"https://plex.example\uff06token\uff1dsecret", withheld, withheld},
		{"https://plex.example:123456", withheld, withheld},
		{"https://plex.example:123456789012345678901234567890", withheld, withheld},
		{"https://plex.example]secret", withheld, withheld},
		{"https://[2001:db8::1]:123456", withheld, withheld},
		{"postgres://bob:secret:db.example:5432/x", withheld, withheld},
		{"wss://plex.example:secret:443", withheld, withheld},
		{"mongodb://a:27017,b:secret:27017/db", withheld, withheld},
		{"mongodb://a:secret,b:27017/db", withheld, withheld},
		{"https://plex.example\nsecret", withheld, withheld},
		{"https://plex.example\tsecret", withheld, withheld},
		{" https://plex.example/x\r\n", "https://plex.example", "https://plex.example/x"},
		{"https://paral\u00b7lel.example", "https://paral%C2%B7lel.example", "https://paral%C2%B7lel.example"},
		{"mongodb://[2001:db8::1]:27017/db", "mongodb://[2001:db8::1]:27017", "mongodb://[2001:db8::1]:27017/db"},
		{"https://plex.example:65535/x", "https://plex.example:65535", "https://plex.example:65535/x"},
		{"https://\u0939\u093f\u0928\u094d\u0926\u0940.example", "https://%E0%A4%B9%E0%A4%BF%E0%A4%A8%E0%A5%8D%E0%A4%A6%E0%A5%80.example", "https://%E0%A4%B9%E0%A4%BF%E0%A4%A8%E0%A5%8D%E0%A4%A6%E0%A5%80.example"},
		{"http://plex_server:32400/x", "http://plex_server:32400", "http://plex_server:32400/x"},

		// No scheme and host.
		{"bob:secret@nas.example/x", withheld, withheld},
		{"nas.example/x", withheld, withheld},
		{"/x", withheld, withheld},
		{"//nas.example/x", withheld, withheld},
		{"https:nas.example/x", withheld, withheld},
		{"mailto:secret@nas.example", withheld, withheld},
		{"http://[::1", withheld, withheld},
		{"https://nas.example/%zz", withheld, withheld},
		{"", "", ""},
		{" \n", "", ""},

		{"git@github.com:owner/repo.git", withheld, "git@github.com:owner/repo.git"},
		{" git@192.0.2.1:repo.git\n", withheld, "git@192.0.2.1:repo.git"},
		{"secret@nas.example:owner/repo.git", withheld, withheld},
		{"git@github.com:secret@nas.example:owner/repo.git", withheld, withheld},
		{"git@github.com:owner/repo.git?token=secret", withheld, withheld},
		{"git@github.com:owner/repo.git\nlevel=error", withheld, withheld},
		{"git@github.com:", withheld, withheld},
		{"git@git hub:x", withheld, withheld},
	} {
		if got := urlform.LogOrigin(c.in); got != c.origin {
			t.Errorf("LogOrigin(%q) = %q, want %q", c.in, got, c.origin)
		}
		if got := urlform.LogURL(c.in); got != c.url {
			t.Errorf("LogURL(%q) = %q, want %q", c.in, got, c.url)
		}
	}
}

func TestHasHiddenUserInfo(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"https://bob:p/w@nas.example/x.git": true, // does not parse
		"bob:pass@nas.example":              true,
		"mailto:bob@nas.example":            true,
		"bob/x@nas.example/":                true,
		"//bob:12/x@nas.example/":           true,
		"https:/bob:12/x@nas.example/":      true,
		"https://bob:pass@nas.example/":     false, // nothing is hidden
		"bob@nas.example/":                  false,
		"/a@b":                              false,
		"file:///home/a@b":                  false,
		"bob:/pass@nas.example":             true,
		"https://[::1]/a/b@c":               false, // these colons are no port
		"https://nas.example/":              false,
		"":                                  false,
	} {
		if got := urlform.Classify(in).HasHiddenUserInfo; got != want {
			t.Errorf("Classify(%q).HasHiddenUserInfo = %v, want %v", in, got, want)
		}
	}
}

// FuzzLogURL writes a password into an address as it is, unescaped. A log line
// then shows the server alone, or nothing.
func FuzzLogURL(f *testing.F) {
	for _, s := range []string{"secret", "12/x", "12#x/y", "1?2/3", "a@b/c", `1\2`, "12/a/b", "\t1/2", "p/w", "#", "/", "@", "12/@", "%41", "[1]/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, secret string) {
		read := strings.NewReplacer("\t", "", "\n", "", "\r", "", `\`, "/").Replace(secret) // as a browser does
		slashes, opens := strings.Count(read, "/"), strings.HasSuffix(read, "/")            // then the '@' starts a path segment
		for _, c := range []struct {
			login string
			ok    bool // the page says which token reads like a path
		}{
			{"bob:" + secret, true},
			{"bob:se@" + secret, true},
			{`CORP\bob:` + secret, true},
			{secret, slashes == 0 || slashes == 1 && !opens && !strings.ContainsAny(secret, "?#")},
		} {
			if !c.ok {
				continue
			}
			raw := "https://" + c.login + "@nas.example/path"
			if got := urlform.LogOrigin(raw); got != withheld && got != "https://nas.example" {
				t.Fatalf("LogOrigin(%q) = %q", raw, got)
			}
			if got := urlform.LogURL(raw); got != withheld && got != "https://nas.example/path" {
				t.Fatalf("LogURL(%q) = %q", raw, got)
			}
		}
		// A sign that no name has keeps what stands behind it out of the line. With an '@'
		// all of it is a user name.
		for _, sign := range []string{"&", ";", ",", "=", "+", "$", "!", "'", "(", ")", "*", "~"} {
			if got := urlform.LogOrigin("https://nas.example" + sign + secret); got != withheld && !strings.Contains(secret, "@") {
				t.Fatalf("LogOrigin of a host with %q and %q behind it = %q", sign, secret, got)
			}
		}
		for _, got := range []string{urlform.LogOrigin(secret), urlform.LogURL(secret)} {
			if strings.ContainsFunc(got, func(r rune) bool { return r < ' ' || r >= 0x7f }) || strings.ContainsAny(got, "?#") {
				t.Fatalf("a line for %q shows %q", secret, got)
			}
		}
	})
}
