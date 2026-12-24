package filesafe_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/cplieger/go/core/filesafe"
)

// Two processes may do this at the same time and none of the changes is lost.
func Example() {
	base, err := os.MkdirTemp("", "")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(base)

	dir, err := filesafe.Private(filepath.Join(base, "app", "state"))
	if err != nil {
		log.Fatal(err)
	}
	defer dir.Close()

	lock, err := dir.Lock(context.Background(), "visits.lock")
	if err != nil {
		log.Fatal(err)
	}
	defer lock.Close()

	if err := dir.Write("visits", []byte("1"), 0o600); err != nil {
		log.Fatal(err)
	}
	visits, err := dir.Read("visits", 1<<10)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(visits))
	// Output: 1
}
