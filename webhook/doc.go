// Package webhook sends one message to a chat, a phone service or a program of
// your own, as one web request described by a template file.
//
// A template is a JSON file: the fields a person fills in, and the request they
// fill. The package knows no service by name, so a new service is a new file.
// [Load] reads the files that come with the package, those the app brings, and those
// of a folder of whoever runs it. [Template.Check] judges what a person typed,
// [Template.Preview] shows what would be sent, and [Sender.Send] sends it once and
// says what came of it.
//
// It stores nothing, logs nothing and never tries again: those are the caller's.
package webhook
