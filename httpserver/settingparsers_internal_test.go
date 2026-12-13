package httpserver

import (
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The planted entries are assembled from parts at run time so no secret-shaped
// literal sits in the file for a secret scanner to flag.
func plantedCred() string { return "s3cr3t" + "!P@" + "ss" }

func plantedCredURL() string { return "https://admin:" + plantedCredPassword() + "@nas.lan/x" }

// plantedCredPassword is plantedCredURL's password component. A refusal that
// echoed only part of an entry could drop the scheme and host and still expose
// this, so it is asserted on its own and not only inside the whole URL.
func plantedCredPassword() string { return "hunter2" + "-cred-7f3a91" }

// opsHostRefusalTail is the remediation ParseHostSetting appends. The no-leak
// tests compare the whole message against it, so a refusal that appended any
// part of an entry fails even when it still names the position.
const opsHostRefusalTail = ": give a bare host name or IP address, with no scheme, path or CIDR prefix"

// renderings is every way a caller can print a value, keyed by the verb, so a
// failure names the rendering that leaked.
func renderings(v any) map[string]string {
	return map[string]string{
		"%v":  fmt.Sprintf("%v", v),
		"%+v": fmt.Sprintf("%+v", v),
		"%#v": fmt.Sprintf("%#v", v),
	}
}

// errRenderings adds Error() to the verbs, which is the rendering an operator
// actually reads.
func errRenderings(err error) map[string]string {
	out := renderings(err)
	out["Error()"] = err.Error()
	return out
}

// walkStrings collects every string reachable from v, unexported fields
// included: reflect reads a string field without CanInterface, so an in-package
// walk sees what no rendering would show. A func value's captured variables are
// unreachable through reflect, so a closure holding an entry would be invisible
// here; the rendering and no-log arms carry that half of the proof.
func walkStrings(v reflect.Value, depth int, out *[]string) {
	if depth > 12 || !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		*out = append(*out, v.String())
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walkStrings(v.Elem(), depth+1, out)
		}
	case reflect.Struct:
		for _, f := range v.Fields() {
			walkStrings(f, depth+1, out)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			walkStrings(v.Index(i), depth+1, out)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			walkStrings(k, depth+1, out)
			walkStrings(v.MapIndex(k), depth+1, out)
		}
	default:
	}
}

// assertNoPlant fails naming the rendering and the planted entry it carries.
func assertNoPlant(t *testing.T, subject string, renderings map[string]string, planted ...string) {
	t.Helper()
	for verb, text := range renderings {
		for _, p := range planted {
			if strings.Contains(text, p) {
				t.Errorf("%s %s = %q carries a planted entry", subject, verb, text)
			}
		}
	}
}

// TestParseHostSettingRefusalCarriesNoEntryText holds ParseHostSetting's
// refusal to the entry's position. A miswired ALLOWED_HOSTS can hold a
// credential, so the entry's text must reach no rendering of the error and no
// field under it.
func TestParseHostSettingRefusalCarriesNoEntryText(t *testing.T) {
	cred := plantedCred()
	p, err := ParseHostSetting("ALLOWED_HOSTS", []string{"ops.example", cred})
	if err == nil {
		t.Fatalf("ParseHostSetting = %v, nil; want a refusal of an entry no Host can match", p)
	}
	if !strings.Contains(err.Error(), "entry 2") {
		t.Errorf("error %q does not name the rejected entry's one-based position", err)
	}
	if want := "httpserver: ALLOWED_HOSTS: no Host can match entry 2" + opsHostRefusalTail; err.Error() != want {
		t.Errorf("error = %q, want exactly %q; a refusal that adds any part of an entry fails here", err.Error(), want)
	}
	assertNoPlant(t, "ParseHostSetting error", errRenderings(err), cred)
	var found []string
	walkStrings(reflect.ValueOf(err), 0, &found)
	for _, s := range found {
		if strings.Contains(s, cred) {
			t.Errorf("a field walk of the error reaches the planted entry: %q", s)
		}
	}
}

// TestListenOpsRefusalCarriesNoEntryText is the same proof over the whole
// ListenOps path, where the setting's name is added around the refusal. The
// planted entry is a URL carrying a password, so the password is asserted on
// its own as well: a refusal that echoed only the credential part of an entry
// would still pass a check for the whole URL.
func TestListenOpsRefusalCarriesNoEntryText(t *testing.T) {
	credURL, password := plantedCredURL(), plantedCredPassword()
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	o, err := ListenOps(t.Context(), OpsConfig{
		Metrics:      h,
		Healthz:      h,
		Readyz:       h,
		Addr:         "127.0.0.1:0",
		Setting:      "OPS_LISTEN_ADDR",
		HostsSetting: "ALLOWED_HOSTS",
		Hosts:        []string{"ops.example", credURL},
	})
	if err == nil {
		t.Fatalf("ListenOps = %v, nil; want a refusal of an entry no Host can match", o)
	}
	if !strings.HasPrefix(err.Error(), "httpserver: ALLOWED_HOSTS: ") {
		t.Errorf("error %q does not name the setting the operator fixes", err)
	}
	if !strings.Contains(err.Error(), "entry 2") {
		t.Errorf("error %q does not name the rejected entry's one-based position", err)
	}
	if want := "httpserver: ALLOWED_HOSTS: no Host can match entry 2" + opsHostRefusalTail; err.Error() != want {
		t.Errorf("error = %q, want exactly %q; a refusal that adds any part of an entry fails here", err.Error(), want)
	}
	assertNoPlant(t, "ListenOps error", errRenderings(err), credURL, password)
	var found []string
	walkStrings(reflect.ValueOf(err), 0, &found)
	for _, s := range found {
		for _, p := range []string{credURL, password} {
			if strings.Contains(s, p) {
				t.Errorf("a field walk of the error reaches a planted entry: %q", s)
			}
		}
	}
}

// TestSettingParsersHoldNoRefusedEntry walks what ParseHostEntries returns, every
// unexported field and map key included: a rejected entry must be nowhere in
// the policy either, not only out of the refusal's message. ParseCIDRs returns
// []netip.Prefix and []int, neither of which can hold an entry's text, because
// netip.ParsePrefix refuses a zoned entry and netip.PrefixFrom drops a zone, so
// its half is pinned by the indexes and by the empty prefix set.
func TestSettingParsersHoldNoRefusedEntry(t *testing.T) {
	cred, credURL := plantedCred(), plantedCredURL()
	planted := []string{cred, credURL}

	policy, hostIndexes := ParseHostEntries(planted)
	if !slices.Equal(hostIndexes, []int{0, 1}) {
		t.Fatalf("ParseHostEntries invalidIndexes = %v, want [0 1]", hostIndexes)
	}
	if policy.Size() != 0 {
		t.Errorf("Size() = %d, want 0; no planted entry is a host name", policy.Size())
	}
	assertNoPlant(t, "the HostPolicy", renderings(policy), planted...)
	var inPolicy []string
	walkStrings(reflect.ValueOf(policy), 0, &inPolicy)
	for _, s := range inPolicy {
		for _, p := range planted {
			if strings.Contains(s, p) {
				t.Errorf("the HostPolicy holds a planted entry: %q", s)
			}
		}
	}

	prefixes, proxyIndexes := ParseCIDRs(planted)
	if !slices.Equal(proxyIndexes, []int{0, 1}) {
		t.Fatalf("ParseCIDRs invalidIndexes = %v, want [0 1]", proxyIndexes)
	}
	if len(prefixes) != 0 {
		t.Errorf("prefixes = %v, want none; no planted entry is a CIDR or an IP", prefixes)
	}
}

// TestSettingParsersWriteNoLogOnRefusal pins the refusal channel to the
// caller's return value: a refusal the caller receives must not also be a log
// line, which ships wherever the app's logs ship. The capture stands in for
// both the policy's logger and slog.Default, so neither route can carry one.
// ListenOps and NewTokenSet are driven too, because an attribute added while
// one of them wraps a refusal would escape a check on the parsers alone.
func TestSettingParsersWriteNoLogOnRefusal(t *testing.T) {
	logs := &captureMessages{}
	logger := slog.New(logs)
	swapDefaultLogger(t, logger)
	cred := plantedCred()

	ParseCIDRs([]string{"10.0.0.1", cred})
	if p, err := ParseHostSetting("ALLOWED_HOSTS", []string{"ops.example", cred}, WithHostAllowlistLogger(logger)); err == nil {
		t.Fatalf("ParseHostSetting = %v, nil; want a refusal", p)
	}
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if o, err := ListenOps(t.Context(), OpsConfig{
		Metrics:      h,
		Healthz:      h,
		Readyz:       h,
		Addr:         "127.0.0.1:0",
		Logger:       logger,
		HostsSetting: "ALLOWED_HOSTS",
		Hosts:        []string{"ops.example", cred},
	}); err == nil {
		t.Fatalf("ListenOps = %v, nil; want a refusal of a malformed host entry", o)
	}
	if ts, err := NewTokenSet([]string{cred, cred}); err == nil {
		t.Fatalf("NewTokenSet = %v, nil; want a refusal of a repeated token", ts)
	}

	for _, r := range logs.snapshot() {
		t.Errorf("a setting parser's refusal wrote a log line: %q", r.Message)
	}
}
