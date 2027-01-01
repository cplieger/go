package sealed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// movesIn makes the next write of a key file find that somebody has moved the file at from to
// the key's path since it was read, and answers how many writes there were.
func movesIn(t *testing.T, from string) *int {
	t.Helper()
	writes := new(int)
	real := writeFileInRoot
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if *writes++; *writes == 1 {
			if err := os.Rename(from, filepath.Join(root.Name(), name)); err != nil {
				t.Error(err)
			}
		}
		return real(ctx, root, name, data, opts...)
	})
	return writes
}

// keyFileIn writes a key file of its own and answers its path, its bytes and its key's id.
func keyFileIn(t *testing.T) (path string, data []byte, id string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "keys", "sealing.key")
	f, err := OpenKeyFile(t.Context(), path)
	if err == nil {
		err = f.Create(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	id = f.Sealer().KeyIDs().Current
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	return path, data, id
}

func wantAt(t *testing.T, path string, want []byte) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
		t.Errorf("the file that was moved in is gone: %v", err)
	}
}

// Somebody puts the right key file in its place while the app opens the wrong one. With mv
// that is the only copy.
func TestOpenKeyFile_whileAnotherIsMovedIn(t *testing.T) {
	path, _, _ := keyFileIn(t)
	right, data, id := keyFileIn(t)
	writes := movesIn(t, right)
	f, err := OpenKeyFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	wantAt(t, path, data)
	if got := f.Sealer().KeyIDs().Current; got != id || *writes != 2 {
		t.Errorf("the open holds key %s after %d writes, want that of the file that was moved in, %s, after 2", got, *writes, id)
	}
}

// An open gives up on a file that never stays, and writes over none of them.
func TestOpenKeyFile_whileTheFileNeverStays(t *testing.T) {
	path, _, _ := keyFileIn(t)
	real := writeFileInRoot
	var last []byte
	writes := 0
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		writes++
		var next string
		next, last, _ = keyFileAgain(t, real)
		if err := os.Rename(next, path); err != nil {
			t.Error(err)
		}
		return real(ctx, root, name, data, opts...)
	})
	if _, err := OpenKeyFile(t.Context(), path); !errors.Is(err, ErrKeyFileChanged) || writes != readTries {
		t.Errorf("OpenKeyFile = %v after %d tries, want ErrKeyFileChanged after %d", err, writes, readTries)
	}
	wantAt(t, path, last)
}

// keyFileAgain is keyFileIn inside a stubbed write.
func keyFileAgain(t *testing.T, real func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error)) (path string, data []byte, id string) {
	t.Helper()
	stub := writeFileInRoot
	writeFileInRoot = real
	defer func() { writeFileInRoot = stub }()
	return keyFileIn(t)
}

func TestCreate_whileTheKeyFileComesBack(t *testing.T) {
	right, data, _ := keyFileIn(t)
	path := filepath.Join(t.TempDir(), "keys", "sealing.key")
	f, err := OpenKeyFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	movesIn(t, right)
	if err := f.Create(t.Context()); !errors.Is(err, ErrKeyExists) {
		t.Errorf("Create = %v, want ErrKeyExists", err)
	}
	wantAt(t, path, data)
	if ids := f.Sealer().KeyIDs(); ids != (KeyIDs{}) {
		t.Errorf("a Create that made no file holds the key %+v", ids)
	}
}

func TestRotate_whileAnotherIsMovedIn(t *testing.T) {
	path, _, id := keyFileIn(t)
	right, data, _ := keyFileIn(t)
	f, err := OpenKeyFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	movesIn(t, right)
	if err := f.rotate(t.Context()); !errors.Is(err, ErrKeyFileChanged) {
		t.Errorf("rotate = %v, want ErrKeyFileChanged", err)
	}
	wantAt(t, path, data)
	if got := f.Sealer().KeyIDs(); got != (KeyIDs{Current: id}) {
		t.Errorf("after a rotation that wrote nothing: %+v, want the key from before, %s", got, id)
	}
}

// An app that waits for the right file asks which one lies there, and writes nothing.
func TestOpener_KeyIDs(t *testing.T) {
	path, _, id := keyFileIn(t)
	stubWriteFile(t, func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
		t.Error("a look at the key file writes")
		return filesafe.Result{}, errors.New("no write")
	})
	o, err := OpenKeyFileReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if got := o.KeyIDs(); got != (KeyIDs{Current: id}) {
		t.Errorf("KeyIDs = %+v, want %s", got, id)
	}
	if got := (*Opener)(nil).KeyIDs(); got != (KeyIDs{}) {
		t.Errorf("KeyIDs of no Opener = %+v", got)
	}
}

// A Create that is tried again and meets another file gives its lease back, so that file can
// be opened.
func TestCreate_againWhileTheKeyFileComesBack(t *testing.T) {
	right, data, id := keyFileIn(t)
	path := filepath.Join(t.TempDir(), "keys", "sealing.key")
	f, err := OpenKeyFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	write := writeFileInRoot
	writeFileInRoot = func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		res, err := write(ctx, root, name, data, opts...)
		res.Durable = false
		return res, err
	}
	t.Cleanup(func() { writeFileInRoot = write })
	if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("the first Create = %v, want ErrNotDurable", err)
	}
	writeFileInRoot = write
	movesIn(t, right)
	if err := f.Create(t.Context()); !errors.Is(err, ErrKeyExists) || !errors.Is(err, ErrKeyFileChanged) {
		t.Errorf("Create tried again = %v, want ErrKeyExists and ErrKeyFileChanged", err)
	}
	wantAt(t, path, data)
	soon, end := context.WithTimeout(t.Context(), 5*time.Second)
	defer end()
	next, err := OpenKeyFile(soon, path)
	if err != nil {
		t.Fatalf("the file that was moved in does not open: %v", err)
	}
	defer func() { _ = next.Close() }()
	if got := next.Sealer().KeyIDs().Current; got != id {
		t.Errorf("it holds key %s, want %s", got, id)
	}
}
