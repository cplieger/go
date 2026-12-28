package sqlitestore_test

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A recording is what a program did to a folder, as strace saw it. From it
// comes every state the disk can be in when the power goes at a moment: what a
// sync that had returned covers is certain, and of everything later any part
// can be there, in any order, a page torn between its sectors.
type recording struct {
	root  string
	base  *node
	nodes []*node
	names []nameOp
	says  []say
	last  int
	marks []int // the ends of syncs and the answers, the moments that matter most
	hit   int   // the first call the disk refused
}

type span struct{ enter, exit int }

type node struct {
	dir   bool
	kids  map[string]*node // of a folder, as the program sees it now
	first map[string]*node // of a folder, at the beginning
	base  []byte
	now   []byte
	ops   []fileOp
	syncs []span
	bad   []span // a sync that failed: what waited for it is never certain
}

type fileOp struct {
	span
	off  int64
	data []byte // nil: the size is set to off
	grow bool
}

type nameOp struct {
	span
	from, to         *node
	fromName, toName string // without from it is a new name, without to it is gone
	n                *node
}

type say struct {
	span
	what string
	n    int
}

type handle struct {
	n    *node
	path string
	pos  int64
	tell bool
}

// With a question mark, a call that ARM does not have.
const straceCalls = "?open,openat,openat2,?creat,close,read,write,writev,pwrite64,pwritev,pwritev2,ftruncate,truncate,fallocate,fsync,fdatasync,sync_file_range,msync,?unlink,unlinkat,?rmdir,?rename,renameat,renameat2,?link,linkat,?symlink,symlinkat,?mkdir,mkdirat,dup,?dup2,dup3,fcntl,lseek,copy_file_range,sendfile,splice,mmap"

var (
	straceLine   = regexp.MustCompile(`^(\d+) +(.*)$`)
	straceResult = regexp.MustCompile(`\)\s+= `)
)

func load(dir string) (*node, error) {
	n := &node{dir: true, kids: map[string]*node{}}
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		p := filepath.Join(dir, e.Name())
		k := &node{}
		if e.IsDir() {
			k, err = load(p)
		} else {
			k.base, err = os.ReadFile(p)
			k.now = slices.Clone(k.base)
		}
		if err != nil {
			return nil, err
		}
		n.kids[e.Name()] = k
	}
	n.first = maps.Clone(n.kids)
	return n, nil
}

func (r *recording) collect(n *node) {
	r.nodes = append(r.nodes, n)
	for _, k := range n.first {
		r.collect(k)
	}
}

// find returns the folder a path lies in and its last name. The root is its
// own.
func (r *recording) find(p string) (dir *node, name string, in bool) {
	rel, err := filepath.Rel(r.root, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, "", false
	}
	if rel == "." {
		return r.base, "", true
	}
	parts := strings.Split(rel, "/")
	d := r.base
	for _, x := range parts[:len(parts)-1] {
		if d = d.kids[x]; d == nil || !d.dir {
			return nil, "", false
		}
	}
	return d, parts[len(parts)-1], true
}

func (r *recording) name(at span, op nameOp) {
	op.span = at
	if op.from != nil {
		delete(op.from.kids, op.fromName)
	}
	if op.to != nil {
		op.to.kids[op.toName] = op.n
	}
	r.names = append(r.names, op)
}

func (n *node) write(at span, op fileOp) {
	op.span = at
	n.now = applyOp(n.now, op)
	n.ops = append(n.ops, op)
}

func quoted(a string) (string, error) {
	i, j := strings.IndexByte(a, '"'), strings.LastIndexByte(a, '"')
	if i < 0 || j <= i || strings.HasSuffix(a, "...") {
		return "", fmt.Errorf("no whole string in %.60q", a)
	}
	b, err := hex.DecodeString(strings.ReplaceAll(a[i+1:j], `\x`, ""))
	return string(b), err
}

func number(a string) int64 {
	n, err := strconv.ParseInt(a, 0, 64)
	if err != nil {
		panic(fmt.Sprintf("no number: %.40q", a))
	}
	return n
}

// readRecording reads strace's output. base is the folder before the program
// ran, and is changed.
func readRecording(file, root, ack string, base *node) (r *recording, err error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r = &recording{root: root, base: base}
	r.collect(base)
	fds := map[string]*handle{}
	type half struct {
		head  string
		enter int
	}
	open := map[string]half{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<30)
	seq := 0
	for sc.Scan() {
		m := straceLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		pid, l := m[1], m[2]
		seq++
		enter := seq
		if i := strings.Index(l, " <unfinished ...>"); i >= 0 {
			open[pid] = half{l[:i], seq}
			if h, ok := strings.CutPrefix(l[:i], "close("); ok { // its number is free from here on
				delete(fds, strings.TrimSuffix(h, ")"))
			}
			continue
		}
		if strings.HasPrefix(l, "<... ") {
			p, ok := open[pid]
			i := strings.Index(l, " resumed>")
			if !ok || i < 0 {
				continue
			}
			delete(open, pid)
			l, enter = p.head+l[i+len(" resumed>"):], p.enter
		}
		i, k := strings.IndexByte(l, '('), straceResult.FindStringIndex(l) // strings are hex and hold no bracket
		if i < 0 || k == nil {
			continue
		}
		args := strings.Split(l[i+1:k[0]], ", ")
		for i := range args {
			args[i] = strings.TrimSpace(args[i])
		}
		res := strings.TrimSpace(l[k[1]:])
		ret, _, _ := strings.Cut(res, " ")
		at := span{enter, seq}
		if err := r.call(l[:i], args, ret, res, at, fds, ack, enter == seq); err != nil {
			return nil, fmt.Errorf("line %d: %w: %.120s", seq, err, l)
		}
		r.last = seq
	}
	return r, sc.Err()
}

func (r *recording) call(name string, a []string, ret, res string, at span, fds map[string]*handle, ack string, atOnce bool) error {
	h := fds[a[0]]
	if strings.HasPrefix(ret, "-") || ret == "?" {
		if r.hit == 0 && strings.Contains(res, "INJECTED") {
			r.hit = at.exit
		}
		if (name == "fsync" || name == "fdatasync") && h != nil && h.n != nil {
			h.n.bad = append(h.n.bad, at)
			r.marks = append(r.marks, at.exit)
		}
		return nil
	}
	path := func(dir, p string) (string, error) {
		s, err := quoted(p)
		if err != nil || filepath.IsAbs(s) || dir == "AT_FDCWD" {
			return s, err
		}
		if fds[dir] == nil {
			return "", fmt.Errorf("no folder behind %s", dir)
		}
		return filepath.Join(fds[dir].path, s), nil
	}
	switch name {
	case "open", "openat":
		dir, p, flags := "AT_FDCWD", a[0], a[1]
		if name == "openat" {
			dir, p, flags = a[0], a[1], a[2]
		}
		s, err := path(dir, p)
		if err != nil {
			return err
		}
		n := &handle{path: s, tell: s == ack}
		fds[ret] = n
		d, base, in := r.find(s)
		if !in {
			return nil
		}
		if n.n = d; base != "" {
			n.n = d.kids[base]
		}
		if n.n == nil {
			if !strings.Contains(flags, "O_CREAT") {
				return fmt.Errorf("opened, but not known")
			}
			n.n = &node{}
			r.nodes = append(r.nodes, n.n)
			r.name(at, nameOp{to: d, toName: base, n: n.n})
		}
		if strings.Contains(flags, "O_TRUNC") && len(n.n.now) > 0 {
			n.n.write(at, fileOp{})
		}
	case "close":
		if atOnce {
			delete(fds, a[0])
		}
	case "pread64":
	case "writev":
		if h != nil && h.n != nil {
			return fmt.Errorf("writev is not modelled")
		}
	case "read":
		if h != nil {
			h.pos += number(ret)
		}
	case "lseek":
		if h != nil {
			h.pos = number(ret)
		}
	case "write", "pwrite64":
		if h == nil || h.n == nil && !h.tell {
			return nil
		}
		s, err := quoted(a[1])
		if err != nil {
			return err
		}
		if h.tell {
			for l := range strings.Lines(s) {
				var x say
				if _, err := fmt.Sscan(l, &x.what, &x.n); err != nil {
					return err
				}
				x.span = at
				r.says, r.marks = append(r.says, x), append(r.marks, at.exit)
			}
			return nil
		}
		off, n := h.pos, number(ret)
		if name == "pwrite64" {
			off = number(a[3])
		} else {
			h.pos += n
		}
		h.n.write(at, fileOp{off: off, data: []byte(s)[:n]})
	case "copy_file_range":
		to := fds[a[2]]
		if to == nil || to.n == nil {
			return nil
		}
		if h == nil || h.n == nil || a[1] != "NULL" || a[3] != "NULL" {
			return fmt.Errorf("a copy that is not modelled")
		}
		n := number(ret)
		if n > 0 {
			to.n.write(at, fileOp{off: to.pos, data: slices.Clone(h.n.now[h.pos : h.pos+n])})
		}
		h.pos, to.pos = h.pos+n, to.pos+n
	case "ftruncate":
		if h != nil && h.n != nil {
			h.n.write(at, fileOp{off: number(a[1])})
		}
	case "fallocate":
		if h != nil && h.n != nil {
			if a[1] != "0" {
				return fmt.Errorf("not modelled")
			}
			h.n.write(at, fileOp{off: number(a[2]) + number(a[3]), grow: true})
		}
	case "fsync", "fdatasync":
		if h != nil && h.n != nil {
			h.n.syncs, r.marks = append(h.n.syncs, at), append(r.marks, at.exit)
		}
	case "unlink", "rmdir", "unlinkat":
		dir, p := "AT_FDCWD", a[0]
		if name == "unlinkat" {
			dir, p = a[0], a[1]
		}
		s, err := path(dir, p)
		if err != nil {
			return err
		}
		if d, base, in := r.find(s); in {
			r.name(at, nameOp{from: d, fromName: base})
		}
	case "mkdir", "mkdirat":
		dir, p := "AT_FDCWD", a[0]
		if name == "mkdirat" {
			dir, p = a[0], a[1]
		}
		s, err := path(dir, p)
		if err != nil {
			return err
		}
		if d, base, in := r.find(s); in && base != "" {
			n := &node{dir: true, kids: map[string]*node{}, first: map[string]*node{}}
			r.nodes = append(r.nodes, n)
			r.name(at, nameOp{to: d, toName: base, n: n})
		}
	case "rename", "renameat", "renameat2", "link", "linkat":
		d1, p1, d2, p2 := "AT_FDCWD", a[0], "AT_FDCWD", a[1]
		if strings.Contains(name, "at") {
			d1, p1, d2, p2 = a[0], a[1], a[2], a[3]
		}
		s1, err := path(d1, p1)
		if err != nil {
			return err
		}
		s2, err := path(d2, p2)
		if err != nil {
			return err
		}
		from, n1, in1 := r.find(s1)
		to, n2, in2 := r.find(s2)
		if !in1 && !in2 {
			return nil
		}
		if in1 != in2 || from.kids[n1] == nil {
			return fmt.Errorf("a name for something from elsewhere")
		}
		op := nameOp{to: to, toName: n2, n: from.kids[n1]}
		if strings.HasPrefix(name, "rename") {
			op.from, op.fromName = from, n1
		}
		r.name(at, op)
	case "dup", "dup2", "dup3", "fcntl":
		if name == "fcntl" && !strings.HasPrefix(a[1], "F_DUPFD") {
			return nil
		}
		if h != nil {
			fds[ret] = h
		} else {
			delete(fds, ret)
		}
	case "mmap":
		if h := fds[a[4]]; h != nil && h.n != nil && strings.Contains(a[2], "PROT_WRITE") && strings.Contains(a[3], "MAP_SHARED") && !strings.HasSuffix(h.path, "-shm") {
			return fmt.Errorf("writes through memory are not modelled")
		}
	default: // whatever else could change a file: better no result than a wrong one
		if h != nil && h.n != nil || strings.Contains(strings.Join(a, " "), `"`) {
			return fmt.Errorf("%s is not modelled", name)
		}
	}
	return nil
}

func applyOp(b []byte, op fileOp) []byte {
	if op.data == nil {
		switch n := int64(len(b)); {
		case n > op.off && !op.grow:
			return b[:op.off:op.off]
		case n < op.off:
			return append(b[:n:n], make([]byte, op.off-n)...)
		}
		return b
	}
	if n := op.off + int64(len(op.data)); int64(len(b)) < n {
		b = append(slices.Clip(b), make([]byte, n-int64(len(b)))...)
	}
	copy(b[op.off:], op.data)
	return b
}

// certain says that a sync begun after op has returned before at, and that
// none that failed lies between: such a page may never be written.
func (n *node) certain(op span, at int) bool {
	first := -1
	for _, s := range n.syncs {
		if s.enter > op.exit && s.exit <= at && (first < 0 || s.enter < first) {
			first = s.enter
		}
	}
	if first < 0 {
		return false
	}
	return !slices.ContainsFunc(n.bad, func(b span) bool { return b.exit > op.enter && b.enter < first })
}

// The ways the disk can look: nothing that is not certain, all of it, a part,
// a part with torn pages, and the late half without the early one.
var ways = []string{"none", "all", "some", "torn", "late"}

const sectorSize = 512

// cut is the folder as a power cut at the moment at can leave it.
func (r *recording) cut(at int, how string, seed uint64) *node {
	rnd := rand.New(rand.NewPCG(seed, uint64(at)))
	keep := func() bool { return how == "all" || how != "none" && rnd.IntN(2) == 0 }
	body := map[*node][]byte{}
	for _, n := range r.nodes {
		if !n.dir {
			body[n] = n.at(at, how, keep)
		}
	}
	kids := map[*node]map[string]*node{}
	for _, n := range r.nodes {
		if n.dir {
			kids[n] = maps.Clone(n.first)
		}
	}
	// Names arrive each for itself, or in their order up to one moment.
	single, stop := rnd.IntN(2) == 0, false
	for _, op := range r.names {
		if op.enter > at {
			continue
		}
		sure := (op.from == nil || op.from.certain(op.span, at)) && (op.to == nil || op.to.certain(op.span, at))
		if !sure && how != "all" {
			if how == "none" || single && rnd.IntN(2) == 0 {
				continue
			}
			if !single {
				if stop = stop || rnd.IntN(3) == 0; stop {
					continue
				}
			}
		}
		n := op.n
		if op.from != nil && op.to != nil {
			if n = kids[op.from][op.fromName]; n == nil {
				continue
			}
		}
		if op.from != nil {
			delete(kids[op.from], op.fromName)
		}
		if op.to != nil {
			kids[op.to][op.toName] = n
		}
	}
	return build(r.base, kids, body)
}

func build(n *node, kids map[*node]map[string]*node, body map[*node][]byte) *node {
	if !n.dir {
		return &node{base: body[n], now: body[n]}
	}
	c := &node{dir: true, kids: map[string]*node{}}
	for name, k := range kids[n] {
		c.kids[name] = build(k, kids, body)
	}
	return c
}

func (n *node) at(at int, how string, keep func() bool) []byte {
	b := slices.Clone(n.base)
	var ops []fileOp
	loose := 0
	for _, op := range n.ops {
		if op.enter <= at {
			ops = append(ops, op)
			if !n.certain(op.span, at) {
				loose++
			}
		}
	}
	seen := 0
	for _, op := range ops { // all in their own order: a later write wins
		if n.certain(op.span, at) {
			b = applyOp(b, op)
			continue
		}
		seen++
		switch {
		case how == "late":
			if seen > loose/2 {
				b = applyOp(b, op)
			}
		case how == "torn" && op.data != nil:
			for i := int64(0); i < int64(len(op.data)); {
				n := min(sectorSize-(op.off+i)%sectorSize, int64(len(op.data))-i)
				if keep() {
					b = applyOp(b, fileOp{off: op.off + i, data: op.data[i : i+n]})
				}
				i += n
			}
		case keep():
			b = applyOp(b, op)
		}
	}
	return b
}

// put writes the folder out. What was shared memory never comes back after a
// power cut in a form anybody may trust.
func (n *node) put(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, k := range n.kids {
		p := filepath.Join(dir, name)
		if k.dir {
			if err := k.put(p); err != nil {
				return err
			}
			continue
		}
		b := k.now
		if strings.HasSuffix(name, "-shm") {
			b = make([]byte, len(b))
			for i := range b {
				b[i] = byte(i * 7)
			}
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// told counts what the program had answered and begun at a moment.
func (r *recording) told(what string, at int) (n int) {
	for _, s := range r.says {
		if s.what == what && s.enter <= at {
			n++
		}
	}
	return n
}

// same holds the recording to the folder the program really left.
func (r *recording) same(dir string) error {
	real, err := load(dir)
	if err != nil {
		return err
	}
	return differ("", r.cut(r.last, "all", 0), real)
}

func differ(at string, got, want *node) error {
	names := map[string]bool{}
	for n := range got.kids {
		names[n] = true
	}
	for n := range want.kids {
		names[n] = true
	}
	for n := range names {
		g, w := got.kids[n], want.kids[n]
		switch {
		case g == nil || w == nil:
			return fmt.Errorf("the recording and the folder differ in %s%s", at, n)
		case w.dir:
			if err := differ(at+n+"/", g, w); err != nil {
				return err
			}
		case !strings.HasSuffix(n, "-shm") && string(g.now) != string(w.base):
			return fmt.Errorf("the recording does not give %s%s", at, n)
		}
	}
	return nil
}

// paths are the names of all files and folders below the root.
func (r *recording) paths() map[*node]string {
	paths := map[*node]string{r.base: ""}
	var walk func(d *node, at string)
	walk = func(d *node, at string) {
		for name, k := range d.first {
			paths[k] = at + name
			if k.dir {
				walk(k, at+name+"/")
			}
		}
	}
	walk(r.base, "")
	for _, op := range r.names {
		if op.to != nil && paths[op.n] == "" {
			paths[op.n] = paths[op.to] + "/" + op.toName
		}
	}
	for n, p := range paths {
		paths[n] = strings.TrimPrefix(p, "/")
	}
	return paths
}

// forget takes every sync of one kind out of the recording, as if the library
// had left it out. The judge has to notice.
func (r *recording) forget(what string) (n int) {
	paths := r.paths()
	for _, k := range r.nodes {
		p := paths[k]
		depth := strings.Count(p, "/")
		is := map[string]bool{
			"folder above": p == "",
			"folder":       p == "sqlite-live",
			"file":         depth == 1 && strings.HasSuffix(p, ".db"),
			"log":          strings.HasSuffix(p, ".db-wal"),
			"copies":       depth > 1 && !k.dir && !strings.HasSuffix(p, "/files"),
			"mark":         strings.HasPrefix(p, "sqlite-live/changing"),
		}[what]
		if is {
			n += len(k.syncs)
			k.syncs = nil
		}
	}
	return n
}
