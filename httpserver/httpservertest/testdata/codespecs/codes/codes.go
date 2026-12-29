// Package codes declares codes and a non-writer for the app fixture.
package codes

import (
	"github.com/cplieger/go/core/errcode"
	hs "github.com/cplieger/go/httpserver/v3"
)

const (
	Shared       errcode.Code = "shared_code"
	Unwritten    errcode.Code = "unwritten_code"
	prefix                    = "concat"
	Concatenated              = prefix + "_code"
)

// Register takes a code without answering it.
func Register(errcode.Code) {}

// Responder holds a func value that answers codes.
type Responder struct {
	Respond hs.ErrorResponder
}

// Spec is another package's struct with a code field.
type Spec struct {
	Code errcode.Code
}

// Row is another package's struct listing the codes it answers.
type Row struct {
	Codes []errcode.Code
}
