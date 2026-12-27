package httpwire

import "testing"

// Every pattern accepted here reads alike under RE2 and ECMA-262's u flag.
// The refused ones are each an error in one of the two, or mean another set
// of texts there (ECMA-262 section 22.2.1, RE2's syntax page).
func TestSharedPattern(t *testing.T) {
	for _, p := range []string{
		`^$`, `^[a-z0-9]{1,32}$`, `^(?:a|b)+$`, `^(a|b)?c$`, `^\$[^\]]+$`, `^a\.b\/c$`, `^[a\-z]{2}$`, `^x{3,}$`, `^[A-Za-z0-9_-]{22}$`,
	} {
		if why := sharedPattern(p); why != "" {
			t.Errorf("%s %s, want it accepted", p, why)
		}
	}
	for _, p := range []string{
		"", "^", "a", "^a", "a$", `^a|b$`, `^\d+$`, `^\w$`, `^\Aa$`, `^[[:alpha:]]$`, `^[]a]$`, `^[^]a]$`, `^(?i:a)$`, `^(?P<n>a)$`,
		`^a{$`, `^a{,3}$`, `^a}$`, `^a]$`, `^a^b$`, `^a$b$`, `^*$`, `^a\$`, `^a\-b$`, `^(a$`, `^a++$`, "^\u00e9$", "^a\n$", `^\x41$`,
	} {
		if sharedPattern(p) == "" {
			t.Errorf("%q is accepted", p)
		}
	}
}

// A row's fingerprint moves only with a guard header the request carries,
// so an app that declares none keeps every record it holds.
func TestTheFingerprintWithoutAGuardHeader(t *testing.T) {
	d := &decoded{sent: sent{path: []string{"one"}}, jsonBody: []byte(`{}`)}
	bare := fingerprint("jobs.retry", d, nil)
	if fingerprint("jobs.retry", d, map[string][]string{}) != bare {
		t.Error("a request carrying no guard header has another fingerprint")
	}
	if fingerprint("jobs.retry", d, map[string][]string{"X-Acting": {""}}) == bare {
		t.Error("an empty guard header reads as none")
	}
}
