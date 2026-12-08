package httpwire_test

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// A request admitted by a scheme reaches its handler without another
// scheme's credentials however they are carried: a second Cookie line,
// a header key in another case, and a peer certificate when the client
// certificate did not admit it.
func TestAHandlerSeesNoOtherSchemesCredentialInAnyCarrier(t *testing.T) {
	c := newCase(t)
	c.tb.Schemes = append(c.tb.Schemes, keyScheme, httpwire.Scheme{Name: "cert", Kind: httpwire.SchemeMutualTLS})
	row(c.tb, "archive.export").Access = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key", "cert"}, Scope: "operate"}
	c.opts["schema"] = httpwire.WithSchema(editSchemes(t, editDoc(t, func(paths map[string]any) {
		opOf(paths, "/api/archive", "post")["security"] = []any{map[string]any{"cert": []any{}}, map[string]any{"key": []any{}}, map[string]any{"session": []any{}}}
	}), func(s map[string]any) {
		s["key"] = map[string]any{"type": "http", "scheme": "bearer"}
		s["cert"] = map[string]any{"type": "mutualTLS"}
	}))
	var seen []string
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		seen = nil
		if ck, err := r.Cookie("sid"); err == nil {
			seen = append(seen, "cookie "+ck.Value)
		}
		for k, v := range r.Header {
			if strings.EqualFold(k, "Authorization") {
				seen = append(seen, k+" "+strings.Join(v, ","))
			}
		}
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			seen = append(seen, "certificate")
		}
		w.Header().Set("Content-Type", "application/zip")
		_, err := w.Write([]byte("PK"))
		return err
	})
	api := c.mustBuild(t)
	peer := &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
	for name, tc := range map[string]struct {
		scheme string
		edit   func(r *http.Request)
	}{
		"a session cookie on a second line, admitted by key": {"key", func(r *http.Request) {
			r.Header["Cookie"] = []string{"", "sid=B"}
		}},
		"a lowercase authorization, admitted by session": {"session", func(r *http.Request) {
			r.Header["authorization"] = []string{"Bearer key-b"}
		}},
		"a peer certificate, admitted by session": {"session", func(r *http.Request) { r.TLS = peer }},
	} {
		t.Run(name, func(t *testing.T) {
			r := request(http.MethodPost, "/api/archive", "", "Scheme", tc.scheme)
			tc.edit(r)
			if rec := answer(api, r); rec.Code != http.StatusOK || len(seen) != 0 {
				t.Errorf("answered %d %s; the handler saw %v, want nothing of another scheme", rec.Code, rec.Body, seen)
			}
		})
	}
}

// A Public row of an API with no guard has no principal, so its handler
// sees no credential however the header map spells it.
func TestAGuardlessPublicRowSeesNoCredentialInAnySpelling(t *testing.T) {
	c := newCase(t)
	c.tb.Endpoints = []httpwire.Endpoint{*row(c.tb, "auth.sso")}
	c.tb.ClientHeader = ""
	c.tb.Schemes = nil
	var seen []string
	c.binds = map[string]httpwire.Binding{"auth.sso": httpwire.BindProducer("auth.sso", func(w http.ResponseWriter, r *http.Request) error {
		for k, v := range r.Header {
			if strings.EqualFold(k, "Cookie") || strings.EqualFold(k, "Authorization") {
				seen = append(seen, k+" "+strings.Join(v, ","))
			}
		}
		http.Redirect(w, r, "/signed-in", http.StatusFound)
		return nil
	})}
	c.opts = map[string]httpwire.Option{"schema": httpwire.WithSchema(publicDoc(t))}
	r := request(http.MethodGet, "/api/sso", "")
	r.Header["cookie"] = []string{"sid=A"}
	r.Header["authorization"] = []string{"Bearer key-a"}
	if rec := answer(c.mustBuild(t), r); rec.Code != http.StatusFound || len(seen) != 0 {
		t.Errorf("answered %d; the handler saw %v, want no credential", rec.Code, seen)
	}
}
