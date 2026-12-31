package settingsapi_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

type service struct {
	Address settingsapi.Address `json:"address"`
}

// The expected words are those of httpclient's own page on a base address.
func TestAnAddressSaysWhyItIsRefused(t *testing.T) {
	section := &settings.Section[service]{
		Name: "service", Default: func() service { return service{} },
		Check: func(f settings.Findings, v service) { v.Address.Check(f, "address", httpclient.AllowPlaintext(true)) },
	}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[service, settingsapi.NoSecrets]{Section: section, Codes: settingsapi.AddressCodes()}}
	})
	said := map[errcode.Code]bool{"address_plaintext": true} // http is allowed here, see below
	for address, want := range map[string]errcode.Code{
		"": "", "https://nas.example:8989/sonarr": "", "http://192.168.1.20:8989": "", "http://[fd00::20]:8989/": "",
		"nas.example:8989": "address_scheme", "192.168.1.20": "address_malformed", " https://nas.example": "address_malformed",
		"ftp://nas.example": "address_scheme", "https://bob:made-up@nas.example": "address_user_info", "https://nas_.example..": "address_host",
		"https://nas.example:70000": "address_port", "http://192.168.1.20:898O": "address_malformed", "https://nas.example/?key=made-up": "address_query", "https://nas.example/a/../b": "address_path",
	} {
		tag := view[service](t, a.call(t, http.MethodGet, "service", "", "")).Tag
		got := a.call(t, http.MethodPut, "service", tag, `{"value":{"address":"`+address+`"}}`)
		if want == "" {
			if got.status != http.StatusOK {
				t.Errorf("%q: %d %s, want it saved", address, got.status, got.body)
			}
			continue
		}
		said[want] = true
		if got.status != http.StatusBadRequest || !strings.Contains(got.body, `"path":"value.address"`) || !strings.Contains(got.body, `"code":"`+string(want)+`"`) {
			t.Errorf("%q: %d %s, want %s at the field", address, got.status, got.body, want)
		}
		if strings.Contains(got.body, "made-up") {
			t.Errorf("%q: the refusal shows what stands in the address: %s", address, got.body)
		}
	}
	codes := settingsapi.AddressCodes()
	slices.Sort(codes)
	if got := slices.Sorted(maps.Keys(said)); !slices.Equal(got, codes) || !slices.Equal(slices.Sorted(maps.Keys(settingsapi.AddressSpecs())), codes) {
		t.Errorf("the codes are %v, their words are for %v, and the test meets %v", codes, slices.Sorted(maps.Keys(settingsapi.AddressSpecs())), got)
	}
	if long, err := httpwire.FieldsRefused(service{Address: settingsapi.Address("https://nas.example/" + strings.Repeat("a", 2048))}); err != nil || len(long) != 1 || long[0].Code != errcode.FieldRange {
		t.Errorf("an address of over 2048 bytes: %v, %v", long, err)
	}
}

type found []string

func (f *found) Refuse(path string, code errcode.Code, restsOn ...string) {
	*f = append(*f, path+" "+string(code)+" "+strings.Join(restsOn, " "))
}
func (f *found) RefuseRange(string, errcode.Range, ...string) {}

func TestOnlyHTTPSUnlessTheAppAllowsMore(t *testing.T) {
	var f found
	settingsapi.Address("http://nas.example").Check(&f, "address")
	// It rests on its own field, so one that is stored holds up no save of another.
	if !slices.Equal(f, found{"address address_plaintext address"}) {
		t.Errorf("http where the app has not allowed it: %v, want address_plaintext at the address, resting on it", f)
	}
}
