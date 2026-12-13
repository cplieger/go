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
// every verb; the fingerprints and names are in its fields only. A zero
// fingerprint field is not part of this refusal.
type RootRefusalError struct {
	// Err is the failure underneath, such as a *filesafe.WriteError, or both
	// errors joined when a move aside did not take; nil for a state check.
	Err error
	// File is the key file, by its name in CertConfig.Dir, that does not load.
	File string
	// Sibling is the name in CertConfig.Dir the found file was moved to.
	Sibling string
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

// Unwrap returns Err.
func (e *RootRefusalError) Unwrap() error { return e.Err }

// Format writes Error at every verb, %#v included, so no field reaches a log
// line through fmt.
func (e *RootRefusalError) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, e.Error()) }
