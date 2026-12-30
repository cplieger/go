package settingsapi

import (
	"net/http"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
)

// The codes of these calls, beside httpwire's own and those of the store.
const (
	// CodeOtherFile: the file is from another app, or is no file of settings.
	CodeOtherFile errcode.Code = "settings_file_foreign"
	// CodeNewerFile: a newer version of the app has written the file.
	CodeNewerFile errcode.Code = "settings_file_newer"
	// CodeOldFile: the version that has written the file is one whose steps this
	// one no longer has.
	CodeOldFile errcode.Code = "settings_file_too_old"
	// CodeRightMissing: a file of settings holds something for which the caller
	// lacks a right.
	CodeRightMissing errcode.Code = "right_missing"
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
			Remediation: "Bring the file into a version of the app between the two, and take it away from there as a new file.",
		},
		CodeRightMissing: {
			Status: http.StatusForbidden, NoEffect: true,
			Remediation: "Ask an administrator for the right that the message names.",
		},
		settings.FieldOpenSecret: {
			Status: http.StatusUnprocessableEntity, NoEffect: true,
			Remediation: "Leave this entry out: its name is that of a secret, and it would stand in every backup as plain text.",
		},
	}
}

// Owner answers the errors of [settings], for the Owners of a call of the app's
// own that saves, tries or reads a section. An [errcode.FieldErrors] of the
// store has no code here, since only the call knows where the section stands in
// its body.
func Owner() *httpwire.Owner {
	return &httpwire.Owner{
		Name: "settings",
		Sentinels: map[string]error{
			"ErrStale": settings.ErrStale, "ErrOtherForm": settings.ErrOtherForm,
			"ErrDoesNotOpen": settings.ErrDoesNotOpen, "ErrConfig": settings.ErrConfig,
		},
		Codes: []httpwire.OwnerCode{
			{Err: settings.ErrStale, Code: httpwire.CodeStaleVersion},
			{Err: settings.ErrOtherForm, Code: CodeOtherFile},
		},
		Outside: map[string]string{
			"ErrDoesNotOpen": "the app meets it when it opens a secret of its own rows, and says which one has to be typed again",
			"ErrConfig":      "the program describes its sections wrongly, which is its developer's mistake",
		},
	}
}
