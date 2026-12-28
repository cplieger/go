package zipx_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"

	"github.com/cplieger/go/zipx"
)

// FuzzNewReader compares with Go's own reader: what is let through is what Go reads and
// no more than allowed, and what Go reads within the limit is let through.
func FuzzNewReader(f *testing.F) {
	three := archive(f, "a", "dir/", "dir/b")
	f.Add(three, 3)
	f.Add(three, 2)
	f.Add(append([]byte("in front"), three...), 3)
	f.Add(three[len(three)-30:], 5)
	f.Add([]byte("no archive"), 1)
	f.Add(archive(f), 1)
	f.Add(noted(f, "PK\x01\x02PK\x01\x02"), 2)
	f.Fuzz(func(t *testing.T, data []byte, maxEntries int) {
		if maxEntries < 1 {
			return
		}
		ours, err := zipx.NewReader(bytes.NewReader(data), int64(len(data)), maxEntries)
		theirs, theirErr := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		switch {
		case err == nil && theirErr != nil:
			t.Fatalf("let through where Go says %v", theirErr)
		case err == nil && (len(ours.File) > maxEntries || len(ours.File) != len(theirs.File)):
			t.Fatalf("%d entries of %d with at most %d allowed", len(ours.File), len(theirs.File), maxEntries)
		case errors.Is(err, zipx.ErrTooMany) && theirErr == nil && len(theirs.File) <= maxEntries &&
			!bytes.Contains(data, []byte("PK\x06\x06")): // which can ask for more than it has
			t.Fatalf("refused as too many with %d entries and at most %d allowed", len(theirs.File), maxEntries)
		case err != nil && !errors.Is(err, zipx.ErrTooMany) && theirErr == nil:
			t.Fatalf("refused with %v where Go reads it", err)
		}
	})
}
