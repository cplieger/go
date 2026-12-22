package filesafe_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cplieger/go/filesafe"
)

func ExampleTrust_CheckCustody() {
	base, _ := os.MkdirTemp("", "example")
	defer os.RemoveAll(base)
	tools := filepath.Join(base, "tools")
	_ = os.Mkdir(tools, 0o755)

	// leafIsRoot: tools is the tree being protected.
	fmt.Println("private:", filesafe.Trust{}.CheckCustody(tools, true))

	_ = os.Chmod(base, 0o757) // an ancestor anyone can write
	err := filesafe.Trust{}.CheckCustody(tools, true)
	if ce, ok := errors.AsType[*filesafe.CustodyError](err); ok {
		fmt.Println("refused:", ce.Kind, "by", ce.Principal)
	}
	// Output:
	// private: <nil>
	// refused: writer by everyone
}

func ExampleCheckDataDir() {
	base, _ := os.MkdirTemp("", "example")
	defer os.RemoveAll(base)

	// Reach on a data directory is a warning for the operator, never a refusal.
	shared := filepath.Join(base, "media")
	_ = os.Mkdir(shared, 0o755)
	_ = os.Chmod(shared, 0o755)
	reach, err := filesafe.CheckDataDir(shared)
	if err != nil {
		fmt.Println("refused:", err)
		return
	}
	if reach != nil {
		// The classes depend on the filesystem: a list's entries where it
		// keeps one (OpenZFS), the mode's group and other bits elsewhere.
		fmt.Println("warning, kind:", reach.Kind)
	}

	// A symlink at the name is still a refusal.
	link := filepath.Join(base, "link")
	_ = os.Symlink(shared, link)
	_, err = filesafe.CheckDataDir(link)
	fmt.Println("symlink:", errors.Is(err, filesafe.ErrSymlinkTarget))
	// Output:
	// warning, kind: directory
	// symlink: true
}
