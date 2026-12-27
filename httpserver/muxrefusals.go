package httpserver

import "net/http"

// MuxRefusals serves mux and answers its own refusals through errs, nil being
// WriteError: not_found (404) where no route fits, and method_not_allowed (405) with
// the Allow header mux worked out, where one fits another method. A routed request,
// a redirect of mux and a "*" request go to mux as they are. The pattern of a refused
// request stays empty, so an access log counts it as unmatched.
func MuxRefusals(mux *http.ServeMux, errs ErrorResponder) http.Handler {
	if errs == nil {
		errs = WriteError
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, pattern := mux.Handler(r); pattern == "" {
			r.Pattern = ""
			if refusedBy(h, w, r, errs) {
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// refusedBy asks h, the mux's own handler for a request no pattern takes, for its
// answer. It writes a 404 and a 405 through errs and leaves the rest to the mux.
func refusedBy(h http.Handler, w http.ResponseWriter, r *http.Request, errs ErrorResponder) bool {
	probe := &refusalProbe{header: http.Header{}}
	h.ServeHTTP(probe, r)
	switch probe.status {
	case http.StatusNotFound:
		w.Header().Del("Content-Length") // as http.Error does
		NotFound(errs).ServeHTTP(w, r)
	case http.StatusMethodNotAllowed:
		w.Header().Del("Content-Length")
		w.Header()["Allow"] = probe.header["Allow"]
		errs(w, r, http.StatusMethodNotAllowed, codeMethodNotAllowed, methodNotAllowedMsg)
	default:
		return false
	}
	return true
}

// refusalProbe takes the status and the headers of an answer and drops its body.
type refusalProbe struct {
	header http.Header
	status int
}

func (p *refusalProbe) Header() http.Header       { return p.header }
func (*refusalProbe) Write(b []byte) (int, error) { return len(b), nil }
func (p *refusalProbe) WriteHeader(status int)    { p.status = status }
