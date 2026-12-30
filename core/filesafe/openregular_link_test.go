package filesafe_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// tree makes files, and links where a value begins with "-> ", below a new folder.
func tree(t *testing.T, entries ...[2]string) string {
	t.Helper()
	dir := t.TempDir()
	for _, e := range entries {
		p := filepath.Join(dir, e[0])
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		var err error
		if to, link := strings.CutPrefix(e[1], "-> "); link {
			err = os.Symlink(to, p)
		} else {
			err = os.WriteFile(p, []byte(e[1]), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The folders are those of certbot (live and archive) and of a mounted Kubernetes secret.
func TestOpenRegular_links(t *testing.T) {
	t.Parallel()
	certbot := [2]string{"live/home/privkey.pem", "-> ../../archive/home/privkey7.pem"}
	kube := [][2]string{{"..data", "-> ..2026_12_30"}, {"key", "-> ..data/key"}}
	for name, c := range map[string]struct {
		entries [][2]string
		path    string
		target  string // where a broken link leads, "" when the file opens
	}{
		"certbot, the whole folder": {[][2]string{certbot, {"archive/home/privkey7.pem", "the key"}}, certbot[0], ""},
		"certbot, only live":        {[][2]string{certbot}, certbot[0], "archive"},
		"certbot, an old key":       {[][2]string{certbot, {"archive/home/privkey8.pem", "x"}}, certbot[0], "archive/home/privkey7.pem"},
		"certbot, live is a link itself": {
			[][2]string{{"a/b/home/privkey.pem", "-> ../../archive/home/privkey7.pem"}, {"live", "-> a/b"}}, "live/home/privkey.pem", "a/archive",
		},
		"Kubernetes":                     {append(kube, [2]string{"..2026_12_30/key", "the key"}), "key", ""},
		"Kubernetes, the key is gone":    {append(kube, [2]string{"..2026_12_30/other", "x"}), "key", "..2026_12_30/key"},
		"Kubernetes, the folder is gone": {kube, "key", "..2026_12_30"},
		"Kubernetes, by the inner link":  {kube, "..data/key", "..2026_12_30"},
		".. behind a link":               {[][2]string{{"key", "-> jump/../missing"}, {"jump", "-> a/b"}, {"a/b/x", "x"}}, "key", "a/missing"},
		"a plain file":                   {[][2]string{{"key", "the key"}}, "key", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := tree(t, c.entries...)
			where, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			f, fi, err := filesafe.OpenRegular(filepath.Join(dir, c.path))
			if c.target == "" {
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = f.Close() }()
				if b, err := io.ReadAll(f); err != nil || string(b) != "the key" || fi.Size() != 7 {
					t.Errorf("read %q of %d bytes, %v", b, fi.Size(), err)
				}
				return
			}
			broken, ok := errors.AsType[*filesafe.BrokenLinkError](err)
			if !ok || !errors.Is(err, fs.ErrNotExist) || filesafe.CauseOf(err) != filesafe.CauseNotFound {
				t.Fatalf("OpenRegular = %v (%v), want a broken link that matches fs.ErrNotExist", err, filesafe.CauseOf(err))
			}
			if want := filepath.Join(where, c.target); broken.Target() != want || broken.Name() != filepath.Join(dir, c.path) {
				t.Errorf("the link %s leads to %s, want %s", broken.Name(), broken.Target(), want)
			}
			if strings.Contains(err.Error(), dir) {
				t.Errorf("the text holds a path: %v", err)
			}
		})
	}
}

func TestOpenRegular_refusals(t *testing.T) {
	t.Parallel()
	dir := tree(t, [2]string{"loop", "-> loop"}, [2]string{"folder/x", "x"}, [2]string{"to-folder", "-> folder"}, [2]string{"up", "-> folder/../folder"})

	for name, want := range map[string]error{"loop": nil, "folder": filesafe.ErrNotRegular, "to-folder": filesafe.ErrNotRegular, "nothing": fs.ErrNotExist, "to-folder/nothing": fs.ErrNotExist, "folder/no/thing": fs.ErrNotExist, "to-folder/no/thing": fs.ErrNotExist, "up/nothing": fs.ErrNotExist} {
		_, _, err := filesafe.OpenRegular(filepath.Join(dir, name))
		if err == nil || want != nil && !errors.Is(err, want) {
			t.Errorf("OpenRegular(%s) = %v, want %v", name, err, want)
		}
		if _, broken := errors.AsType[*filesafe.BrokenLinkError](err); broken {
			t.Errorf("OpenRegular(%s) = a broken link", name)
		}
	}
	if _, _, err := filesafe.OpenRegular("relative"); !errors.Is(err, filesafe.ErrUnsafePath) {
		t.Errorf("OpenRegular of a relative path = %v, want ErrUnsafePath", err)
	}
}

// A link in the first folder below "/" that leads up is the one that EvalSymlinks gives
// back with its "..".
func TestOpenRegular_aLinkBelowTheRoot(t *testing.T) {
	dir := tree(t, [2]string{"x", "x"})
	link := "/filesafe-link-" + filepath.Base(filepath.Dir(dir))
	if err := os.Symlink("../"+strings.TrimPrefix(dir, "/"), link); err != nil {
		t.Skip("this user cannot write to /")
	}
	t.Cleanup(func() { _ = os.Remove(link) })
	_, _, err := filesafe.OpenRegular(link + "/nothing")
	if _, broken := errors.AsType[*filesafe.BrokenLinkError](err); broken || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file behind a link that works = %v, want a plain fs.ErrNotExist", err)
	}
}
