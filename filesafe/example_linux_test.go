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
