package app

import (
	"container/heap"
	"context"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DaanvS151/wastegate/internal/listing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

const (
	nTiers = 6 // see listing.TierCode
	nAges  = 6 // see ageBucket
	nHid   = 4 // see hidLabels
)

// What listings hide unless asked: each item is in exactly one of these.
const (
	hidVersions        = iota // previous versions of a blob that still exists
	hidVersionsDeleted        // versions of a blob with no current version (deleted while versioning was on)
	hidSnapshots
	hidDeleted // soft-deleted: blobs, versions or snapshots waiting out the retention period
)

var hidLabels = [nHid]string{"Previous versions", "Versions of deleted blobs", "Snapshots", "Soft-deleted"}

// hiddenCat says which hidden category a listed item belongs to, or -1 for a
// current blob. Previous versions are split into hidVersions and
// hidVersionsDeleted later, once it is known whether their blob still exists.
func hiddenCat(b *listing.Blob) int {
	switch {
	case b.Deleted:
		return hidDeleted
	case b.Snapshot != "":
		return hidSnapshots
	case b.VersionID != "" && !b.IsCurrent:
		return hidVersions
	}
	return -1
}

const (
	kindAccount uint8 = iota
	kindContainer
	kindFolder
)

var ageLabels = [nAges]string{"< 30 days", "1–3 months", "3–6 months", "6–12 months", "1–2 years", "> 2 years"}

// ageBucket groups a last-modified time by how long ago it was.
func ageBucket(mod, now int64) uint8 {
	days := (now - mod) / 86400
	switch {
	case days < 30:
		return 0
	case days < 90:
		return 1
	case days < 180:
		return 2
	case days < 365:
		return 3
	case days < 730:
		return 4
	}
	return 5
}

// agg sums blobs: by tier, by age, and Hot/Cool bytes by age (candidates for a
// cooler tier). Everything but the hid fields counts current blobs only.
type agg struct {
	size, count    int64
	tiers          [nTiers]int64
	tierCount      [nTiers]int64
	ages           [nAges]int64
	hot, cool      [nAges]int64
	newest, oldest int64 // last-modified, Unix seconds; 0 when empty

	hid      [nHid]int64   // bytes listings hide by default, by category
	hidCount [nHid]int64   // and how many items
	hidTiers [nTiers]int64 // those bytes by tier, for pricing
	hidTierN [nTiers]int64 // and items by tier
}

func (a *agg) addHidden(cat int, size int64, tier uint8) {
	a.hid[cat] += size
	a.hidCount[cat]++
	a.hidTiers[tier] += size
	a.hidTierN[tier]++
}

func (a *agg) hiddenSize() int64 {
	var s int64
	for _, v := range a.hid {
		s += v
	}
	return s
}

// add counts a blob: age is by last change; use is by last use (last change or,
// where last access tracking is on, last read, whichever is later), which is what
// decides whether Hot data can move to a cooler tier without costing more in reads.
func (a *agg) add(size int64, tier, age, use uint8, mod int64) {
	a.size += size
	a.count++
	a.tiers[tier] += size
	a.tierCount[tier]++
	a.ages[age] += size
	switch tier {
	case 1:
		a.hot[use] += size
	case 2:
		a.cool[use] += size
	}
	if mod > a.newest {
		a.newest = mod
	}
	if mod > 0 && (a.oldest == 0 || mod < a.oldest) {
		a.oldest = mod
	}
}

func (a *agg) merge(b *agg) {
	a.size += b.size
	a.count += b.count
	for i := range a.tiers {
		a.tiers[i] += b.tiers[i]
		a.tierCount[i] += b.tierCount[i]
	}
	for i := range a.ages {
		a.ages[i] += b.ages[i]
		a.hot[i] += b.hot[i]
		a.cool[i] += b.cool[i]
	}
	if b.newest > a.newest {
		a.newest = b.newest
	}
	if b.oldest > 0 && (a.oldest == 0 || b.oldest < a.oldest) {
		a.oldest = b.oldest
	}
	for i := range a.hid {
		a.hid[i] += b.hid[i]
		a.hidCount[i] += b.hidCount[i]
	}
	for i := range a.hidTiers {
		a.hidTiers[i] += b.hidTiers[i]
		a.hidTierN[i] += b.hidTierN[i]
	}
}

type extStat struct {
	ext         string
	size, count int64
}

// node is an account, container or folder. During a scan only the worker that
// lists a folder touches it; afterwards the app's lock guards the whole tree.
type node struct {
	name    string
	kind    uint8
	parent  *node
	cont    string // container name ("" for the account)
	prefix  string // "" for a container, otherwise the folder's prefix ending in "/"
	dirs    []*node
	files   fileHeap  // the biggest blobs directly in this folder
	exts    []extStat // blobs directly in this folder, by extension
	direct  agg       // blobs directly in this folder
	total   agg       // including all sub-folders (finalize)
	folders int64     // sub-folders at any depth (finalize)
	failed  bool      // listing failed part-way

	restSize, restCount int64  // direct blobs not kept by name in files
	idx                 []span // every direct blob, in the scan's index (see blobIndex)
	ver                 verGroup
}

// verGroup holds the previous versions of the blob being listed until its
// last item shows whether a current version exists. Listings return all items
// of one name together, but they can span pages.
type verGroup struct {
	name        string
	current     bool
	size, count int64
	tiers       [nTiers]int64
	tierN       [nTiers]int64
}

func (n *node) flushVersions() {
	g := &n.ver
	if g.count > 0 {
		cat := hidVersionsDeleted
		if g.current {
			cat = hidVersions
		}
		n.direct.hid[cat] += g.size
		n.direct.hidCount[cat] += g.count
		for i, v := range g.tiers {
			n.direct.hidTiers[i] += v
			n.direct.hidTierN[i] += g.tierN[i]
		}
	}
	*g = verGroup{}
}

type fileEntry struct {
	name         string // relative to the folder
	size         int64
	mod, created int64
	tier, btype  uint8
}

// fileHeap is a min-heap on size, so the smallest kept file is always at [0].
type fileHeap []fileEntry

func (h fileHeap) Len() int           { return len(h) }
func (h fileHeap) Less(i, j int) bool { return h[i].size < h[j].size }
func (h fileHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *fileHeap) Push(x any)        { *h = append(*h, x.(fileEntry)) }
func (h *fileHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

const maxExtsPerFolder = 48

func (n *node) addExt(ext string, size int64) {
	for i := range n.exts {
		if n.exts[i].ext == ext {
			n.exts[i].size += size
			n.exts[i].count++
			return
		}
	}
	if len(n.exts) >= maxExtsPerFolder && ext != "*" {
		n.addExt("*", size)
		return
	}
	n.exts = append(n.exts, extStat{strings.Clone(ext), size, 1})
}

func (n *node) addFile(b *listing.Blob, rel string, k int, now int64) {
	age := ageBucket(b.Modified, now)
	use := age
	if b.Accessed > b.Modified {
		use = ageBucket(b.Accessed, now)
	}
	n.direct.add(b.Size, b.Tier, age, use, b.Modified)
	n.addExt(extOf(rel), b.Size)
	e := fileEntry{size: b.Size, mod: b.Modified, created: b.Created, tier: b.Tier, btype: b.BlobType}
	switch {
	case k <= 0:
		n.restSize += b.Size
		n.restCount++
	case len(n.files) < k:
		e.name = strings.Clone(rel) // rel is cut from the full path, which would stay alive
		heap.Push(&n.files, e)
	case b.Size > n.files[0].size:
		n.restSize += n.files[0].size
		n.restCount++
		e.name = strings.Clone(rel)
		n.files[0] = e
		heap.Fix(&n.files, 0)
	default:
		n.restSize += b.Size
		n.restCount++
	}
}

func (n *node) sumChildren() {
	n.total, n.folders = n.direct, 0
	for _, d := range n.dirs {
		n.total.merge(&d.total)
		n.folders += d.folders
		if d.kind == kindFolder {
			n.folders++
		}
	}
}

// finalize computes totals and folder counts for n and everything below it.
func finalize(n *node) {
	for _, d := range n.dirs {
		finalize(d)
	}
	n.flushVersions()
	n.sumChildren()
}

// refreshUp recomputes n's totals and every ancestor's after n changed.
func refreshUp(n *node) {
	finalize(n)
	for a := n.parent; a != nil; a = a.parent {
		a.sumChildren()
	}
}

// path is the node's container-relative path: "" for containers and the account.
func (n *node) path() string { return strings.TrimSuffix(n.prefix, "/") }

func extOf(name string) string {
	if i := strings.Index(name, " · "); i >= 0 {
		name = name[:i]
	}
	base := name[strings.LastIndexByte(name, '/')+1:]
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i == len(base)-1 || len(base)-i-1 > 10 {
		return ""
	}
	e := base[i+1:]
	for k := 0; k < len(e); k++ {
		c := e[k]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return ""
		}
	}
	return strings.ToLower(e)
}

// ---------- scanner ----------

type dupKey struct {
	md5  [16]byte
	size int64
}

type dupGroup struct {
	Size  int64    `json:"size"`
	Count int      `json:"count"`
	Paths []string `json:"paths"` // container/path, at most maxDupPaths
}

const (
	dupMinSize  = 1 << 20
	maxDupPaths = 25
)

type scanner struct {
	c        *blobClient
	include  string
	versions bool
	topFiles int
	now      int64
	fatal    context.CancelCauseFunc
	single   bool       // one root: its failure ends the scan
	shallow  bool       // list only the roots' own blobs, not their sub-folders
	idx      *blobIndex // nil: keep no index (reports, tests)

	blobs, bytes, dirs, reqs, errs atomic.Int64
	hidden                         atomic.Int64 // bytes of versions, snapshots and soft-deleted items listed
	moved, movedBytes              atomic.Int64 // current blobs modified after the scan started
	dirEntries                     atomic.Int64 // directory entries (Data Lake accounts list them like blobs)
	refusedRoots                   atomic.Int64 // containers (roots) that refused access
	accessSeen                     atomic.Bool  // a blob carried a last access time: tracking is on

	mu      sync.Mutex
	errMsgs []string
	refusal error // the first refusal, for when nothing could be read
	dups    map[dupKey]*dupGroup
}

func newScanner(c *blobClient, include string, topFiles int, now int64, fatal context.CancelCauseFunc) *scanner {
	return &scanner{
		c: c, include: include, versions: strings.Contains(include, "versions"),
		topFiles: topFiles, now: now, fatal: fatal, dups: map[dupKey]*dupGroup{},
	}
}

// run lists everything under the root nodes (containers or folders) into them.
func (s *scanner) run(ctx context.Context, roots []*node, workers int) {
	tasks := make([]*walkTask, len(roots))
	for i, n := range roots {
		tasks[i] = &walkTask{cont: n.cont, prefix: n.prefix, v: n, root: true}
	}
	s.single = len(roots) == 1
	fns := walkFns{
		child: func(t *walkTask, p string) *walkTask {
			parent := t.v.(*node)
			name := strings.Clone(strings.TrimSuffix(strings.TrimPrefix(p, t.prefix), "/"))
			child := &node{name: name, kind: kindFolder, parent: parent, cont: parent.cont, prefix: p}
			parent.dirs = append(parent.dirs, child)
			s.dirs.Add(1)
			return &walkTask{cont: t.cont, prefix: p, v: child}
		},
		page: s.page,
		fail: s.fail,
	}
	if s.shallow {
		fns.child = func(t *walkTask, p string) *walkTask { return nil }
	}
	s.c.walk(ctx, s.include, workers, tasks, fns, &s.reqs)
}

func (s *scanner) page(t *walkTask, p *listing.Page) {
	n := t.v.(*node)
	var pageBytes, pageCount int64
	var dupCand []int
	var rec []byte
	if s.idx != nil {
		rec = make([]byte, 0, len(p.Blobs)*72)
	}
	for i := range p.Blobs {
		b := &p.Blobs[i]
		if b.IsDir {
			s.dirEntries.Add(1)
			continue
		}
		rel := strings.TrimPrefix(b.Name, t.prefix)
		switch {
		case b.Snapshot != "":
			rel += " · snapshot " + b.Snapshot
		case b.VersionID != "" && !b.IsCurrent:
			rel += " · version " + b.VersionID
		}
		if b.Deleted {
			rel += " · deleted"
		}
		if rec != nil {
			rec = appendRecord(rec, rel, b)
		}
		if s.versions && b.Name != n.ver.name { // versions are grouped by blob only when listed
			n.flushVersions()
			n.ver.name = strings.Clone(b.Name)
		}
		// Hidden items (versions, snapshots, soft-deleted) are measured apart;
		// sizes, tiers and ages in the tree are current blobs only.
		switch cat := hiddenCat(b); cat {
		case -1:
			n.ver.current = true
		case hidVersions:
			n.ver.size += b.Size
			n.ver.count++
			n.ver.tiers[b.Tier] += b.Size
			n.ver.tierN[b.Tier]++
			s.hidden.Add(b.Size)
			continue
		default:
			n.direct.addHidden(cat, b.Size, b.Tier)
			s.hidden.Add(b.Size)
			continue
		}
		n.addFile(b, rel, s.topFiles, s.now)
		if b.Accessed > 0 && !s.accessSeen.Load() {
			s.accessSeen.Store(true)
		}
		if b.Modified >= s.now {
			s.moved.Add(1)
			s.movedBytes.Add(b.Size)
		}
		pageBytes += b.Size
		pageCount++
		if b.HasMD5 && b.Size >= dupMinSize {
			dupCand = append(dupCand, i)
		}
	}
	if len(rec) > 0 {
		if sp, ok := s.idx.add(rec); ok {
			n.idx = append(n.idx, sp)
		}
	}
	s.blobs.Add(pageCount)
	s.bytes.Add(pageBytes)
	if len(dupCand) > 0 {
		s.mu.Lock()
		for _, i := range dupCand {
			b := &p.Blobs[i]
			k := dupKey{b.MD5, b.Size}
			g := s.dups[k]
			if g == nil {
				g = &dupGroup{Size: b.Size}
				s.dups[k] = g
			}
			g.Count++
			if len(g.Paths) < maxDupPaths {
				g.Paths = append(g.Paths, t.cont+"/"+b.Name)
			}
		}
		s.mu.Unlock()
	}
}

// fail records a folder that couldn't be listed. A sign-in Azure doesn't accept
// (401) ends the scan, as does the failure of a scan's only root. A refusal
// (403) doesn't: access can be given per container, and per folder in Data
// Lake, so the scan goes on with what can be read. If every container refuses,
// scanAll still lists them, with why in a note.
func (s *scanner) fail(t *walkTask, err error) {
	var re *azcore.ResponseError
	resp := errors.As(err, &re)
	if (t.root && s.single) || (resp && re.StatusCode == 401) {
		s.fatal(err)
		return
	}
	refused := resp && re.StatusCode == 403
	msg := shortErr(err)
	if refused {
		msg = "no access (" + re.ErrorCode + ")"
		if re.ErrorCode == "AuthorizationPermissionMismatch" {
			msg = "no access: needs a Storage Blob Data role here"
		}
		if t.root {
			s.refusedRoots.Add(1)
		}
	}
	t.v.(*node).failed = true
	s.errs.Add(1)
	s.mu.Lock()
	if refused && s.refusal == nil {
		s.refusal = err
	}
	if len(s.errMsgs) < 10 {
		where := t.cont + "/" + t.prefix
		s.errMsgs = append(s.errMsgs, strings.TrimSuffix(where, "/")+": "+msg)
	}
	s.mu.Unlock()
}

// duplicates returns groups of identical blobs, most wasted space first.
// dupTotals sums every group of duplicates; the list itself is capped.
type dupTotals struct {
	Groups int64 `json:"groups"`
	Copies int64 `json:"copies"` // extra copies: blobs beyond the first in each group
	Wasted int64 `json:"wasted"` // their bytes
}

func (s *scanner) duplicates() ([]*dupGroup, dupTotals) {
	var out []*dupGroup
	var tot dupTotals
	for _, g := range s.dups {
		if g.Count > 1 {
			out = append(out, g)
			tot.Groups++
			tot.Copies += int64(g.Count - 1)
			tot.Wasted += g.Size * int64(g.Count-1)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Size*int64(out[i].Count-1) > out[j].Size*int64(out[j].Count-1)
	})
	if len(out) > 2000 {
		out = out[:2000]
	}
	return out, tot
}

// ---------- tree lookups and edits ----------

// find resolves a container and container-relative path to a node in the tree.
// For a file it returns the folder holding it and the index of its entry.
func find(root *node, cont, path string) (n *node, file int) {
	n = root
	if root.kind == kindAccount {
		n = nil
		for _, d := range root.dirs {
			if d.name == cont {
				n = d
				break
			}
		}
		if n == nil {
			return nil, -1
		}
	} else if root.cont != cont {
		return nil, -1
	}
	rel := path
	if n.prefix != "" {
		if path+"/" == n.prefix {
			return n, -1
		}
		if !strings.HasPrefix(path, n.prefix) {
			return nil, -1
		}
		rel = strings.TrimPrefix(path, n.prefix)
	}
	if rel == "" {
		return n, -1
	}
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		var next *node
		for _, d := range n.dirs {
			if d.name == p {
				next = d
				break
			}
		}
		if next != nil {
			n = next
			continue
		}
		rest := strings.Join(parts[i:], "/")
		for fi := range n.files {
			if n.files[fi].name == rest {
				return n, fi
			}
		}
		return nil, -1
	}
	return n, -1
}

// adopt moves the content of a freshly scanned node into n, keeping n's place in the tree.
func (n *node) adopt(fresh *node) {
	n.dirs, n.files, n.exts, n.idx = fresh.dirs, fresh.files, fresh.exts, fresh.idx
	n.direct, n.failed = fresh.direct, fresh.failed
	n.restSize, n.restCount = fresh.restSize, fresh.restCount
	for _, d := range n.dirs {
		d.parent = n
	}
	refreshUp(n)
}

// adoptShallow takes only the blobs directly in the folder, keeping its sub-folders.
func (n *node) adoptShallow(fresh *node) {
	n.files, n.exts, n.direct, n.idx = fresh.files, fresh.exts, fresh.direct, fresh.idx
	n.restSize, n.restCount = fresh.restSize, fresh.restCount
	refreshUp(n)
}

func (n *node) remove() {
	p := n.parent
	if p == nil {
		return
	}
	for i, d := range p.dirs {
		if d == n {
			p.dirs = append(p.dirs[:i], p.dirs[i+1:]...)
			break
		}
	}
	refreshUp(p)
}

// ---------- changes since a time ----------

type sinceCount struct {
	Blobs int64 `json:"blobs"`
	Bytes int64 `json:"bytes"`
}

// changesSince counts current blobs created, and modified, at or after t
// (Unix seconds), reading every blob from the index.
func changesSince(root *node, ix *blobIndex, t int64) (created, modified sinceCount, ok bool) {
	if ix == nil || ix.bad.Load() {
		return
	}
	var buf []byte
	ok = true
	var walk func(n *node)
	walk = func(n *node) {
		if err := ix.each(n.idx, &buf, func(r *record) {
			if r.flags != 0 {
				return
			}
			if r.created >= t {
				created.Blobs++
				created.Bytes += r.size
			}
			if r.mod >= t {
				modified.Blobs++
				modified.Bytes += r.size
			}
		}); err != nil {
			ok = false
		}
		for _, d := range n.dirs {
			walk(d)
		}
	}
	walk(root)
	return
}

// ---------- search ----------

type searchQuery struct {
	Q         string   `json:"q"`
	Exts      []string `json:"exts"`
	Tiers     []int    `json:"tiers"`
	MinSize   int64    `json:"minSize"`
	MaxSize   int64    `json:"maxSize"`
	ModAfter  int64    `json:"modAfter"`
	ModBefore int64    `json:"modBefore"`
	Cont      string   `json:"cont"`
	Path      string   `json:"path"`
	Sort      string   `json:"sort"` // size (default), mod (oldest first), -mod, name
	Limit     int      `json:"limit"`
	State     string   `json:"state"` // see stateOK
}

// Search states: which items to return. "" means current blobs only.
func stateOK(state string, flags uint8) bool {
	switch state {
	case "", "current":
		return flags == 0
	case "versions":
		return flags&recVersion != 0 && flags&recDeleted == 0
	case "snapshots":
		return flags&recSnapshot != 0 && flags&recDeleted == 0
	case "deleted":
		return flags&recDeleted != 0
	case "hidden":
		return flags != 0
	}
	return true // "all"
}

type searchHit struct {
	Cont    string `json:"cont"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Mod     int64  `json:"mod"`
	Created int64  `json:"created,omitempty"`
	Tier    uint8  `json:"tier"`
	Type    uint8  `json:"btype"`
	Folder  bool   `json:"folder,omitempty"`
	Count   int64  `json:"count,omitempty"`
	Flags   uint8  `json:"flags,omitempty"` // rec* flags: version, snapshot, deleted
}

type searchResult struct {
	Total      int64       `json:"total"`
	TotalBytes int64       `json:"totalBytes"`
	Items      []searchHit `json:"items"`
	Folders    []searchHit `json:"folders"`
	Partial    bool        `json:"partial"` // some folders hold blobs not kept by name
	// Blobs counts every blob in the searched scope; Unindexed of them were
	// summed into folder totals, not kept by name, so no search can list them.
	Blobs          int64 `json:"blobs"`
	Unindexed      int64 `json:"unindexed"`
	UnindexedBytes int64 `json:"unindexedBytes"`
}

// regexOf reads a query written as /pattern/ as a regular expression,
// matched case-insensitively against the full path.
func regexOf(q string) (*regexp.Regexp, bool, error) {
	q = strings.TrimSpace(q)
	if len(q) < 3 || q[0] != '/' || q[len(q)-1] != '/' {
		return nil, false, nil
	}
	re, err := regexp.Compile("(?i)" + q[1:len(q)-1])
	if err != nil {
		err = errors.New(strings.ReplaceAll(err.Error(), "(?i)", ""))
	}
	return re, true, err
}

func matcher(q string) func(name, path string) bool {
	if re, ok, err := regexOf(q); ok && err == nil {
		return func(name, path string) bool { return re.MatchString(path) }
	}
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return func(string, string) bool { return true }
	}
	if strings.ContainsAny(q, "*?") {
		full := strings.Contains(q, "/")
		return func(name, path string) bool {
			if full {
				return globMatch(q, path)
			}
			return globMatch(q, name)
		}
	}
	return func(name, path string) bool { return strings.Contains(path, q) }
}

// globMatch matches * (any run of characters) and ? (one character).
func globMatch(p, s string) bool {
	px, sx, starP, starS := 0, 0, -1, 0
	for sx < len(s) {
		switch {
		case px < len(p) && (p[px] == '?' || p[px] == s[sx]):
			px++
			sx++
		case px < len(p) && p[px] == '*':
			starP, starS = px, sx
			px++
		case starP >= 0:
			starS++
			px, sx = starP+1, starS
		default:
			return false
		}
	}
	for px < len(p) && p[px] == '*' {
		px++
	}
	return px == len(p)
}

// search finds blobs in the tree. With the scan's index (ix) it sees every
// blob; without one, only those each folder keeps by name, and it says how
// many it could not see.
func search(root *node, q searchQuery, ix *blobIndex) searchResult {
	if ix != nil && ix.bad.Load() {
		ix = nil
	}
	if q.Limit <= 0 || q.Limit > 20000 {
		q.Limit = 5000
	}
	start := root
	if q.Cont != "" {
		if n, fi := find(root, q.Cont, q.Path); n != nil && fi < 0 {
			start = n
		}
	}
	match := matcher(q.Q)
	exts := map[string]bool{}
	for _, e := range q.Exts {
		exts[strings.ToLower(strings.TrimPrefix(e, "."))] = true
	}
	tiers := map[uint8]bool{}
	for _, t := range q.Tiers {
		tiers[uint8(t)] = true
	}
	// less orders the heap so its top is the hit that drops out first.
	less := func(a, b *searchHit) bool { return a.Size < b.Size }
	switch q.Sort {
	case "mod": // oldest first
		less = func(a, b *searchHit) bool { return a.Mod > b.Mod }
	case "-mod":
		less = func(a, b *searchHit) bool { return a.Mod < b.Mod }
	case "name":
		less = func(a, b *searchHit) bool { return a.Cont+"/"+a.Path > b.Cont+"/"+b.Path }
	}
	h := &hitHeap{less: less}
	var res searchResult
	var folders []searchHit
	var buf []byte
	var walk func(n *node)
	walk = func(n *node) {
		p := n.path()
		lp := strings.ToLower(n.cont + "/" + p)
		if n.kind == kindFolder && q.Q != "" && match(strings.ToLower(n.name), lp) {
			folders = append(folders, searchHit{Cont: n.cont, Path: p, Size: n.total.size, Mod: n.total.newest, Folder: true, Count: n.total.count})
		}
		consider := func(name string, size, mod, created int64, tier, btype, flags uint8) {
			if !stateOK(q.State, flags) || size < q.MinSize || (q.MaxSize > 0 && size > q.MaxSize) ||
				(q.ModAfter > 0 && mod < q.ModAfter) || (q.ModBefore > 0 && mod >= q.ModBefore) ||
				(len(tiers) > 0 && !tiers[tier]) || (len(exts) > 0 && !exts[extOf(name)]) {
				return
			}
			lname := strings.ToLower(name)
			if !match(lname, lp+"/"+lname) {
				return
			}
			full := name
			if p != "" {
				full = p + "/" + name
			}
			res.Total++
			res.TotalBytes += size
			hit := searchHit{Cont: n.cont, Path: full, Size: size, Mod: mod, Created: created, Tier: tier, Type: btype, Flags: flags}
			if h.Len() < q.Limit {
				heap.Push(h, hit)
			} else if less(&h.items[0], &hit) {
				h.items[0] = hit
				heap.Fix(h, 0)
			}
		}
		if ix != nil {
			if err := ix.each(n.idx, &buf, func(r *record) { consider(r.name, r.size, r.mod, r.created, r.tier, r.btype, r.flags) }); err != nil {
				res.Partial = true
				res.Unindexed += n.direct.count
				res.UnindexedBytes += n.direct.size
			}
		} else {
			if n.restCount > 0 {
				res.Partial = true
				res.Unindexed += n.restCount
				res.UnindexedBytes += n.restSize
			}
			for i := range n.files {
				f := &n.files[i]
				consider(f.name, f.size, f.mod, f.created, f.tier, f.btype, 0)
			}
		}
		for _, d := range n.dirs {
			walk(d)
		}
	}
	walk(start)
	res.Blobs = start.total.count
	res.Items = make([]searchHit, h.Len())
	for i := len(res.Items) - 1; i >= 0; i-- {
		res.Items[i] = heap.Pop(h).(searchHit)
	}
	sort.Slice(folders, func(i, j int) bool { return folders[i].Size > folders[j].Size })
	if len(folders) > 200 {
		folders = folders[:200]
	}
	res.Folders = folders
	return res
}

type hitHeap struct {
	items []searchHit
	less  func(a, b *searchHit) bool
}

func (h *hitHeap) Len() int           { return len(h.items) }
func (h *hitHeap) Less(i, j int) bool { return h.less(&h.items[i], &h.items[j]) }
func (h *hitHeap) Swap(i, j int)      { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *hitHeap) Push(x any)         { h.items = append(h.items, x.(searchHit)) }
func (h *hitHeap) Pop() any {
	x := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return x
}

// ---------- whole-tree summaries ----------

type stat struct {
	size, count int64
}

func extTotals(n *node, m map[string]*stat) map[string]*stat {
	if m == nil {
		m = map[string]*stat{}
	}
	for _, e := range n.exts {
		s := m[e.ext]
		if s == nil {
			s = &stat{}
			m[e.ext] = s
		}
		s.size += e.size
		s.count += e.count
	}
	for _, d := range n.dirs {
		extTotals(d, m)
	}
	return m
}

func shortErr(err error) string {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		if re.ErrorCode != "" {
			return strings.TrimSpace(re.ErrorCode) + " (HTTP " + strconv.Itoa(re.StatusCode) + ")"
		}
		return "HTTP " + strconv.Itoa(re.StatusCode)
	}
	return err.Error()
}
