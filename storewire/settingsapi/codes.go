package settingsapi

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
)

// The codes of these calls, beside httpwire's own and those of the store.
const (
	// CodeOtherFile: the file is from another app, or is no file of settings.
	CodeOtherFile errcode.Code = "settings_file_foreign"
	// CodeNewerFile: a newer version of the app has written the file.
	CodeNewerFile errcode.Code = "settings_file_newer"
	// CodeOldFile: a step that the file has gone through reads differently in this
	// version.
	CodeOldFile errcode.Code = "settings_file_too_old"
	// CodeRuleFile: something in the file breaks a rule of the app's tables, such as one
	// that is newer than the file.
	CodeRuleFile errcode.Code = "settings_file_breaks_rule"
	// CodeDeletes: a check warns that the save would delete something by this field. It
	// refuses nothing.
	CodeDeletes errcode.Code = "save_deletes"
	// CodeRightMissing: the call would read, change or delete something for which the
	// caller lacks a right. The reason names it.
	CodeRightMissing errcode.Code = "right_missing"
	// CodeNoKey: a save has a secret, and the app runs without a key it can use, so it cannot
	// seal it: its key file is missing, does not open, or has a key that is not the store's.
	CodeNoKey errcode.Code = "secret_without_key"
)

// codeSpecs are the codes [Adapter] brings into the table.
func codeSpecs() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{
		CodeOtherFile: {
			Status: http.StatusUnprocessableEntity, NoEffect: true,
			Remediation: "Choose a file of settings that this app has written.",
		},
		CodeNewerFile: {
			Status: http.StatusUnprocessableEntity, NoEffect: true,
			Remediation: "Update this app to the version that has written the file, or to a newer one. Then bring the file in.",
		},
		CodeOldFile: {
			Status: http.StatusUnprocessableEntity, NoEffect: true,
			Remediation: "Bring the file into a version of this app that can still read it, and take it away from there as a new file.",
		},
		CodeRuleFile: {
			Status: http.StatusUnprocessableEntity, NoEffect: true,
			Remediation: "Change what breaks the rule in the app that has written the file, and take a new file from there.",
		},
		CodeRightMissing: {
			Status: http.StatusForbidden, NoEffect: true,
			Remediation: "Use a key that has the right which the message names, or make the call as somebody who has it. An owner can give it.",
		},
		CodeNoKey: {
			Status: http.StatusServiceUnavailable, NoEffect: true,
			Remediation: "The app runs without a key it can use, so it keeps no password. Put its key file right and start it again, or begin with a new key when the file is lost for good. A change that brings no new password can be saved now.",
		},
		CodeDeletes: {
			Finding:     true,
			Remediation: "The save would delete something by this field. Where the app knows how much, count says it, and oldest_at how old the oldest of it is. Send the save only when that is meant.",
		},
		settings.FieldOpenSecret: {
			Status: http.StatusUnprocessableEntity, NoEffect: true,
			Remediation: "Leave this entry out: its name is that of a secret, and it would stand in every backup as plain text.",
		},
	}
}

// rightReasons says that right_missing names a right of the app's.
var rightReasons = map[errcode.Code]httpwire.ReasonSet{CodeRightMissing: {Open: true}}

func reasonsOf(codes []errcode.Code) map[errcode.Code]httpwire.ReasonSet {
	if !slices.Contains(codes, CodeRightMissing) {
		return nil
	}
	return rightReasons
}

func rightMissing(why, right string) *httpwire.Error {
	e := &httpwire.Error{Code: CodeRightMissing, Message: why + strconv.Quote(right)}
	if len(right) <= 64 && errcode.Code(right).Valid() { // what a reason can be
		e.Reason = right
	}
	return e
}

// Owner answers the errors of [settings], for the Owners of a call of the app's
// own that saves, tries or reads a section. An [errcode.FieldErrors] of the
// store has no code here, since only the call knows where the section stands in
// its body. Each code says that nothing was saved. So after a save that has landed, answer with
// a code of your own: the error of [settings.OpenSealed] is one of these while there is no key.
func Owner() *httpwire.Owner {
	return &httpwire.Owner{
		Name: "settings",
		Sentinels: map[string]error{
			"ErrStale": settings.ErrStale, "ErrOtherForm": settings.ErrOtherForm,
			"ErrDoesNotOpen": settings.ErrDoesNotOpen, "ErrConfig": settings.ErrConfig,
			"ErrNoKey": sealed.ErrNoKey,
		},
		Codes: []httpwire.OwnerCode{
			{Err: settings.ErrStale, Code: httpwire.CodeStaleVersion},
			{Err: settings.ErrOtherForm, Code: CodeOtherFile},
			{Err: sealed.ErrNoKey, Code: CodeNoKey},
		},
		Outside: map[string]string{
			"ErrDoesNotOpen": "the app meets it when it opens a secret of its own rows, and says which one has to be typed again; without a key it is ErrNoKey as well",
			"ErrConfig":      "the program describes its sections wrongly, which is its developer's mistake",
		},
	}
}
