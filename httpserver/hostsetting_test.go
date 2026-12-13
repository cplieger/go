package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

const (
	hostEntryTail   = ": give a bare host name or IP address, with no scheme, path or CIDR prefix"
	settingSentence = "Add this request's host name to ALLOWED_HOSTS, or use a host name it lists."
	bothSentence    = "Add this request's host name to ALLOWED_HOSTS or the public URL in Settings, or use a host name they list."
	publicURLPlace  = "the public URL in Settings"
)

func hostSetting(t *testing.T, entries []string, opts ...httpserver.HostAllowlistOption) *httpserver.HostPolicy {
	t.Helper()
	p, err := httpserver.ParseHostSetting("ALLOWED_HOSTS", entries, append(opts, httpserver.WithHostAllowlistLogger(discardLogger()))...)
	if err != nil || p == nil {
		t.Fatalf("ParseHostSetting(%q) = %v, %v; want a policy", entries, p, err)
	}
	return p
}

func TestParseHostSettingRefusesAnEntryNoHostCanMatch(t *testing.T) {
	cred := "http://user:s3cr3t@scraper.example/metrics"
	for name, tc := range map[string]struct {
		entries []string
		opts    []httpserver.HostAllowlistOption
		want    string
	}{
		"one entry": {
			entries: []string{"app.example", cred},
			want:    "httpserver: ALLOWED_HOSTS: no Host can match entry 2" + hostEntryTail,
		},
		"blank entries keep their positions": {
			entries: []string{"app.example", "", " \t", "bad/entry", cred},
			want:    "httpserver: ALLOWED_HOSTS: no Host can match entries 4, 5" + hostEntryTail,
		},
		"an entry from the second place names that place": {
			entries: []string{"app.example"},
			opts:    []httpserver.HostAllowlistOption{httpserver.WithHostSource(publicURLPlace, []string{"saved.example", cred})},
			want:    "httpserver: the public URL in Settings: no Host can match entry 2" + hostEntryTail,
		},
		"both places name their own positions": {
			entries: []string{cred},
			opts:    []httpserver.HostAllowlistOption{httpserver.WithHostSource(publicURLPlace, []string{"", cred})},
			want: "httpserver: ALLOWED_HOSTS: no Host can match entry 1" + hostEntryTail + "\n" +
				"httpserver: the public URL in Settings: no Host can match entry 2" + hostEntryTail,
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := httpserver.ParseHostSetting("ALLOWED_HOSTS", tc.entries, tc.opts...)
			if err == nil {
				t.Fatalf("ParseHostSetting = %v, nil; want a start-up error", p)
			}
			if p != nil {
				t.Errorf("ParseHostSetting answered %v beside its error, want nil", p)
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want exactly %q; any part of an entry added to it fails here", err, tc.want)
			}
		})
	}
}

func TestParseHostSettingNeedsItsNames(t *testing.T) {
	for name, tc := range map[string]struct {
		setting string
		opts    []httpserver.HostAllowlistOption
	}{
		"blank setting":     {setting: " "},
		"blank source name": {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource("", []string{"a.example"})}},
	} {
		t.Run(name, func(t *testing.T) {
			if p, err := httpserver.ParseHostSetting(tc.setting, []string{"a.example"}, tc.opts...); err == nil {
				t.Errorf("ParseHostSetting = %v, nil; want an error, since the refusal must name the place to edit", p)
			}
		})
	}
}

func TestHostSettingRefusalNamesTheSetting(t *testing.T) {
	refuse := func(t *testing.T, p *httpserver.HostPolicy) httpserver.ErrorResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "rebind.example"
		rec := httptest.NewRecorder()
		p.Middleware()(okHandler()).ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		return strictEnvelope(t, rec)
	}
	if env := refuse(t, hostSetting(t, []string{"app.example"})); env.Code != "host_not_allowed" || env.Remediation != settingSentence {
		t.Errorf("envelope = %+v, want host_not_allowed with %q", env, settingSentence)
	}
	both := hostSetting(t, []string{"app.example"}, httpserver.WithHostSource(publicURLPlace, []string{"saved.example"}))
	if env := refuse(t, both); env.Remediation != bothSentence {
		t.Errorf("remediation = %q, want %q", env.Remediation, bothSentence)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "saved.example"
	if !both.Allows(req) {
		t.Error("a host listed only in the second place was refused")
	}
}

func TestListenOpsRefusalNamesHostsSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		setting, want string
	}{
		"HostsSetting words it":  {setting: "ALLOWED_HOSTS", want: settingSentence},
		"blank keeps CodeSpecs'": {want: httpserver.CodeSpecs()["host_not_allowed"].Remediation},
		"whitespace is blank":    {setting: " \t", want: httpserver.CodeSpecs()["host_not_allowed"].Remediation},
	} {
		t.Run(name, func(t *testing.T) {
			c := opsConfig("127.0.0.1:0")
			c.Hosts, c.HostsSetting = []string{"ops.example"}, tc.setting
			o := listenOps(t, c)
			runOps(t, o)
			rec := opsDo(t, http.MethodGet, o.Addr().String(), "/metrics", "rebind.example")
			if env := strictEnvelope(t, rec); env.Code != "host_not_allowed" || env.Remediation != tc.want {
				t.Errorf("envelope = %+v, want host_not_allowed with %q", env, tc.want)
			}
		})
	}
}

func TestListenOpsLivePolicyWordsItsRefusal(t *testing.T) {
	c := opsConfig("127.0.0.1:0")
	p := hostSetting(t, []string{"ops.example"})
	c.HostPolicy = func() *httpserver.HostPolicy { return p }
	o := listenOps(t, c)
	runOps(t, o)
	rec := opsDo(t, http.MethodGet, o.Addr().String(), "/metrics", "rebind.example")
	if env := strictEnvelope(t, rec); env.Remediation != settingSentence {
		t.Errorf("remediation = %q, want the policy's %q", env.Remediation, settingSentence)
	}
}

func TestSplitAndListCallersGetOnePolicy(t *testing.T) {
	split := httpserver.SplitHostSetting(" app.example ,\u200bops.example\ufeff,, 192.0.2.7 ")
	if len(split) != 4 || split[0] != "app.example" || split[1] != "ops.example" || split[2] != "" {
		t.Fatalf("SplitHostSetting = %q, want 4 entries, edges trimmed, the blank kept", split)
	}
	list := []string{"app.example", " ops.example\u200b", "", "\t192.0.2.7"}
	fromSplit, fromList := hostSetting(t, split), hostSetting(t, list)
	if fromSplit.Size() != 3 || fromList.Size() != 3 {
		t.Errorf("Size = %d (split) and %d (list), want 3", fromSplit.Size(), fromList.Size())
	}
	for _, host := range []string{"app.example", "OPS.example:8443", "192.0.2.7", "other.example", "\u200bops.example"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if fromSplit.Allows(req) != fromList.Allows(req) {
			t.Errorf("Host %q: split policy admits %v, list policy %v", host, fromSplit.Allows(req), fromList.Allows(req))
		}
	}
	_, errSplit := httpserver.ParseHostSetting("ALLOWED_HOSTS", httpserver.SplitHostSetting("a.example,,b/c"))
	_, errList := httpserver.ParseHostSetting("ALLOWED_HOSTS", []string{"a.example", "", "b/c"})
	if errSplit == nil || errList == nil || errSplit.Error() != errList.Error() || !strings.Contains(errSplit.Error(), "entry 3") {
		t.Errorf("errors = %v and %v, want one refusal of entry 3", errSplit, errList)
	}
}

func TestHostRefusalSpecs(t *testing.T) {
	base := httpserver.CodeSpecs()["host_not_allowed"]
	for name, tc := range map[string]struct {
		setting string
		opts    []httpserver.HostAllowlistOption
		want    string
	}{
		"setting":             {setting: "ALLOWED_HOSTS", want: settingSentence},
		"setting and a place": {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource(publicURLPlace, nil)}, want: bothSentence},
		"blank":               {setting: "", want: base.Remediation},
		"blank place":         {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource("", nil)}, want: settingSentence},
		"invisible place":     {setting: "ALLOWED_HOSTS", opts: []httpserver.HostAllowlistOption{httpserver.WithHostSource(" \u200b\t", nil)}, want: settingSentence},
	} {
		t.Run(name, func(t *testing.T) {
			got := httpserver.HostRefusalSpecs(tc.setting, tc.opts...)
			want := errcode.Spec{Status: base.Status, Remediation: tc.want, NoEffect: base.NoEffect}
			if len(got) != 1 || got["host_not_allowed"] != want {
				t.Errorf("HostRefusalSpecs(%q) = %+v, want only host_not_allowed: %+v", tc.setting, got, want)
			}
		})
	}
}
