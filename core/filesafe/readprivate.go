package filesafe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// PrivateFileOption changes what [ReadPrivate] accepts.
type PrivateFileOption func(*privateFileRules)

type privateFileRules struct {
	owners []int
	any    bool
}

// WithOwners accepts a file that one of uids owns, beside root and the effective uid,
// such as the uid of the program that writes the file for you.
func WithOwners(uids ...int) PrivateFileOption {
	return func(r *privateFileRules) { r.owners, r.any = uids, false }
}

// WithAnyOwner accepts a file whoever owns it, such as a certificate that the user of
// another program renews. Whoever owns the file can change it, so the person who names it
// has to trust them.
func WithAnyOwner() PrivateFileOption {
	return func(r *privateFileRules) { r.any = true }
}

// ReadPrivate reads the file at the absolute path that a person named in a setting,
// such as a key, at most maxBytes, and reports who besides its owner can reach it, as
// [ReachOf] does. It opens the file once and judges what it opened. It follows a link,
// as a mounted secret is one, and refuses with [ErrNotOwned] a file that belongs to
// anybody but root, the effective uid and [WithOwners], unless [WithAnyOwner] is given. A
// link that leads nowhere is a [*BrokenLinkError]. That others can reach the file
// is reported and never refused: write one warning where [Reach.Anyone] says so. The
// other refusals are [ReadBounded]'s.
func ReadPrivate(ctx context.Context, path string, maxBytes int64, opts ...PrivateFileOption) ([]byte, *Reach, error) {
	clean, err := validateAbsClean(path)
	if err != nil {
		return nil, nil, err
	}
	return readPrivate(ctx, clean, maxBytes, newPrivateFileRules(opts), func() (*os.File, error) {
		f, _, err := OpenRegular(clean)
		return f, err
	})
}

// ReadPrivateInRoot is ReadPrivate for name inside root, which no link in name leads
// out of.
func ReadPrivateInRoot(ctx context.Context, root *os.Root, name string, maxBytes int64, opts ...PrivateFileOption) ([]byte, *Reach, error) {
	return readPrivate(ctx, filepath.Clean(name), maxBytes, newPrivateFileRules(opts), func() (*os.File, error) {
		f, _, err := OpenRegularInRoot(root, name)
		return f, err
	})
}

// ReadPrivateNoFollow reads a file the program wrote itself, at most maxBytes, and
// reports who besides it can reach it. It refuses a link in the last place of path with
// [ErrSymlinkTarget] and a file the effective uid does not own with [ErrNotOwned].
// Reach is never refused, as in [ReadPrivate].
func ReadPrivateNoFollow(ctx context.Context, path string, maxBytes int64) ([]byte, *Reach, error) {
	return readPrivate(ctx, filepath.Clean(path), maxBytes, nil, func() (*os.File, error) {
		f, _, err := OpenRegularNoFollow(path)
		return f, err
	})
}

// ReadPrivateInRootNoFollow is ReadPrivateNoFollow for name inside root.
func ReadPrivateInRootNoFollow(ctx context.Context, root *os.Root, name string, maxBytes int64) ([]byte, *Reach, error) {
	return readPrivate(ctx, filepath.Clean(name), maxBytes, nil, func() (*os.File, error) {
		f, _, err := OpenRegularInRootNoFollow(root, name)
		return f, err
	})
}

// readPrivate judges and reads the file open returns. Nil rules ask for the effective
// uid as its owner.
func readPrivate(ctx context.Context, name string, maxBytes int64, rules *privateFileRules, open func() (*os.File, error)) ([]byte, *Reach, error) {
	if err := checkReadCap(maxBytes); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("filesafe: %w", err)
	}
	f, err := open()
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, derivedErr(name, "stat the open file", err)
	}
	if refused := rules.ownerErr(fi, name); refused != nil {
		return nil, nil, refused
	}
	reach := dataReach(f, fi, ReachFile, true)
	data, err := readBoundedFile(ctx, f, maxBytes, name, derivedErr)
	if err != nil {
		return nil, nil, err
	}
	return data, reach, nil
}

// ownerErr is nil for the effective uid's own file, and under rules also for root's and
// for one of its owners.
func (r *privateFileRules) ownerErr(fi os.FileInfo, name string) error {
	if r != nil && r.any {
		return nil
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && r != nil {
		if st.Uid == 0 || slices.ContainsFunc(r.owners, func(uid int) bool { return uidOf(uid) == int64(st.Uid) }) {
			return nil
		}
	}
	return ownerErr(fi, name)
}

func newPrivateFileRules(opts []PrivateFileOption) *privateFileRules {
	r := &privateFileRules{}
	for _, o := range opts {
		if o != nil {
			o(r)
		}
	}
	return r
}
