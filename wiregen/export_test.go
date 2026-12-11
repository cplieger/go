package wiregen

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// The suite generates from the same fixture packages hundreds of times, and
// a load runs the go command: reusing a load per root set and target keeps
// the race run inside go test's default timeout. Only the last loadsKept
// loads stay, because every kept load holds a type-checked package graph and
// keeping all of them ran a Windows runner's race binary out of memory. An
// unset GOOS or GOARCH is the test binary's own, so a test pinning that
// target shares the default load. A cancelled context still loads, so the
// cancellation tests see the real error.
const loadsKept = 8

// loadUncached is the loader the cache wraps, for a test that must run a
// load itself.
var loadUncached func(context.Context, []string) ([]*packages.Package, error)

func init() {
	type kept struct {
		load func() ([]*packages.Package, error)
		key  string
	}
	load := loadPackages
	loadUncached = load
	var mu sync.Mutex
	var recent []kept // the most recently used last
	loadPackages = func(ctx context.Context, paths []string) ([]*packages.Package, error) {
		if ctx.Err() != nil {
			return load(ctx, paths)
		}
		key := cmp.Or(os.Getenv("GOOS"), runtime.GOOS) + "/" + cmp.Or(os.Getenv("GOARCH"), runtime.GOARCH) + "\x00" + strings.Join(paths, "\x00")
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

// RenderFile renders one generated file in memory, exactly as Generate would
// write it: role is types, decoders, validators, events, constants, client,
// arbitraries or openapi. The TS directory defaults to ".", the arbitraries
// file is always rendered and the openapi role writes "openapi.json"; opts
// override all three.
func RenderFile(ctx context.Context, r *Registry, role string, opts ...Option) (string, error) {
	defaults := []Option{WithTSDir("."), WithArbitraries(true)}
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

// TypeAt is t moved to pkgPath, still carrying t's Go type: a test copying a
// compiled fixture package's source into a package of its own names the copy
// with it, and Generate calls the compiled type's Values and Cases.
func TypeAt(t Type, pkgPath string) Type {
	t.PkgPath = pkgPath
	return t
}
