// Command apiversion holds the version of an API's document to what changed
// since the last stable release:
//
//	apiversion released.json openapi.json
//
// It exits 1 when the version is too low, naming each change, and 2 when a
// document cannot be read. A released document from before version numbers
// holds nothing to compare with, so it exits 0 and says so.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/cplieger/go/wiregen/v3/apiversion"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errOut io.Writer) int {
	if len(args) != 2 {
		_, _ = fmt.Fprintln(errOut, "usage: apiversion <released document> <document>")
		return 2
	}
	docs := make([][]byte, 2)
	for i, name := range args {
		b, err := os.ReadFile(name) //nolint:gosec,nolintlint // the command reads the two files it is called with
		if err != nil {
			_, _ = fmt.Fprintln(errOut, "apiversion:", err)
			return 2
		}
		docs[i] = b
	}
	err := apiversion.Check(docs[0], docs[1])
	switch {
	case errors.Is(err, apiversion.ErrInput):
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	case errors.Is(err, apiversion.ErrNoVersion):
		_, _ = fmt.Fprintln(out, "Nothing to compare:", err)
		return 0
	case err != nil:
		_, _ = fmt.Fprintln(errOut, err)
		return 1
	}
	_, _ = fmt.Fprintln(out, "The version is high enough for every change this check can see. Raise the first number yourself when:")
	for _, u := range apiversion.Unseen() {
		_, _ = fmt.Fprintln(out, "- "+u)
	}
	return 0
}
