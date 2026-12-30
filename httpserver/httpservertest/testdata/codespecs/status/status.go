// Package status writes codes at statuses for CheckCodeSpecs' status check.
package status

import (
	"net/http"

	"github.com/cplieger/go/core/errcode"
	hs "github.com/cplieger/go/httpserver/v3"
)

// refuse is shaped like WriteError: its int sits right before the code.
func refuse(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
	hs.WriteError(w, r, status, code, msg)
}

// later takes its status after the code, so it is not status-checked.
func later(_ http.ResponseWriter, _ errcode.Code, _ int) {}

// several takes its codes variadically, so none is status-checked.
func several(_ int, _ ...errcode.Code) {}

// wait takes seconds before the code, which are no status.
func wait(_ http.ResponseWriter, seconds int, code errcode.Code) { _, _ = seconds, code }

// slots takes a number before the code that no status can be.
func slots(_ http.ResponseWriter, n int, code errcode.Code) { _, _ = n, code }

// short names its status sc.
func short(w http.ResponseWriter, r *http.Request, sc int, code errcode.Code) {
	hs.WriteError(w, r, sc, code, "m")
}

func serve(w http.ResponseWriter, r *http.Request, status int) {
	hs.WriteError(w, r, http.StatusNotFound, "matched_code", "m")
	refuse(w, r, http.StatusConflict, "wrapped_code", "m")
	hs.WriteError(w, r, http.StatusBadRequest, "split_code", "m")
	hs.WriteError(w, r, http.StatusUnprocessableEntity, "split_code", "m")
	hs.WriteError(w, r, status, "variable_code", "m")
	hs.WriteError(w, r, http.StatusTeapot, "unset_code", "m")
	later(w, "after_code", http.StatusTeapot)
	several(http.StatusTeapot, "variadic_code")
	wait(w, 120, "wait_code")
	slots(w, 30, "slots_code")
	short(w, r, http.StatusUnprocessableEntity, "short_code")
}

var _ = serve
