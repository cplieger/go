package proxyrule_test

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/outbound/internal/proxyrule"
)

// accept is the zero Reason: ParseURL returns the URL and no error.
const accept proxyrule.Reason = 0

func TestParseURL(t *testing.T) {
	long := strings.Repeat("u", 255)
	host253 := strings.Repeat("a.", 126) + "a"
	cases := []struct {
		raw  string
		want proxyrule.Reason
	}{
		{"http://proxy:3128", accept},
		{"https://proxy:3128", accept},
		{"socks5://proxy:1080", accept},
		{"socks5h://proxy:1080", accept},
		{"HTTP://proxy:3128", accept},
		{"HTTPS://proxy:3128", accept},
		{"HtTpS://proxy:3128", accept},
		{"SOCKS5H://proxy:1080", accept},
		{"http://proxy", accept},
		{"ftp://proxy:21", proxyrule.UnsupportedScheme},
		{"socks4://proxy:1080", proxyrule.UnsupportedScheme},
		{"://proxy:3128", proxyrule.Unparsable},
		{"", proxyrule.NoScheme},
		{"proxy:3128", proxyrule.NoScheme},
		{"user:pass@proxy:3128", proxyrule.NoScheme},
		{"http:proxy:3128", proxyrule.NoScheme},
		{"http:/proxy:3128", proxyrule.NoScheme},
		{"http://:3128", proxyrule.NoHost},
		{"http://", proxyrule.NoHost},
		{"http://10.0.0.1:3128", accept},
		{"http://[::1]:3128", accept},
		{"http://[::1]", accept},
		{"http://[::1]:", accept},
		{"http://[FE80::1]:3128", accept},
		{"http://[::ffff:127.0.0.1]:3128", accept},
		{"http://[fe80::1%25eth0]:3128", accept},
		{"socks5://[fe80::1%25eth0]:1080", accept},
		{"http://[fe80::1%25%5D]:3128", proxyrule.BadHost},
		{"http://[fe80::1%25%5B]:3128", proxyrule.BadHost},
		{"http://[::1]:0", proxyrule.BadPort},
		{"http://[fe80::1%25]:3128", proxyrule.Unparsable},
		{"http://::1:3128", proxyrule.Unparsable},
		{"socks5://2001:db8::12:1080", proxyrule.BadHost},
		{"socks5h://2001:db8::12:1080", proxyrule.BadHost},
		{"socks5://fe80::1%25eth0:1080", proxyrule.BadHost},
		{"socks5h://fe80::1%25eth0:1080", proxyrule.BadHost},
		{"http://proxy.example.:3128", accept},
		{"http://my_proxy:3128", accept},
		{"http://proxy.ex_ample:3128", accept},
		{"http://1proxy.example:3128", accept},
		{"http://xn--bcher-kva.example:3128", accept},
		{"http://PROXY.Example:3128", accept},
		{"http://" + strings.Repeat("a", 63) + ":3128", accept},
		{"http://" + strings.Repeat("a", 64) + ":3128", proxyrule.BadHost},
		{"http://" + host253 + ":3128", accept},
		{"http://" + host253 + ".:3128", accept},
		{"http://" + host253 + "b:3128", proxyrule.BadHost},
		{"http://-proxy:3128", proxyrule.BadHost},
		{"http://proxy-:3128", proxyrule.BadHost},
		{"http://proxy.-ex:3128", proxyrule.BadHost},
		{"http://a..b:3128", proxyrule.BadHost},
		{"http://.proxy:3128", proxyrule.BadHost},
		{"http://proxy..:3128", proxyrule.BadHost},
		{"http://*.example:3128", proxyrule.BadHost},
		{"http://b%C3%BCcher.example:3128", proxyrule.BadHost},
		{"http://b\u00fccher.example:3128", proxyrule.BadHost},
		{"http://xn--:3128", proxyrule.BadHost},
		{"http://pro%78y:3128", proxyrule.Unparsable},
		{"http://proxy.123:3128", proxyrule.BadHost},
		{"http://123:3128", proxyrule.BadHost},
		{"http://1.2.3:3128", proxyrule.BadHost},
		{"http://127.1:3128", proxyrule.BadHost},
		{"http://2130706433:3128", proxyrule.BadHost},
		{"http://010.0.0.1:3128", proxyrule.BadHost},
		{"http://0x7f.1:3128", proxyrule.BadHost},
		{"http://proxy.0x:3128", proxyrule.BadHost},
		{"http://proxy.0X7F:3128", proxyrule.BadHost},
		{"http://proxy.0x1g:3128", accept},
		{"http://proxy.example.1a:3128", accept},
		{"http://proxy:0", proxyrule.BadPort},
		{"http://proxy:1", accept},
		{"http://proxy:65535", accept},
		{"http://proxy:65536", proxyrule.BadPort},
		{"http://proxy:", accept},
		{"http://proxy:08080", accept},
		{"http://proxy:abc", proxyrule.Unparsable},
		{"http://proxy :3128", proxyrule.Unparsable},
		{"http://proxy:3128 ", proxyrule.Unparsable},
		{"http://proxy:3128/", accept},
		{"http://proxy:3128//", proxyrule.HasPath},
		{"http://proxy:3128/x", proxyrule.HasPath},
		{"http://proxy:3128/.", proxyrule.HasPath},
		{"http://proxy:3128/%2F", proxyrule.HasPath},
		{"http://proxy:3128/%20", proxyrule.HasPath},
		{"socks5://proxy:1080/x", proxyrule.HasPath},
		{"http://proxy:3128?", proxyrule.HasQuery},
		{"http://proxy:3128?a=b", proxyrule.HasQuery},
		{"http://proxy:3128/?a", proxyrule.HasQuery},
		{"socks5h://proxy:1080?a=b", proxyrule.HasQuery},
		{"http://proxy:3128#", accept},
		{"http://proxy:3128#x", proxyrule.HasFragment},
		{"http://proxy:3128/#x", proxyrule.HasFragment},
		{"socks5h://proxy:1080#x", proxyrule.HasFragment},
		{"http://user:pass@proxy:3128", accept},
		{"http://user@proxy:3128", accept},
		{"http://:pass@proxy:3128", accept},
		{"http://user:@proxy:3128", accept},
		{"http://@proxy:3128", accept},
		{"http://user:pa%3Ass@proxy:3128", accept},
		{"http://us%20er:p%20ss%7E@proxy:3128", accept},
		{"http://" + long + "u:p@proxy:3128", accept},
		{"http://us%3Aer:pass@proxy:3128", proxyrule.BadUserinfo},
		{"https://us%3Aer:pass@proxy:3128", proxyrule.BadUserinfo},
		{"http://u%00:p@proxy:3128", proxyrule.BadUserinfo},
		{"http://u%1F:p@proxy:3128", proxyrule.BadUserinfo},
		{"https://u:p%7F@proxy:3128", proxyrule.BadUserinfo},
		{"https://u:p%0A@proxy:3128", proxyrule.BadUserinfo},
		{"socks5://user:pass@proxy:1080", accept},
		{"socks5://user:pass@proxy", accept},
		{"socks5://user@proxy:1080", accept},
		{"socks5://us%3Aer:pass@proxy:1080", accept},
		{"socks5://u%00:p%7F@proxy:1080", accept},
		{"socks5://" + long + ":p@proxy:1080", accept},
		{"socks5://u:" + long + "@proxy:1080", accept},
		{"socks5://" + long + "u:p@proxy:1080", proxyrule.BadUserinfo},
		{"socks5://u:" + long + "u@proxy:1080", proxyrule.BadUserinfo},
		{"socks5://:pass@proxy:1080", proxyrule.BadUserinfo},
		{"socks5://@proxy:1080", proxyrule.BadUserinfo},
		{"socks5h://@proxy:1080", proxyrule.BadUserinfo},
		{"SOCKS5H://:p@proxy:1080", proxyrule.BadUserinfo},
		{"socks5h://-proxy:1080", proxyrule.BadHost},
	}
	for _, tc := range cases {
		t.Run(subtestName(tc.raw), func(t *testing.T) {
			u, err := proxyrule.ParseURL(tc.raw)
			if tc.want == accept {
				want, perr := url.Parse(tc.raw)
				if err != nil || perr != nil || u.String() != want.String() {
					t.Errorf("ParseURL(%q) = (%v, %v), want (%v, nil)", tc.raw, u, err, want)
				}
				return
			}
			if got := reasonOf(t, err); u != nil || got != tc.want {
				t.Errorf("ParseURL(%q) = (%v, %v), want (nil, %v)", tc.raw, u, got, tc.want)
			}
		})
	}
}

// subtestName keeps a raw URL readable as a subtest name; t.Run would read
// each slash as a level.
func subtestName(raw string) string {
	return strings.ReplaceAll(raw, "/", "|")
}

// reasonOf returns err's Reason after checking that err itself is an *Error
// whose text is the fixed one and that it wraps nothing.
func reasonOf(t *testing.T, err error) proxyrule.Reason {
	t.Helper()
	pe, ok := err.(*proxyrule.Error)
	if !ok || pe == nil {
		t.Errorf("err = %#v, want a *proxyrule.Error", err)
		return accept
	}
	if want := "invalid proxy URL: " + pe.Reason.String(); err.Error() != want {
		t.Errorf("err.Error() = %q, want %q", err.Error(), want)
	}
	if _, ok := err.(interface{ Unwrap() error }); ok {
		t.Errorf("err has Unwrap() error")
	}
	if _, ok := err.(interface{ Unwrap() []error }); ok {
		t.Errorf("err has Unwrap() []error")
	}
	return pe.Reason
}

// A refusal holds no part of the value in any format, whichever rule the
// value breaks.
func TestRefusal_holds_no_part_of_the_value(t *testing.T) {
	cases := []struct {
		raw  string
		want proxyrule.Reason
	}{
		{"alice:hunter2@secrethost:3128", proxyrule.NoScheme},
		{"http://alice:hunter2@secrethost:3128/%zz", proxyrule.Unparsable},
		{"ftp://alice:hunter2@secrethost:21", proxyrule.UnsupportedScheme},
		{"http://alice:hunter2@:3128", proxyrule.NoHost},
		{"http://alice:hunter2@-secrethost:3128", proxyrule.BadHost},
		{"http://alice:hunter2@secrethost:0", proxyrule.BadPort},
		{"http://alice:hunter2@secrethost:3128/secretpath", proxyrule.HasPath},
		{"http://alice:hunter2@secrethost:3128?secretquery", proxyrule.HasQuery},
		{"http://alice:hunter2@secrethost:3128#secretfragment", proxyrule.HasFragment},
		{"http://al%3Aice:hunter2@secrethost:3128", proxyrule.BadUserinfo},
	}
	for _, tc := range cases {
		t.Run(tc.want.String(), func(t *testing.T) {
			u, err := proxyrule.ParseURL(tc.raw)
			if got := reasonOf(t, err); u != nil || got != tc.want {
				t.Fatalf("ParseURL = (%v, %v), want (nil, %v)", u, got, tc.want)
			}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
				text := fmt.Sprintf(verb, err)
				for _, part := range []string{"alice", "hunter2", "secret", "3128"} {
					if strings.Contains(text, part) {
						t.Errorf("%s renders %q, which holds %q", verb, text, part)
					}
				}
			}
		})
	}
}

func TestCheckURL_built_by_hand(t *testing.T) {
	// 128 runes each: the SOCKS5 limits count bytes.
	bytes255, bytes256 := strings.Repeat("\u00e9", 127)+"u", strings.Repeat("\u00e9", 128)
	cases := []struct {
		name string
		u    *url.URL
		want proxyrule.Reason
	}{
		{"nil", nil, proxyrule.UnsupportedScheme},
		{"empty_scheme", &url.URL{Host: "proxy:3128"}, proxyrule.UnsupportedScheme},
		{"long_s_is_not_s", &url.URL{Scheme: "\u017focks5", Host: "proxy"}, proxyrule.UnsupportedScheme},
		{"kelvin_is_not_k", &url.URL{Scheme: "soc\u212as5", Host: "proxy"}, proxyrule.UnsupportedScheme},
		{"scheme_prefix", &url.URL{Scheme: "http2", Host: "proxy"}, proxyrule.UnsupportedScheme},
		{"opaque", &url.URL{Scheme: "http", Host: "proxy", Opaque: "proxy:3128"}, proxyrule.HasPath},
		{"path", &url.URL{Scheme: "http", Host: "proxy", Path: "/x"}, proxyrule.HasPath},
		{"slash", &url.URL{Scheme: "http", Host: "proxy", Path: "/"}, accept},
		{"force_query", &url.URL{Scheme: "http", Host: "proxy", ForceQuery: true}, proxyrule.HasQuery},
		{"zone", &url.URL{Scheme: "socks5", Host: "[fe80::1%eth0]:1080"}, accept},
		{"zone_with_cr", &url.URL{Scheme: "socks5", Host: "[fe80::1%eth\r0]:1080"}, proxyrule.BadHost},
		{"zone_with_lf", &url.URL{Scheme: "socks5", Host: "[fe80::1%eth\n0]:1080"}, proxyrule.BadHost},
		{"bracketed_ipv6", &url.URL{Scheme: "http", Host: "[2001:db8::12]:8080"}, accept},
		{"unbracketed_ipv6", &url.URL{Scheme: "http", Host: "2001:db8::12:8080"}, proxyrule.BadHost},
		{"unbracketed_ipv6_no_port", &url.URL{Scheme: "socks5", Host: "::1"}, proxyrule.BadHost},
		{"bracketed_name", &url.URL{Scheme: "http", Host: "[proxy]:8080"}, proxyrule.BadHost},
		{"bracketed_ipv4", &url.URL{Scheme: "http", Host: "[192.0.2.1]:8080"}, proxyrule.BadHost},
		{"bracket_not_closed", &url.URL{Scheme: "http", Host: "[::1:8080"}, proxyrule.BadHost},
		{"junk_after_bracket", &url.URL{Scheme: "http", Host: "[::1]8080"}, proxyrule.BadHost},
		{"empty_brackets", &url.URL{Scheme: "http", Host: "[]:8080"}, proxyrule.NoHost},
		{"port_not_digits", &url.URL{Scheme: "http", Host: "proxy:abc"}, proxyrule.BadPort},
		{"bracketed_port_not_digits", &url.URL{Scheme: "http", Host: "[::1]:abc"}, proxyrule.BadPort},
		{"port_signed", &url.URL{Scheme: "http", Host: "proxy:+80"}, proxyrule.BadPort},
		{"empty_port", &url.URL{Scheme: "http", Host: "proxy:"}, accept},
		{"control_in_user", &url.URL{Scheme: "http", Host: "proxy", User: url.UserPassword("a\x01b", "p")}, proxyrule.BadUserinfo},
		{"unit_separator_in_user", &url.URL{Scheme: "https", Host: "proxy", User: url.User("a\x1f")}, proxyrule.BadUserinfo},
		{"space_in_user", &url.URL{Scheme: "https", Host: "proxy", User: url.User("a b")}, accept},
		{"del_in_password", &url.URL{Scheme: "https", Host: "proxy", User: url.UserPassword("a", "p\x7f")}, proxyrule.BadUserinfo},
		{"tilde_in_password", &url.URL{Scheme: "https", Host: "proxy", User: url.UserPassword("a", "p~")}, accept},
		{"high_byte_in_password", &url.URL{Scheme: "https", Host: "proxy", User: url.UserPassword("a", "p\u00e9")}, accept},
		{"colon_in_user", &url.URL{Scheme: "https", Host: "proxy", User: url.User("a:b")}, proxyrule.BadUserinfo},
		{"control_in_socks5_login", &url.URL{Scheme: "socks5", Host: "proxy", User: url.UserPassword("a\x01b", "p\x7f")}, accept},
		{"empty_socks5h_user", &url.URL{Scheme: "socks5h", Host: "proxy", User: url.User("")}, proxyrule.BadUserinfo},
		{"socks5_user_255_bytes", &url.URL{Scheme: "socks5", Host: "proxy", User: url.User(bytes255)}, accept},
		{"socks5_user_256_bytes", &url.URL{Scheme: "socks5", Host: "proxy", User: url.User(bytes256)}, proxyrule.BadUserinfo},
		{"socks5_password_255_bytes", &url.URL{Scheme: "socks5", Host: "proxy", User: url.UserPassword("u", bytes255)}, accept},
		{"socks5_password_256_bytes", &url.URL{Scheme: "socks5", Host: "proxy", User: url.UserPassword("u", bytes256)}, proxyrule.BadUserinfo},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var before url.URL
			if tc.u != nil {
				before = *tc.u
			}
			err := proxyrule.CheckURL(tc.u)
			if tc.u != nil && *tc.u != before {
				t.Errorf("CheckURL changed the URL to %#v, want %#v", *tc.u, before)
			}
			if tc.want == accept {
				if err != nil {
					t.Errorf("CheckURL = %v, want nil", err)
				}
				return
			}
			if got := reasonOf(t, err); got != tc.want {
				t.Errorf("CheckURL reason = %v, want %v", got, tc.want)
			}
		})
	}
}

// The oracle is url.Parse: a zone byte built by hand gets the answer of the
// same byte parsed, written or escaped, and a bracket is refused either way.
func TestCheckURL_zone_bytes_are_the_ones_url_Parse_admits(t *testing.T) {
	for b := range 256 {
		t.Run(fmt.Sprintf("%#02x", b), func(t *testing.T) {
			c := string([]byte{byte(b)})
			host := "[fe80::1%a" + c + "b]:3128"
			parsed := false
			for _, form := range []string{c, fmt.Sprintf("%%%02X", b)} {
				u, err := url.Parse("http://[fe80::1%25a" + form + "b]:3128")
				parsed = parsed || err == nil && u.Host == host
			}
			want := accept
			if !parsed || c == "[" || c == "]" {
				want = proxyrule.BadHost
			}
			err := proxyrule.CheckURL(&url.URL{Scheme: "http", Host: host})
			if want == accept && err != nil || want != accept && reasonOf(t, err) != want {
				t.Errorf("CheckURL = %v, want reason %v", err, want)
			}
		})
	}
}

// A value that breaks several rules is refused for the first in the order of
// the Reason constants.
func TestCheckURL_names_the_first_rule_broken(t *testing.T) {
	cases := []struct {
		raw  string
		want proxyrule.Reason
	}{
		{"ftp://", proxyrule.UnsupportedScheme},
		{"ftp://-proxy:0/x?q#f", proxyrule.UnsupportedScheme},
		{"http://:0/x?q#f", proxyrule.NoHost},
		{"http://-proxy:0/x?q#f", proxyrule.BadHost},
		{"http://proxy:0/x?q#f", proxyrule.BadPort},
		{"http://u%3A@proxy/x?q#f", proxyrule.HasPath},
		{"http://u%3A@proxy/?q#f", proxyrule.HasQuery},
		{"http://u%3A@proxy/#f", proxyrule.HasFragment},
	}
	for _, tc := range cases {
		t.Run(subtestName(tc.raw), func(t *testing.T) {
			u, err := url.Parse(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := reasonOf(t, proxyrule.CheckURL(u)); got != tc.want {
				t.Errorf("CheckURL(%q) reason = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestReason_words(t *testing.T) {
	want := map[proxyrule.Reason]string{
		proxyrule.NoScheme:          "no_scheme",
		proxyrule.Unparsable:        "unparsable",
		proxyrule.UnsupportedScheme: "unsupported_scheme",
		proxyrule.NoHost:            "no_host",
		proxyrule.BadHost:           "bad_host",
		proxyrule.BadPort:           "bad_port",
		proxyrule.HasPath:           "has_path",
		proxyrule.HasQuery:          "has_query",
		proxyrule.HasFragment:       "has_fragment",
		proxyrule.BadUserinfo:       "bad_userinfo",
		proxyrule.Reason(0):         "Reason(0)",
		proxyrule.Reason(11):        "Reason(11)",
		proxyrule.Reason(-1):        "Reason(-1)",
	}
	for r, word := range want {
		t.Run(word, func(t *testing.T) {
			if got := r.String(); got != word {
				t.Errorf("Reason(%d).String() = %q, want %q", int(r), got, word)
			}
		})
	}
	if got := (*proxyrule.Error)(nil).Error(); got != "invalid proxy URL" {
		t.Errorf("nil *Error renders %q", got)
	}
}

func TestRetryableConnectStatus(t *testing.T) {
	cases := []struct {
		code int
		want bool
	}{
		{-1, false},
		{0, false},
		{99, false},
		{200, false},
		{408, false},
		{429, false},
		{499, false},
		{500, true},
		{501, false},
		{502, true},
		{503, true},
		{504, true},
		{505, false},
		{506, false},
		{507, true},
		{508, false},
		{509, true},
		{510, false},
		{511, false},
		{512, true},
		{599, true},
		{600, false},
		{999, false},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			if got := proxyrule.RetryableConnectStatus(tc.code); got != tc.want {
				t.Errorf("RetryableConnectStatus(%d) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}
