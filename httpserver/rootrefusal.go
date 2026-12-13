package httpserver

import (
	"crypto/sha256"
	"fmt"
	"io"
)

// refusalKind names a RootRefusalError; its text is the refusal's whole message.
type refusalKind int

const (
	refusalRootUnreadable       refusalKind = iota + 1 // the root file does not load
	refusalCandidateWithoutRoot                        // a candidate root file with no root file
	refusalCandidateUnreadable                         // state row 1
	refusalNotRoot                                     // rows 2 and 3: no candidate, x is not R
	refusalNotStaged                                   // row 4: x is not C
	refusalRootNotLive                                 // row 5: R is not G
	refusalNoProcedure                                 // row 6
	refusalMovedAside                                  // a commit write's fourth state, moved
	refusalNotMoved                                    // the same, the move did not take
)

var refusalText = map[refusalKind]string{
	refusalRootUnreadable:       "httpserver: the root file does not load",
	refusalCandidateWithoutRoot: "httpserver: a candidate root file has no root file beside it",
	refusalCandidateUnreadable:  "httpserver: the candidate root file does not load",
	refusalNotRoot:              "httpserver: no candidate root is staged and the fingerprint is not the live root's",
	refusalNotStaged:            "httpserver: the fingerprint is not the staged candidate root's",
	refusalRootNotLive:          "httpserver: the root file and the live generation name different roots",
	refusalNoProcedure:          "httpserver: the root file, the live generation and the candidate root disagree",
	refusalMovedAside:           "httpserver: a commit write found an unexpected key file and moved it aside",
	refusalNotMoved:             "httpserver: a commit write found an unexpected key file and could not move it aside; remove it by hand before the next call or start",
}

// RootRefusalError is a refusal by OpenCerts, Certs.StageRoot or Certs.ActivateRoot
// that names root fingerprints or key files. Read it with errors.As. Its
// message is fixed text naming the refusal and it formats as that text at
// every verb. The fingerprints are in its fields only, the key file names
// behind its File and Sibling methods, and the failure underneath behind
// Unwrap, so json.Marshal renders no path either, and a copy fmt reaches
// through a caller's unexported field prints the fingerprints but no name or
// cause. A zero fingerprint field is not part of this refusal.
type RootRefusalError struct {
	// Boxed: fmt walks a copy it cannot call Format on, such as one in a
	// caller's unexported field, and prints a pointer as an address where a
	// string or the cause's *fs.PathError would print the path.
	cause   *causeHolder
	file    *string
	sibling *string
	// RootFile is the root file's certificate fingerprint.
	RootFile [sha256.Size]byte
	// Live is the live generation's root fingerprint.
	Live [sha256.Size]byte
	// Candidate is the candidate root file's certificate fingerprint.
	Candidate [sha256.Size]byte
	// Given is the fingerprint passed to ActivateRoot.
	Given [sha256.Size]byte
	// Intended is the fingerprint a commit write meant to install.
	Intended [sha256.Size]byte
	// Found is the fingerprint a commit write's read-back found instead.
	Found [sha256.Size]byte
	kind  refusalKind
}

// Error is the refusal's fixed text.
func (e *RootRefusalError) Error() string {
	if s, ok := refusalText[e.kind]; ok {
		return s
	}
	return "httpserver: root refused"
}

// File is the key file, by its name in CertConfig.Dir, that does not load,
// or "" when the refusal names none.
func (e *RootRefusalError) File() string { return unboxName(e.file) }

// Sibling is the name in CertConfig.Dir the found file was moved to, or ""
// when no move took.
func (e *RootRefusalError) Sibling() string { return unboxName(e.sibling) }

// Unwrap returns the failure underneath, such as a *filesafe.WriteError, or
// both errors joined when a move aside did not take; nil for a state check.
func (e *RootRefusalError) Unwrap() error { return e.cause.unwrap() }

// Format writes Error at every verb, %#v included, so no key file name or
// cause reaches a log line through fmt. Its value receiver makes fmt call it
// for a copy too.
func (e RootRefusalError) Format(f fmt.State, _ rune) { //nolint:gocritic // hugeParam: a pointer receiver leaves a copy to fmt's field walk
	_, _ = io.WriteString(f, e.Error())
}

func unboxName(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

type causeHolder struct{ err error }

// holdCause boxes err, and returns nil for a nil error so Unwrap keeps
// answering nil.
func holdCause(err error) *causeHolder {
	if err == nil {
		return nil
	}
	return &causeHolder{err: err}
}

// unwrap returns the held error, and nil for no holder.
func (h *causeHolder) unwrap() error {
	if h == nil {
		return nil
	}
	return h.err
}
