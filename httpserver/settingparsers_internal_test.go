package httpserver

import (
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
)

// The planted entries are assembled from parts at run time so no secret-shaped
// literal sits in the file for a secret scanner to flag.
func plantedCred() string { return "s3cr3t" + "!P@" + "ss" }

func plantedCredURL() string { return "https://admin:" + plantedCredPassword() + "@nas.lan/x" }

// plantedCredPassword is plantedCredURL's password component. A refusal that
// echoed only part of an entry could drop the scheme and host and still expose
// this, so it is asserted on its own and not only inside the whole URL.
func plantedCredPassword() string { return "hunter2" + "-cred-7f3a91" }

// renderings is every way a caller can print a value, keyed by the verb, so a
// failure names the rendering that leaked.
func renderings(v any) map[string]string {
	return map[string]string{
		"%v":  fmt.Sprintf("%v", v),
		"%+v": fmt.Sprintf("%+v", v),
		"%#v": fmt.Sprintf("%#v", v),
	}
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

// TestParseHostSettingRefusalsCarryNoEntryText holds ParseHostSetting's report
// to the entry's position. A miswired ALLOWED_HOSTS can hold a credential, so
// the entry's text must reach no rendering of the refusals or the policy and
// no field under them.
func TestParseHostSettingRefusalsCarryNoEntryText(t *testing.T) {
	cred := plantedCred()
	p, refused := ParseHostSetting("ALLOWED_HOSTS", []string{"ops.example", cred})
	if !slices.Equal(refused.Setting, []int{1}) || !p.Active() {
		t.Fatalf("ParseHostSetting = active %v, refused %v; want an active policy refusing position 1", p.Active(), refused.Setting)
	}
	for subject, v := range map[string]any{"HostSettingRefusals": refused, "HostPolicy": p} {
		assertNoPlantReachable(t, subject, v, cred)
	}
}

// TestNewTokenSetRefusalsCarryNoTokenText is the same proof over NewTokenSet,
// whose every entry is a credential.
func TestNewTokenSetRefusalsCarryNoTokenText(t *testing.T) {
	cred := plantedCred()
	set, refused := NewTokenSet([]masked.Secret{masked.NewSecret("kept-token"), masked.NewSecret(" " + cred)})
	if !slices.Equal(refused.Positions, []int{1}) || set.Len() != 1 {
		t.Fatalf("NewTokenSet = %d kept, refused %v; want 1 kept, position 1 refused", set.Len(), refused.Positions)
	}
	for subject, v := range map[string]any{"TokenSetRefusals": refused, "TokenSet": set} {
		assertNoPlantReachable(t, subject, v, cred)
	}
}

// assertNoPlantReachable fails when a rendering of v, or a string field walk
// under it, carries the planted entry.
func assertNoPlantReachable(t *testing.T, subject string, v any, planted string) {
	t.Helper()
	assertNoPlant(t, subject, renderings(v), planted)
	var found []string
	walkStrings(reflect.ValueOf(v), 0, &found)
	for _, s := range found {
		if strings.Contains(s, planted) {
			t.Errorf("a field walk of the %s reaches the planted entry: %q", subject, s)
		}
	}
}

// TestListenOpsDropWarningCarriesNoEntryText is the same proof over the WARN
// ListenOps logs for a dropped Hosts entry. The planted entry is a URL carrying
// a password, so the password is asserted on its own as well: a line that
// echoed only the credential part of an entry would pass a check for the URL.
func TestListenOpsDropWarningCarriesNoEntryText(t *testing.T) {
	credURL, password := plantedCredURL(), plantedCredPassword()
	logs := &captureMessages{}
	logger := slog.New(logs)
	swapDefaultLogger(t, logger)
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if _, err := ListenOps(t.Context(), OpsConfig{
		Metrics:      h,
		Healthz:      h,
		Readyz:       h,
		Addr:         "127.0.0.1:0",
		Logger:       logger,
		Setting:      "OPS_LISTEN_ADDR",
		HostsSetting: "ALLOWED_HOSTS",
		Hosts:        []string{"ops.example", credURL},
	}); err != nil {
		t.Fatalf("ListenOps = %v; want it to start with the bad entry dropped", err)
	}
	records := logs.snapshot()
	if len(records) != 1 {
		t.Fatalf("ListenOps logged %d lines, want the one WARN naming the dropped entry", len(records))
	}
	text := records[0].Message
	records[0].Attrs(func(a slog.Attr) bool {
		text += " " + a.String()
		return true
	})
	assertNoPlant(t, "the drop WARN", map[string]string{"text": text}, credURL, password)
}

// TestSettingParsersHoldNoRefusedEntry walks what ParseHostEntries returns, every
// unexported field and map key included: a rejected entry must be nowhere in
// the policy either, not only out of the refusal's message. parseProxies returns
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

	prefixes, proxyIndexes := parseProxies(planted)
	if !slices.Equal(proxyIndexes, []int{0, 1}) {
		t.Fatalf("parseProxies invalidIndexes = %v, want [0 1]", proxyIndexes)
	}
	if len(prefixes) != 0 {
		t.Errorf("prefixes = %v, want none; no planted entry is a CIDR or an IP", prefixes)
	}
}

// TestSettingParsersWriteNoLogOnRefusal pins the refusal channel to the
// caller's return value: a refusal the caller receives must not also be a log
// line, which ships wherever the app's logs ship. The capture stands in for
// both the policy's logger and slog.Default, so neither route can carry one.
// NewTokenSet is driven too, because an attribute added while it wraps a
// refusal would escape a check on the parsers alone.
func TestSettingParsersWriteNoLogOnRefusal(t *testing.T) {
	logs := &captureMessages{}
	logger := slog.New(logs)
	swapDefaultLogger(t, logger)
	cred := plantedCred()

	parseProxies([]string{"10.0.0.1", cred})
	if _, refused := ParseHostSetting("ALLOWED_HOSTS", []string{"ops.example", cred}, WithHostAllowlistLogger(logger)); len(refused.Setting) != 1 {
		t.Fatalf("ParseHostSetting refused %v, want position 1", refused.Setting)
	}
	if _, refused := NewTokenSet([]masked.Secret{masked.NewSecret(cred), masked.NewSecret(cred)}); !slices.Equal(refused.Positions, []int{1}) {
		t.Fatalf("NewTokenSet Positions = %v, want [1], the repeated token", refused.Positions)
	}

	for _, r := range logs.snapshot() {
		t.Errorf("a setting parser's refusal wrote a log line: %q", r.Message)
	}
}
