// Package silent gives up on a folder that no longer answers. A call to a network share that
// is gone ends for nobody: neither the end of a context nor closing the file reaches it.
package silent

import (
	"context"
	"errors"
	"time"
)

// Err says that a call was given up.
var Err = errors.New("sqlitestore: the folder does not answer")

// Look is how long one look into a folder may take, and Piece how long 1 MB may take to
// come from it, which a slow line manages too. A NAS may have to wake its disks first. A test sets them.
var (
	Look  = time.Minute
	Piece = 2 * time.Minute
)

// Grace is how long work has to end by itself once its context is over.
var Grace = 3 * time.Second

// Let runs do for as long as it takes. When the context ends, do has a moment to end by
// itself, and is left to itself then, as in [Call]. A panic of do is the caller's.
func Let[T any](ctx context.Context, do func() (T, error)) (T, error) {
	type answer struct {
		v     T
		err   error
		panic any
	}
	c := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			a.panic = recover()
			c <- a
		}()
		a.v, a.err = do()
	}()
	var over <-chan time.Time
	for ended := ctx.Done(); ; {
		select {
		case a := <-c:
			if a.panic != nil {
				panic(a.panic)
			}
			return a.v, a.err
		case <-ended:
			ended, over = nil, time.After(Grace)
		case <-over:
			var none T
			return none, ctx.Err()
		}
	}
}

// Call runs do, and leaves it to itself after a while or when the context ends. It goes on
// then for as long as the folder is silent, so do changes nothing that anybody uses after an
// error.
func Call[T any](ctx context.Context, limit time.Duration, do func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	c := make(chan answer, 1)
	go func() {
		v, err := do()
		c <- answer{v, err}
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	var none T
	select {
	case a := <-c:
		return a.v, a.err
	case <-t.C:
		return none, Err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}
