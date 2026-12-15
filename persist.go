package main

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Saved scans. Every complete scan is kept on this PC: its tree (compressed),
// its blob index, and its details. An account then opens at once, without
// listing it again (no API calls, no transaction costs), and a new scan can be
// compared with the one before. Folder and blob names are stored; no secrets.

const savedPerScope = 10

// scansDir is where saved scans go: next to the exe in portable mode, otherwise
// the local (not roaming) app-data folder.
func scansDir() string {
	if d := os.Getenv("WASTEGATE_SCANS_DIR"); d != "" { // tests, or a folder of your choice
		return d
	}
	if exe, err := os.Executable(); err == nil {
		if dir := filepath.Dir(exe); fileExists(filepath.Join(dir, "wastegate.json")) {
			return filepath.Join(dir, "wastegate-scans")
		}
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "Wastegate", "scans")
}

// scopeDir names a scope's folder: readable, and unique by a short hash.
func scopeDir(scope string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(scope) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if len(s) > 60 {
		s = s[:60]
	}
	h := fnv.New32a()
	h.Write([]byte(scope))
	return fmt.Sprintf("%s-%08x", s, h.Sum32())
}

type savedMeta struct {
	Version    string      `json:"version"`
	Scope      string      `json:"scope"`
	Account    string      `json:"account"`
	Auth       string      `json:"auth"`
	Include    string      `json:"include"`
	Started    time.Time   `json:"started"`
	Seconds    float64     `json:"seconds"`
	Reqs       int64       `json:"requests"`
	Errs       int64       `json:"errors"`
	ErrMsgs    []string    `json:"errorSamples"`
	TopFiles   int         `json:"topFiles"`
	HNS        bool        `json:"hns"`
	Dups       []*dupGroup `json:"dups"`
	DupTotals  dupTotals   `json:"dupTotals"`
	Moved      sinceCount  `json:"moved"`
	NoVersions bool        `json:"noVersions"`
	Access     bool        `json:"access,omitempty"` // Hot data by last use: blobs carried last access times
	DirEntries int64       `json:"dirEntries"`
	Throttles  int         `json:"throttles"`
	Blobs      int64       `json:"blobs"`
	Bytes      int64       `json:"bytes"`
	Hidden     int64       `json:"hidden"`
	Stamp      string      `json:"stamp"`
}

// ---------- the tree, compactly: depth first, varints ----------

type twriter struct {
	w   *bufio.Writer
	buf []byte
}

func (t *twriter) u(v int64) { t.buf = binary.AppendVarint(t.buf[:0], v); t.w.Write(t.buf) }
func (t *twriter) s(v string) {
	t.u(int64(len(v)))
	t.w.WriteString(v)
}

func (t *twriter) agg(a *agg) {
	t.u(a.size)
	t.u(a.count)
	for _, arr := range [][]int64{a.tiers[:], a.tierCount[:], a.ages[:], a.hot[:], a.cool[:], a.hid[:], a.hidCount[:], a.hidTiers[:], a.hidTierN[:]} {
		for _, v := range arr {
			t.u(v)
		}
	}
	t.u(a.newest)
	t.u(a.oldest)
}

func (t *twriter) node(n *node) {
	t.s(n.name)
	t.w.WriteByte(n.kind)
	t.agg(&n.direct)
	if n.failed {
		t.w.WriteByte(1)
	} else {
		t.w.WriteByte(0)
	}
	t.u(n.restSize)
	t.u(n.restCount)
	t.u(int64(len(n.exts)))
	for _, e := range n.exts {
		t.s(e.ext)
		t.u(e.size)
		t.u(e.count)
	}
	t.u(int64(len(n.files)))
	for _, f := range n.files {
		t.s(f.name)
		t.u(f.size)
		t.u(f.mod)
		t.u(f.created)
		t.w.WriteByte(f.tier)
		t.w.WriteByte(f.btype)
	}
	t.u(int64(len(n.idx)))
	for _, sp := range n.idx {
		t.u(sp.off)
		t.u(int64(sp.n))
	}
	t.u(int64(len(n.dirs)))
	for _, d := range n.dirs {
		t.node(d)
	}
}

type treader2 struct {
	r   *bufio.Reader
	err error
}

func (t *treader2) u() int64 {
	if t.err != nil {
		return 0
	}
	v, err := binary.ReadVarint(t.r)
	if err != nil {
		t.err = err
	}
	return v
}

func (t *treader2) b() byte {
	if t.err != nil {
		return 0
	}
	c, err := t.r.ReadByte()
	if err != nil {
		t.err = err
	}
	return c
}

func (t *treader2) s() string {
	n := t.u()
	if t.err != nil || n < 0 || n > 1<<20 {
		if t.err == nil {
			t.err = errors.New("saved scan is damaged")
		}
		return ""
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(t.r, buf); err != nil {
		t.err = err
	}
	return string(buf)
}

func (t *treader2) agg(a *agg) {
	a.size, a.count = t.u(), t.u()
	for _, arr := range [][]int64{a.tiers[:], a.tierCount[:], a.ages[:], a.hot[:], a.cool[:], a.hid[:], a.hidCount[:], a.hidTiers[:], a.hidTierN[:]} {
		for i := range arr {
			arr[i] = t.u()
		}
	}
	a.newest, a.oldest = t.u(), t.u()
}

func (t *treader2) count() int {
	n := t.u()
	if n < 0 || n > 1<<26 {
		t.err = errors.New("saved scan is damaged")
		return 0
	}
	return int(n)
}

func (t *treader2) node(parent *node) *node {
	n := &node{name: t.s(), kind: t.b(), parent: parent}
	switch {
	case n.kind == kindContainer:
		n.cont = n.name
	case parent != nil:
		n.cont = parent.cont
		n.prefix = parent.prefix + n.name + "/"
	}
	t.agg(&n.direct)
	n.failed = t.b() == 1
	n.restSize, n.restCount = t.u(), t.u()
	for i, k := 0, t.count(); i < k && t.err == nil; i++ {
		n.exts = append(n.exts, extStat{t.s(), t.u(), t.u()})
	}
	for i, k := 0, t.count(); i < k && t.err == nil; i++ {
		n.files = append(n.files, fileEntry{name: t.s(), size: t.u(), mod: t.u(), created: t.u(), tier: t.b(), btype: t.b()})
	}
	for i, k := 0, t.count(); i < k && t.err == nil; i++ {
		n.idx = append(n.idx, span{t.u(), int32(t.u())})
	}
	for i, k := 0, t.count(); i < k && t.err == nil; i++ {
		n.dirs = append(n.dirs, t.node(n))
	}
	return n
}

// ---------- saving and loading ----------

// saveScan writes a complete scan to disk and keeps the newest savedPerScope.
func saveScan(res *result) error { // call with the app's lock held for reading
	root := scansDir()
	if root == "" || res.partial || res.idx == nil {
		return nil
	}
	dir := filepath.Join(root, scopeDir(res.scope))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	stamp := res.started.UTC().Format("20060102T150405")
	base := filepath.Join(dir, stamp)
	// The tree.
	f, err := os.Create(base + ".tree.gz")
	if err != nil {
		return err
	}
	zw, _ := gzip.NewWriterLevel(f, gzip.BestSpeed)
	bw := bufio.NewWriterSize(zw, 1<<20)
	tw := &twriter{w: bw}
	tw.s(res.root.cont)
	tw.s(res.root.prefix)
	tw.node(res.root)
	err = errors.Join(bw.Flush(), zw.Close(), f.Close())
	if err != nil {
		return err
	}
	// The index, as it was at the end of the scan, compressed.
	out, err := os.Create(base + ".idx.gz")
	if err != nil {
		return err
	}
	iz, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	_, err = io.Copy(iz, io.NewSectionReader(res.idx.f, 0, res.idx.end.Load()))
	if err = errors.Join(err, iz.Close(), out.Close()); err != nil {
		return err
	}
	// The details last: a scan counts as saved once they exist.
	m := savedMeta{Version: version, Scope: res.scope, Account: res.account, Auth: res.auth, Include: res.include, Started: res.started,
		Seconds: res.seconds, Reqs: res.reqs, Errs: res.errs, ErrMsgs: res.errMsgs, TopFiles: res.topFiles, HNS: res.hns, Dups: res.dups,
		DupTotals: res.dupTotals, Moved: res.moved, NoVersions: res.noVersions, Access: res.access, DirEntries: res.dirEntries, Throttles: res.throttles,
		Blobs: res.root.total.count, Bytes: res.root.total.size, Hidden: res.root.total.hiddenSize(), Stamp: stamp}
	data, _ := json.Marshal(m)
	if err := os.WriteFile(base+".json", data, 0o600); err != nil {
		return err
	}
	pruneSaved(dir)
	return nil
}

func pruneSaved(dir string) {
	list := savedIn(dir)
	for i := savedPerScope; i < len(list); i++ {
		base := filepath.Join(dir, list[i].Stamp)
		for _, ext := range []string{".json", ".tree.gz", ".idx.gz", ".idx"} {
			os.Remove(base + ext)
		}
	}
}

// savedIn lists a scope folder's saved scans, newest first.
func savedIn(dir string) []savedMeta {
	ents, _ := os.ReadDir(dir)
	var out []savedMeta
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var m savedMeta
		if json.Unmarshal(data, &m) == nil {
			m.ErrMsgs, m.Dups = nil, nil // the listing only needs the summary
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out
}

// savedFor lists the saved scans of a scope, newest first.
func savedFor(scope string) []savedMeta {
	root := scansDir()
	if root == "" {
		return nil
	}
	return savedIn(filepath.Join(root, scopeDir(scope)))
}

// loadSaved reads a saved scan. With withIndex, its index is copied to a new
// temporary file the app can add to; otherwise the saved index is opened
// read-only (for comparisons).
func loadSaved(scope, stamp string, withIndex bool) (*result, error) {
	root, m, err := loadSavedTree(scope, stamp)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(scansDir(), scopeDir(scope), stamp)
	// The index goes to a temporary file the app can read anywhere in (and add
	// to, for an opened scan). withIndex is kept for callers' clarity: either
	// way the saved copy stays as it is.
	_ = withIndex
	ix, err := newBlobIndex()
	if err != nil {
		return nil, err
	}
	var src io.Reader
	in, err := os.Open(base + ".idx.gz")
	if err == nil {
		zr, zerr := gzip.NewReader(in)
		if zerr != nil {
			in.Close()
			ix.close()
			return nil, zerr
		}
		src = zr
	} else if in, err = os.Open(base + ".idx"); err == nil { // saved before compression
		src = in
	} else {
		ix.close()
		return nil, err
	}
	n, err := io.Copy(ix.f, src)
	in.Close()
	if err != nil {
		ix.close()
		return nil, err
	}
	ix.end.Store(n)
	return &result{
		root: root, account: m.Account, scope: m.Scope, auth: m.Auth, started: m.Started, seconds: m.Seconds,
		reqs: m.Reqs, errs: m.Errs, errMsgs: m.ErrMsgs, include: m.Include, topFiles: m.TopFiles, hns: m.HNS,
		dups: m.Dups, dupTotals: m.DupTotals, idx: ix, moved: m.Moved, noVersions: m.NoVersions, access: m.Access,
		dirEntries: m.DirEntries, throttles: m.Throttles, savedStamp: m.Stamp, fromDisk: true,
	}, nil
}

// loadSavedTree reads a saved scan's tree and totals, without its blob index:
// enough for its figures (the Overview's savings), and quick.
func loadSavedTree(scope, stamp string) (*node, savedMeta, error) {
	var m savedMeta
	base := filepath.Join(scansDir(), scopeDir(scope), stamp)
	data, err := os.ReadFile(base + ".json")
	if err != nil {
		return nil, m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, m, err
	}
	f, err := os.Open(base + ".tree.gz")
	if err != nil {
		return nil, m, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, m, err
	}
	tr := &treader2{r: bufio.NewReaderSize(zr, 1<<20)}
	cont, prefix := tr.s(), tr.s()
	root := tr.node(nil)
	if tr.err != nil {
		return nil, m, fmt.Errorf("saved scan is damaged: %w", tr.err)
	}
	root.cont, root.prefix = cont, prefix
	if root.kind == kindFolder { // a folder scope: children's prefixes follow the root's
		var fix func(n *node)
		fix = func(n *node) {
			for _, d := range n.dirs {
				d.cont, d.prefix = n.cont, n.prefix+d.name+"/"
				fix(d)
			}
		}
		fix(root)
	}
	finalize(root)
	return root, m, nil
}

// forgetSaved deletes the saved scans of a scope, or all of them.
func forgetSaved(scope string) error {
	root := scansDir()
	if root == "" {
		return nil
	}
	if scope == "" {
		return os.RemoveAll(root)
	}
	return os.RemoveAll(filepath.Join(root, scopeDir(scope)))
}
