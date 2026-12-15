package filesafe

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
)

// TestLease_JudgesTheLockFileAsData pins that every form reads the lock
// file's access-control list, as CheckDataFile does, and takes the lease on
// a grant or a list that cannot be shown, where a key judge would refuse.
// Nothing is written to the list.
func TestLease_JudgesTheLockFileAsData(t *testing.T) {
	lists := map[string]func(int, string, []byte) (int, error){
		"a named-user grant": serveMany(map[string][]byte{
			xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerRW, zfsGroupTrivial, zfsEveryoneTrivial),
		}),
		"an undecodable list": serveMany(map[string][]byte{xattrNFS4XDR: []byte("not an acl")}),
		"an unreadable list":  func(int, string, []byte) (int, error) { return 0, syscall.EIO },
	}
	type form struct {
		name string
		take func(ctx context.Context, dir string) (*Lease, error)
	}
	var forms []form
	for _, f := range allLeaseForms {
		forms = append(forms, form{name: f.name, take: func(ctx context.Context, dir string) (*Lease, error) {
			return f.take(ctx, filepath.Join(dir, "app.lock"))
		}})
	}
	for _, f := range allLeaseRootForms {
		forms = append(forms, form{name: f.name, take: func(ctx context.Context, dir string) (*Lease, error) {
			root, err := os.OpenRoot(dir)
			if err != nil {
				return nil, err
			}
			defer func() { _ = root.Close() }()
			return f.take(ctx, root, "app.lock")
		}})
	}
	for listName, read := range lists {
		for _, f := range forms {
			t.Run(f.name+"/"+listName, func(t *testing.T) {
				dir := t.TempDir()
				seedLockFile(t, filepath.Join(dir, "app.lock"))
				var reads atomic.Int32
				sets, removed := fakeXattrs(t, func(fd int, attr string, dest []byte) (int, error) {
					reads.Add(1)
					return read(fd, attr, dest)
				})
				l, err := f.take(t.Context(), dir)
				if err != nil {
					t.Fatalf("err = %v, want a lease: the lock file is data", err)
				}
				_ = l.Close()
				if reads.Load() == 0 {
					t.Error("the lock file's access-control list was never read")
				}
				if len(sets) != 0 || len(*removed) != 0 {
					t.Errorf("list writes = %v, removals = %v, want none", sets, *removed)
				}
			})
		}
	}
}
