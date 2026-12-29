package sealed_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/cplieger/go/core/sealed"
)

func ExampleSealer_Seal() {
	const sessionPurpose sealed.Purpose = "example/session"
	s := sealed.NewEphemeral() // an app's key file Sealer in production

	payload := []byte("session 42")
	cookie, err := s.Seal(sessionPurpose, payload, 15*time.Minute)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(cookie) == sealed.ExpiringLen(len(payload)))

	// After 15 minutes Open answers ErrExpired.
	got, current, err := s.Open(sessionPurpose, cookie)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(got), current)

	_, _, err = s.Open("example/other", cookie)
	fmt.Println(errors.Is(err, sealed.ErrInvalid))
	// Output:
	// true
	// session 42 true
	// true
}

func ExampleOpenKeyFile() {
	dir, err := os.MkdirTemp("", "sealed-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	keyPath := filepath.Join(dir, "keys", "sealing.key") // the app's KEY_PATH

	const tokenPurpose sealed.Purpose = "example/github-token"
	ctx := context.Background()
	keys, err := sealed.OpenKeyFile(ctx, keyPath)
	if err != nil {
		// ErrUnsafeKeyFile, ErrKeyFileFormat, ErrKeyFileInUse: the app's key
		// outage, never a reason to create a new key.
		log.Fatal(err)
	}
	defer keys.Close() // last, after the stores that use its Sealer
	s := keys.Sealer() // handed to every store now

	_, err = s.SealAtRest(tokenPurpose, []byte("example token"))
	fmt.Println(errors.Is(err, sealed.ErrNoKey))
	if s.KeyIDs().Current == "" { // and the app's store holds no sealed value
		if err := keys.Create(ctx); err != nil {
			log.Fatal(err)
		}
	}

	stored, err := s.SealAtRest(tokenPurpose, []byte("example token"))
	if err != nil {
		log.Fatal(err)
	}
	token, current, err := s.OpenAtRest(tokenPurpose, stored)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(token), current)
	// Output:
	// true
	// example token true
}

func ExampleRunRotateKey() {
	dir, err := os.MkdirTemp("", "sealed-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctx := context.Background()
	// A one-second bound, so the retire below waits it out. An app passes
	// its longest Seal ttl from its configuration, the same in the offline
	// command and the running app, or no WithLongestTTL when it seals no
	// expiring value.
	keys, err := sealed.OpenKeyFile(ctx, filepath.Join(dir, "keys", "sealing.key"), sealed.WithLongestTTL(time.Second))
	if err != nil {
		log.Fatal(err)
	}
	defer keys.Close()
	if err := keys.Create(ctx); err != nil {
		log.Fatal(err)
	}
	s := keys.Sealer()
	old, err := s.SealAtRest(storePurpose, []byte("example token"))
	if err != nil {
		log.Fatal(err)
	}
	store := &tokenStore{tokens: []string{old}}

	// The host command's rotate-key, run with the app stopped. It prints its
	// progress to the first writer and a refusal to the second.
	rotate := sealed.RotateInput{KeyFile: keys, Hooks: map[string]sealed.ResealHook{"example.tokens": store.hook()}}
	fmt.Println("rotate-key:", sealed.RunRotateKey(ctx, rotate, nil, io.Discard, os.Stderr))
	_, current, err := s.OpenAtRest(storePurpose, store.tokens[0])
	fmt.Println("current:", current, err)

	// The running app's admin retire-key, with the holder's count under the
	// name its hook has.
	retire := sealed.RetireInput{
		KeyFile: keys,
		Pending: map[string]sealed.PendingCount{"example.tokens": store.count},
	}
	_, err = sealed.RetireKey(ctx, retire)
	refusal, ok := errors.AsType[*sealed.RetireRefusalError](err)
	if !ok {
		log.Fatal(err)
	}
	fmt.Println("refused:", refusal.Code())
	time.Sleep(time.Until(refusal.NotBefore)) // the operator runs it again later

	report, err := sealed.RetireKey(ctx, retire)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("retired:", report.Retired != "", s.KeyIDs().Previous == "")
	_, _, err = s.OpenAtRest(storePurpose, old)
	fmt.Println(errors.Is(err, sealed.ErrInvalid))
	// Output:
	// rotate-key: 0
	// current: true <nil>
	// refused: key_retire_wait
	// retired: true true
	// true
}

// A library handed the key file's Sealer, such as a page cursor sealer,
// derives its own under a label its package declares, once, even before the
// key exists: the derived Sealer follows the key file's key and its close.
func ExampleSealer_Derive() {
	dir, err := os.MkdirTemp("", "sealed-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctx := context.Background()
	keys, err := sealed.OpenKeyFile(ctx, filepath.Join(dir, "sealing.key"))
	if err != nil {
		log.Fatal(err)
	}
	const cursorLabel sealed.Label = "example/cursor"
	const cursorPurpose sealed.Purpose = "example/page"
	cursors := keys.Sealer().Derive(cursorLabel)
	_, err = cursors.Seal(cursorPurpose, []byte("page 2"), time.Hour)
	fmt.Println(errors.Is(err, sealed.ErrNoKey))

	if err := keys.Create(ctx); err != nil {
		log.Fatal(err)
	}
	cursor, err := cursors.Seal(cursorPurpose, []byte("page 2"), time.Hour)
	if err != nil {
		log.Fatal(err)
	}
	p, _, err := cursors.Open(cursorPurpose, cursor)
	fmt.Println(string(p), err)

	// rotate-key, run with the app stopped, invalidates every cursor.
	store := &tokenStore{}
	in := sealed.RotateInput{KeyFile: keys, Hooks: map[string]sealed.ResealHook{"example.tokens": store.hook()}}
	if code := sealed.RunRotateKey(ctx, in, nil, io.Discard, os.Stderr); code != 0 {
		log.Fatal("rotate-key exit ", code)
	}
	_, _, err = cursors.Open(cursorPurpose, cursor)
	fmt.Println(errors.Is(err, sealed.ErrInvalid))

	if err := keys.Close(); err != nil {
		log.Fatal(err)
	}
	_, err = cursors.Seal(cursorPurpose, []byte("page 2"), time.Hour)
	fmt.Println(errors.Is(err, sealed.ErrNoKey))
	// Output:
	// true
	// page 2 <nil>
	// true
	// true
}

const storePurpose sealed.Purpose = "example/stored-token"

// tokenStore is one holder of the key file: an app store whose tokens are
// SealAtRest values on the key file's own Sealer.
type tokenStore struct{ tokens []string }

func (st *tokenStore) hook() sealed.ResealHook {
	return sealed.ResealHook{Pending: st.pending, Reseal: st.reseal}
}

func (st *tokenStore) pending(_ context.Context, in sealed.ResealInput) (sealed.ResealPending, error) {
	var p sealed.ResealPending
	for i, v := range st.tokens {
		_, current, err := in.Sealer.OpenAtRest(storePurpose, v)
		switch {
		case err != nil:
			p.Unopenable = append(p.Unopenable, "token "+strconv.Itoa(i))
		case !current:
			p.Stale++
		}
	}
	return p, nil
}

func (st *tokenStore) reseal(_ context.Context, in sealed.ResealInput) (int, error) {
	n := 0
	for i, v := range st.tokens {
		token, current, err := in.Sealer.OpenAtRest(storePurpose, v)
		if err != nil || current {
			continue
		}
		if st.tokens[i], err = in.Sealer.SealAtRest(storePurpose, token); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (st *tokenStore) count(ctx context.Context, in sealed.ResealInput) (int, error) {
	p, err := st.pending(ctx, in)
	return p.Stale, err
}
