package proxyrule_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/proxyrule"
)

// FuzzParseURL pins both outcomes for any value: a refusal is one of the
// fixed texts and returns no URL, and an accepted value comes back as
// url.Parse reads it. A value with "://" that url.Parse reads gets the answer
// CheckURL gives the parsed URL.
func FuzzParseURL(f *testing.F) {
	for _, seed := range []string{
		"", "http://u:p@proxy.example:3128", "https://proxy.example/", "proxy.example:3128",
		"socks5://proxy.example", "http://:3128", "http://proxy.example:0", "http://proxy.example/p",
		"http://proxy.example?q", "http://proxy.example#", "http://[::1]:3128", "HTTP://Proxy.Example",
		"socks5h://u:p@proxy.example:1080", "socks4://proxy.example", "http://-proxy.example",
		"http://proxy.2130706433", "http://[fe80::1%25eth0]:3128", "http://us%3Aer:p@proxy.example",
		"socks5://:p@proxy.example", "http://u%01:p@proxy.example",
	} {
		f.Add(seed)
	}
	fixed := map[string]bool{}
	for r := proxyrule.NoScheme; !strings.HasPrefix(r.String(), "Reason("); r++ {
		fixed[(&proxyrule.Error{Reason: r}).Error()] = true
	}
	f.Fuzz(func(t *testing.T, value string) {
		u, err := proxyrule.ParseURL(value)
		parsed, perr := url.Parse(value)
		if strings.Contains(value, "://") && perr == nil {
			if want := proxyrule.CheckURL(parsed); errText(err) != errText(want) {
				t.Fatalf("ParseURL(%q) = %v, CheckURL of its parse = %v", value, err, want)
			}
		}
		if err != nil {
			if u != nil || !fixed[err.Error()] {
				t.Fatalf("ParseURL(%q) = (%v, %q), want no URL and a fixed text", value, u, err.Error())
			}
			return
		}
		if perr != nil || u.String() != parsed.String() {
			t.Fatalf("ParseURL(%q) accepted %v, url.Parse reads (%v, %v)", value, u, parsed, perr)
		}
	})
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
