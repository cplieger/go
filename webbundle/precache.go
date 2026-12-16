package webbundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// buildInfo is CP_BUILD, which ui's worker reads (docs/output-tree.md).
type buildInfo struct { //nolint:govet // fieldalignment: the field order is CP_BUILD's member order
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Precache []string `json:"precache"`
	Icon     string   `json:"icon"`
	Badge    string   `json:"badge"`
}

// useStrict is the directive esbuild opens a strict tsconfig's output with;
// it is one only as the script's first statement (ECMA-262 14.1.1).
const useStrict = `"use strict";`

// writeBuildID puts the statement defining CP_BUILD at the top of the
// precache entry's file, found in paths, each entry's path in t, after a
// leading "use strict" directive; a build with no precache entry writes
// none. It runs after every file but bundle.json is written, so the id and
// the precache list see the whole tree.
func (b *build) writeBuildID(t *tree, paths []string, icons *iconSet) error {
	i := slices.IndexFunc(b.entries, func(e Entry) bool { return e.Precache })
	if i < 0 {
		return nil
	}
	worker := paths[i]
	var lines, precache []string
	err := fs.WalkDir(t.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return fmt.Errorf("%s: %w", p, osErr(err))
		case d.IsDir() && p+"/" == licensesDir:
			return fs.SkipDir
		case d.IsDir() || p == t.keep || p == worker:
			return nil
		}
		body, err := fs.ReadFile(t.root.FS(), p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, osErr(err))
		}
		sum := sha256.Sum256(body)
		lines = append(lines, p+" "+hex.EncodeToString(sum[:])+"\n")
		if strings.HasPrefix(p, "assets/") {
			precache = append(precache, servedURL(p))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("webbundle: %s: %w", cpBuild, err)
	}
	// fs.WalkDir orders each directory's names, which puts "a/b" before
	// "a-b"; the id and the list are sorted by whole path.
	slices.Sort(lines)
	slices.Sort(precache)
	id := sha256.Sum256([]byte(strings.Join(lines, "")))
	// Marshal's HTML escaping writes '<', '>', '&', U+2028 and U+2029 as
	// \u escapes, so the statement is a valid script whatever a value holds.
	info, err := json.Marshal(buildInfo{ID: hex.EncodeToString(id[:8]), Name: b.manifest.ShortName, Precache: precache, Icon: icons.icon, Badge: icons.badge})
	if err != nil {
		return fmt.Errorf("webbundle: %s: %w", cpBuild, err)
	}
	body, err := t.root.ReadFile(worker)
	if err != nil {
		return treeErr(worker, err)
	}
	var directive []byte
	if bytes.HasPrefix(body, []byte(useStrict)) {
		directive, body = body[:len(useStrict)], body[len(useStrict):]
	}
	return t.write(worker, slices.Concat(directive, []byte("const "+cpBuild+"="), info, []byte(";\n"), body))
}
