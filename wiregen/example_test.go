package wiregen_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/basic"
	"github.com/cplieger/go/wiregen/v3/testdata/hosttable"
)

func Example() {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[basic.Address]()}
	r.Events = []wiregen.Event{
		r.event("addr", "Address"),
	}

	ts, err := r.typesFile(context.Background())
	if err != nil {
		fmt.Println("generate:", err)
		return
	}
	fmt.Println(ts != "")
	// Output:
	// true
}

// An app's generator derives its httpwire table and hands it to the
// registry, which writes the client and the document the binder starts
// from.
func Example_table() {
	d, err := httpwire.Derive(hosttable.Table(), nil)
	if err != nil {
		fmt.Println("derive:", err)
		return
	}
	dir, err := os.MkdirTemp("", "wiregen-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	docPath := filepath.Join(dir, "openapi.gen.json")
	pages := wiregen.WithReferenceFiles(filepath.Join(dir, "api-reference.html"), filepath.Join(dir, "api-reference.md"))
	r := wiregen.Registry{
		Table:   d,
		OpenAPI: wiregen.OpenAPIInfo{Title: "Host", Version: "1.0.0"},
	}
	web := filepath.Join(dir, "web")
	if err := r.Generate(context.Background(), wiregen.WithTSDir(web), wiregen.WithOpenAPIFiles(docPath), pages); err != nil {
		fmt.Println("generate:", err)
		return
	}
	doc, err := os.ReadFile(docPath)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("document written:", len(doc) > 0)
	files, err := os.ReadDir(web)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, f := range files {
		fmt.Println(f.Name())
	}
	// Output:
	// document written: true
	// client.gen.ts
	// decoders.gen.ts
	// events.gen.ts
	// types.gen.ts
	// validators.gen.ts
	// wiregen-manifest.json
}
