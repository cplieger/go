package httpserver

import (
	"crypto/sha256"
	"fmt"
	"io"
	"strconv"
)

// RootRefusalReason names which refusal a [RootRefusalError] is, so an app
// words it for its operator by switching on [RootRefusalError.Reason] rather
// than matching its text. The set only grows: a release may add a reason, and
// never removes or renumbers one, so an exhaustive switch learns of a new one
// at the bump.
type RootRefusalReason int

// The reasons a root refusal carries.
const (
	// RootFileUnreadable: the root file does not load.
	RootFileUnreadable RootRefusalReason = iota + 1
	// RootCandidateWithoutRoot: a candidate root file sits with no root file
	// beside it.
	RootCandidateWithoutRoot
	// RootCandidateUnreadable: the candidate root file does not load.
	RootCandidateUnreadable
	// RootFingerprintUnknown: no candidate root is staged, and the fingerprint
	// given is not the live root's.
	RootFingerprintUnknown
	// RootFingerprintNotStaged: the fingerprint given is not the staged
	// candidate root's.
	RootFingerprintNotStaged
	// RootFileNotLive: the root file and the live generation name different
	// roots.
	RootFileNotLive
	// RootStatesDisagree: the root file, the live generation and the
	// candidate root all disagree.
	RootStatesDisagree
	// RootKeyFileMovedAside: a commit found an unexpected key file and moved
	// it aside, to the name [RootRefusalError.Sibling] gives.
	RootKeyFileMovedAside
	// RootKeyFileNotMoved: a commit found an unexpected key file and could not
	// move it aside or confirm the move, so a file still at its name is
	// removed by hand before the next call or start.
	RootKeyFileNotMoved
)

var rootRefusalNames = [...]string{
	RootFileUnreadable:       "root_file_unreadable",
	RootCandidateWithoutRoot: "candidate_without_root",
	RootCandidateUnreadable:  "candidate_unreadable",
	RootFingerprintUnknown:   "fingerprint_unknown",
	RootFingerprintNotStaged: "fingerprint_not_staged",
	RootFileNotLive:          "root_file_not_live",
	RootStatesDisagree:       "states_disagree",
	RootKeyFileMovedAside:    "key_file_moved_aside",
	RootKeyFileNotMoved:      "key_file_not_moved",
}

// String returns the reason's fixed snake_case name, for a log field, or
// RootRefusalReason(n) for a value outside the constants.
func (r RootRefusalReason) String() string {
	if r >= RootFileUnreadable && int(r) < len(rootRefusalNames) {
		return rootRefusalNames[r]
	}
	return "RootRefusalReason(" + strconv.Itoa(int(r)) + ")"
}

var rootRefusalText = map[RootRefusalReason]string{
	RootFileUnreadable:       "httpserver: the root file does not load",
	RootCandidateWithoutRoot: "httpserver: a candidate root file has no root file beside it",
	RootCandidateUnreadable:  "httpserver: the candidate root file does not load",
	RootFingerprintUnknown:   "httpserver: no candidate root is staged and the fingerprint is not the live root's",
	RootFingerprintNotStaged: "httpserver: the fingerprint is not the staged candidate root's",
	RootFileNotLive:          "httpserver: the root file and the live generation name different roots",
	RootStatesDisagree:       "httpserver: the root file, the live generation and the candidate root disagree",
	RootKeyFileMovedAside:    "httpserver: a commit write found an unexpected key file and moved it aside",
	RootKeyFileNotMoved:      "httpserver: a commit write found an unexpected key file and could not move it aside; remove it by hand before the next call or start",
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
	Found  [sha256.Size]byte
	reason RootRefusalReason
}

// Reason is which refusal this is. Every RootRefusalError that OpenCerts,
// Certs.StageRoot and Certs.ActivateRoot return carries one of the constants.
func (e *RootRefusalError) Reason() RootRefusalReason { return e.reason }

// Error is the refusal's fixed text.
func (e *RootRefusalError) Error() string {
	if s, ok := rootRefusalText[e.reason]; ok {
		return s
	}
	return "httpserver: root refused"
}

// File is the key file, by its name in CertConfig.Dir, that does not load,
// or "" when the refusal names none.
func (e *RootRefusalError) File() string { return unboxName(e.file) }

// Sibling is the name in CertConfig.Dir the found file was moved to, or ""
// when no move took or none was confirmed.
func (e *RootRefusalError) Sibling() string { return unboxName(e.sibling) }

// Unwrap returns the failure underneath, nil for a state check. A commit
// refusal carries the write's *filesafe.WriteError and whichever read-back,
// move or sync errors occurred; errors.Is and errors.As reach each one.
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

// causeHolder keeps its error behind a second pointer: a bad verb such as %s
// makes fmt print the holder from depth 0, which would print an error held by
// value field by field.
type causeHolder struct{ err *error }

// holdCause boxes err, and returns nil for a nil error so Unwrap keeps
// answering nil.
func holdCause(err error) *causeHolder {
	if err == nil {
		return nil
	}
	return &causeHolder{err: &err}
}

// unwrap returns the held error, and nil for no holder.
func (h *causeHolder) unwrap() error {
	if h == nil {
		return nil
	}
	return *h.err
}
