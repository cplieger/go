package httpwiretest

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// Rule holds a rule of the app to what its findings say they rest on. It runs
// rule on sent, and again with one field at a time as it is stored, or empty
// for something new (stored nil). It fails t where a finding that names
// fields goes or comes with a field it does not name: such a finding would
// pass as a mere warning after that field was changed. It runs rule with
// every field empty as well, since a check does, so a rule that cannot bear
// that panics here.
func Rule[T any](t testing.TB, stored *T, sent T, rule func(*httpwire.Findings, T)) {
	t.Helper()
	var none T
	found(t, stored, none, rule)
	from := &none
	if stored != nil {
		found(t, stored, *stored, rule)
		from = stored
	}
	base := found(t, stored, sent, rule)
	v := reflect.ValueOf(&sent).Elem()
	if v.Kind() != reflect.Struct {
		return
	}
	for i := range v.NumField() {
		f := v.Type().Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		name = cmp.Or(name, f.Name)
		was := reflect.ValueOf(from).Elem().Field(i)
		if !f.IsExported() || name == "-" || reflect.DeepEqual(was.Interface(), v.Field(i).Interface()) {
			continue
		}
		other := sent
		reflect.ValueOf(&other).Elem().Field(i).Set(was)
		now := found(t, stored, other, rule)
		for key, restsOn := range merged(base, now) {
			_, before := base[key]
			_, after := now[key]
			named := slices.ContainsFunc(restsOn, func(at string) bool {
				return at == name || strings.HasPrefix(at, name+".") || strings.HasPrefix(at, name+"[")
			})
			if before != after && len(restsOn) > 0 && !named {
				t.Errorf("httpwiretest: Rule: the finding %s rests on %q and hangs on %s too: name it, or name nothing", key, restsOn, name)
			}
		}
	}
}

// found is what each finding of a rule rests on, by its code and field.
func found[T any](t testing.TB, stored *T, sent T, rule func(*httpwire.Findings, T)) map[string][]string {
	out := map[string][]string{}
	httpwire.FindingsOf(t.Context(), stored, sent, func(f *httpwire.Findings, v T) {
		rule(f, v)
		wirelink.Findings(f, func(field string, code errcode.Code, restsOn []string) {
			out[string(code)+" at "+field] = restsOn
		})
	})
	return out
}

func merged(a, b map[string][]string) map[string][]string {
	all := maps.Clone(a)
	maps.Copy(all, b)
	return all
}

// Check sends save, a request to a row with a Check, to its check and then to
// the row itself, and fails t where the two do not agree on what is refused:
// each field with its code. save carries its own principal, and it lands where
// nothing stands against it.
func Check(t testing.TB, api *httpwire.API, save *http.Request) {
	t.Helper()
	c := newChecker(t, api)
	if !slices.ContainsFunc(c.order, func(ep *httpwire.Endpoint) bool { return ep.Check && c.reaches(ep, save) }) {
		t.Fatalf("httpwiretest: Check: %s %s reaches no row with a Check", save.Method, save.URL.Path)
		return
	}
	body, err := io.ReadAll(save.Body)
	if err != nil {
		t.Fatalf("httpwiretest: Check: %v", err)
		return
	}
	ask := withBody(save, body)
	ask.Method, ask.URL.Path, ask.URL.RawPath, ask.RequestURI = http.MethodPost, save.URL.Path+"/check", "", ""
	ask.Header.Del("If-Match")
	ask.Header.Del("Idempotency-Key")
	said, did := httptest.NewRecorder(), httptest.NewRecorder()
	api.ServeHTTP(said, ask)
	api.ServeHTTP(did, withBody(save, body))
	if said.Code != http.StatusOK && answerCode(said) == answerCode(did) {
		return
	}
	shut, err := shutBy(said)
	refused := refusedBy(did)
	if err != nil || !maps.Equal(shut, refused) || len(shut) == 0 && did.Code >= http.StatusBadRequest {
		t.Errorf("httpwiretest: Check: the check answers %d %s, and the save %d %s, want the same fields refused", said.Code, clip(said.Body.Bytes()), did.Code, clip(did.Body.Bytes()))
	}
}

// shutBy is the code of each field that a check's answer refuses.
func shutBy(rec *httptest.ResponseRecorder) (map[string]errcode.Code, error) {
	var c httpwire.Checked
	if rec.Code != http.StatusOK {
		return nil, errNoCheck
	}
	err := json.Unmarshal(rec.Body.Bytes(), &c)
	out := map[string]errcode.Code{}
	for at, f := range c.Fields {
		if f.Code != "" {
			out[at] = f.Code
		}
	}
	return out, err
}

var errNoCheck = errors.New("the check refuses the request")

// refusedBy is the code of each field a save refused, none where it landed.
func refusedBy(rec *httptest.ResponseRecorder) map[string]errcode.Code {
	out := map[string]errcode.Code{}
	if env, err := httpwire.DecodeEnvelope(rec.Body.Bytes()); err == nil {
		for _, f := range env.Fields {
			out[f.Path] = f.Code
		}
	}
	return out
}
