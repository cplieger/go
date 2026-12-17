package proxyrule_test

import (
	"net/url"
	"testing"

	"github.com/cplieger/go/proxyrule"
)

// net/http dials a hand-built "HTTPS" proxy without TLS, so CheckURL refuses
// a scheme in any case but lowercase, and leaves every URL as it came.
func TestCheckURL_refuses_a_scheme_not_in_lowercase(t *testing.T) {
	cases := []struct {
		scheme string
		want   proxyrule.Reason
	}{
		{"HTTPS", proxyrule.UnsupportedScheme},
		{"Https", proxyrule.UnsupportedScheme},
		{"HTTP", proxyrule.UnsupportedScheme},
		{"SOCKS5", proxyrule.UnsupportedScheme},
		{"Socks5h", proxyrule.UnsupportedScheme},
		{"https", accept},
		{"socks5h", accept},
	}
	for _, tc := range cases {
		t.Run(tc.scheme, func(t *testing.T) {
			u := &url.URL{Scheme: tc.scheme, Host: "proxy:3128", User: url.UserPassword("u", "p"), Path: "/"}
			before := *u
			err := proxyrule.CheckURL(u)
			if tc.want == accept && err != nil || tc.want != accept && reasonOf(t, err) != tc.want {
				t.Errorf("CheckURL = %v, want reason %v", err, tc.want)
			}
			if *u != before {
				t.Errorf("CheckURL changed the URL to %#v, want %#v", *u, before)
			}
		})
	}
}
