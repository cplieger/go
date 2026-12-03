package wiregen

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// The suite generates from the same fixture packages hundreds of times, and
// a load runs the go command: reusing a load per root set and target keeps
// the race run inside go test's default timeout. Only the last loadsKept
// loads stay, because every kept load holds a type-checked package graph and
// keeping all of them ran a Windows runner's race binary out of memory. The
// tests run serially, so nearly every reuse is of a recent load. A cancelled
// context still loads, so the cancellation tests see the real error.
const loadsKept = 8

func init() {
	type kept struct {
		load func() ([]*packages.Package, error)
		key  string
	}
	load := loadPackages
	var mu sync.Mutex
	var recent []kept // the most recently used last
	loadPackages = func(ctx context.Context, paths []string) ([]*packages.Package, error) {
		if ctx.Err() != nil {
			return load(ctx, paths)
		}
		key := os.Getenv("GOOS") + "/" + os.Getenv("GOARCH") + "\x00" + strings.Join(paths, "\x00")
		mu.Lock()
		i := slices.IndexFunc(recent, func(k kept) bool { return k.key == key })
		var k kept
		if i >= 0 {
			k = recent[i]
			recent = slices.Delete(recent, i, i+1)
		} else {
			k = kept{key: key, load: sync.OnceValues(func() ([]*packages.Package, error) { return load(context.Background(), paths) })}
			if len(recent) == loadsKept {
				recent = slices.Delete(recent, 0, 1)
			}
		}
		recent = append(recent, k)
		mu.Unlock()
		return k.load()
	}
}

// CheckBetween is Check with between run after the render and before the
// comparison with the files on disk.
func CheckBetween(ctx context.Context, r *Registry, between func(), opts ...Option) ([]Drift, error) {
	g, files, err := r.render(ctx, opts)
	if err != nil {
		return nil, err
	}
	between()
	return g.drift(ctx, files)
}

// RenderFile renders one generated file in memory, exactly as Generate would
// write it: role is types, decoders, validators, events, constants, client,
// arbitraries or openapi. The TS directory defaults to ".", the arbitraries
// file is always rendered and the openapi role writes "openapi.json"; opts
// override all three.
func RenderFile(ctx context.Context, r *Registry, role string, opts ...Option) (string, error) {
	defaults := []Option{WithTSDir("."), WithArbitrariesFile("arbitraries.gen.ts")}
	if role == "openapi" {
		defaults = append(defaults, WithOpenAPIFiles("openapi.json"))
	}
	_, files, err := r.render(ctx, append(defaults, opts...))
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.role == role {
			return f.content, nil
		}
	}
	return "", fmt.Errorf("no %s file rendered", role)
}
