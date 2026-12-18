package app

import (
	"bufio"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DaanvS151/wastegate/web"
)

// result is one finished (or stopped) scan.
type result struct {
	root       *node
	account    string
	scope      string // account/container/folder, for display
	auth       string
	started    time.Time
	seconds    float64
	reqs       int64
	errs       int64
	errMsgs    []string
	partial    bool
	include    string
	topFiles   int
	hns        bool
	dups       []*dupGroup
	dupTotals  dupTotals
	dupsStale  bool
	rev        int               // bumped on every change to the tree
	idx        *blobIndex        // every blob listed, for search; nil in reports
	moved      sinceCount        // current blobs modified while the scan ran
	noVersions bool              // the account can't list versions (Data Lake)
	access     bool              // blobs carried last access times: Hot data is aged by last use
	accessNote string            // set when no container could be read: why
	relisted   map[string]relist // container/folder → when it was listed again after the scan
	dirEntries int64             // directory entries listed (Data Lake)
	throttles  int               // times Azure answered "too busy" during the scan
	diag       *diagnostics      // computed on request, for diagRev
	diagRev    int
	savedStamp string // set when the scan is saved on disk, or was loaded from there
	fromDisk   bool   // opened from a saved scan, not listed now
}

// newNonce returns a fresh nonce for a page's scripts.
func newNonce() string {
	b := make([]byte, 18)
	cryptoRand(b)
	return base64.StdEncoding.EncodeToString(b)
}

// livePolicy is the app page's Content-Security-Policy. Its own scripts carry
// the nonce, new for every response: markup that got in any other way, a blob
// name say, can't run script.
func livePolicy(nonce string) string {
	return "default-src 'self'; script-src 'nonce-" + nonce + "'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; " +
		"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

// reportPolicy is a report's, carried in the file: as for the app, and a
// report reaches nothing outside itself.
func reportPolicy(nonce string) string {
	return "default-src 'none'; script-src 'nonce-" + nonce + "'; style-src 'unsafe-inline'; img-src data: blob:; " +
		"object-src 'none'; base-uri 'none'; form-action 'none'"
}

// uiPage renders the app shell with its CSS and scripts inlined, and the given
// boot data (live: settings; static report: everything). Its scripts carry
// nonce; a report, with no server to send the policy, carries it in a meta tag.
func uiPage(nonce string, report bool, boot func(w *bufio.Writer)) func(w io.Writer) error {
	return func(out io.Writer) error {
		read := func(name string) string {
			b, err := web.Files.ReadFile(name)
			if err != nil {
				panic(err)
			}
			return string(b)
		}
		dataURL := func(name, mime string) string {
			return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString([]byte(read(name)))
		}
		css := strings.NewReplacer("__LOGO_URL__", dataURL("logo.webp", "image/webp"), "__LOGO_LG_URL__", dataURL("logo-lg.webp", "image/webp")).Replace(read("app.css"))
		page := read("index.html")
		page = strings.ReplaceAll(page, "<script>", `<script nonce="`+nonce+`">`)
		if report {
			page = strings.Replace(page, `<meta charset="utf-8">`, `<meta charset="utf-8">`+"\n"+`<meta http-equiv="Content-Security-Policy" content="`+reportPolicy(nonce)+`">`, 1)
		}
		page = strings.Replace(page, "__MARK_URL__", dataURL("mark.png", "image/png"), 1)
		page = strings.Replace(page, "/*__CSS__*/", css, 1)
		before, after, _ := strings.Cut(page, "/*__BOOT__*/null")
		js := read("app.js")
		w := bufio.NewWriterSize(out, 1<<20)
		w.WriteString(before)
		boot(w)
		after = strings.Replace(after, "/*__JS__*/", js, 1)
		w.WriteString(after)
		return w.Flush()
	}
}

func writeJSON(w *bufio.Writer, v any) {
	b, _ := json.Marshal(v) // escapes <, > and & so it is safe inside <script>
	w.Write(b)
}

// writeData writes the scan as the UI reads it:
//
//	{"meta":{...},"exts":[[ext,bytes,blobs],...],"dups":[...],"tree":FOLDER}
//
// FOLDER is {"n":name,"k":kind,"s":bytes,"c":blobs,"d":folders,"m":newest,"o":oldest,
// "t":[bytes by tier],"a":[bytes by age],"h":[Hot bytes by age],"q":[Cool bytes by age],
// "f":1 if listing failed,"v":[hidden bytes by category],"vc":[hidden items by category],
// "vt":[hidden bytes by tier],"x":[children]}; a file is [name,bytes,tier,modified,blobType,created];
// leftover blobs summed per folder are [bytes,blobs]. Children are biggest first.
func (r *result) writeData(w *bufio.Writer, maxNodes int, extra map[string]any) {
	threshold, prune := pruneThreshold(r.root, maxNodes)
	prunedBelow := int64(-1)
	if prune {
		prunedBelow = threshold
	}
	rootKind := r.root.kind
	meta := map[string]any{
		"version": version, "about": aboutBasics(), "account": r.account, "scope": r.scope, "auth": r.auth,
		"cont": r.root.cont, "prefix": r.root.prefix, "rootKind": rootKind,
		"started": r.started.UTC().Format(time.RFC3339), "now": r.started.Unix(), "seconds": r.seconds,
		"blobs": r.root.total.count, "bytes": r.root.total.size, "folders": r.root.folders,
		"requests": r.reqs, "errors": r.errs, "errorSamples": r.errMsgs, "partial": r.partial,
		"include": r.include, "topFiles": r.topFiles, "prunedBelow": prunedBelow, "hns": r.hns,
		"rev": r.rev, "dupsStale": r.dupsStale, "ageLabels": ageLabels,
		"hidLabels": hidLabels, "hiddenMeasured": hiddenMeasured(r.include), "hidden": r.root.total.hiddenSize(),
		"moved": r.moved, "indexed": r.idx != nil, "versionsUnsupported": r.noVersions, "dupTotals": r.dupTotals, "throttles": r.throttles, "saved": r.savedStamp, "fromDisk": r.fromDisk, "dirEntries": r.dirEntries, "accessNote": r.accessNote, "access": r.access,
	}
	w.WriteString(`{"meta":`)
	writeJSON(w, meta)
	w.WriteString(`,"exts":`)
	writeJSON(w, statRows(extTotals(r.root, nil), 300))
	w.WriteString(`,"dups":`)
	dups := r.dups
	if dups == nil {
		dups = []*dupGroup{}
	}
	writeJSON(w, dups)
	for k, v := range extra {
		w.WriteString(`,` + strconv.Quote(k) + `:`)
		writeJSON(w, v)
	}
	w.WriteString(`,"tree":`)
	writeNode(w, r.root, threshold, prune)
	w.WriteByte('}')
}

func statRows(m map[string]*stat, limit int) [][3]any {
	rows := make([][3]any, 0, len(m))
	for k, v := range m {
		rows = append(rows, [3]any{k, v.size, v.count})
	}
	slices.SortFunc(rows, func(a, b [3]any) int { return cmp.Compare(b[1].(int64), a[1].(int64)) })
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows
}

// pruneThreshold returns the size at or below which items are summed into their
// folder's leftover entry, so the report holds at most maxNodes items.
func pruneThreshold(root *node, maxNodes int) (int64, bool) {
	var sizes []int64
	var walk func(n *node)
	walk = func(n *node) {
		for _, d := range n.dirs {
			sizes = append(sizes, d.total.size)
			walk(d)
		}
		for _, f := range n.files {
			sizes = append(sizes, f.size)
		}
	}
	walk(root)
	if maxNodes <= 0 || len(sizes) <= maxNodes {
		return 0, false
	}
	slices.SortFunc(sizes, func(a, b int64) int { return cmp.Compare(b, a) })
	return sizes[maxNodes], true
}

func writeInts(w *bufio.Writer, key string, a []int64) {
	zero := true
	for _, v := range a {
		if v != 0 {
			zero = false
			break
		}
	}
	if zero && key != "t" {
		return
	}
	w.WriteString(`,"` + key + `":[`)
	for i, v := range a {
		if i > 0 {
			w.WriteByte(',')
		}
		w.WriteString(strconv.FormatInt(v, 10))
	}
	w.WriteByte(']')
}

func writeNode(w *bufio.Writer, n *node, threshold int64, prune bool) {
	type kid struct {
		d    *node
		f    *fileEntry
		size int64
	}
	keep := func(size int64) bool { return !prune || size > threshold }
	kids := make([]kid, 0, len(n.dirs)+len(n.files)+1)
	aggSize, aggCount := n.restSize, n.restCount
	for _, d := range n.dirs {
		if keep(d.total.size) || d.kind == kindContainer {
			kids = append(kids, kid{d: d, size: d.total.size})
		} else {
			aggSize += d.total.size
			aggCount += d.total.count
		}
	}
	for i := range n.files {
		f := &n.files[i]
		if keep(f.size) {
			kids = append(kids, kid{f: f, size: f.size})
		} else {
			aggSize += f.size
			aggCount++
		}
	}
	if aggCount > 0 {
		kids = append(kids, kid{size: aggSize})
	}
	slices.SortStableFunc(kids, func(a, b kid) int { return cmp.Compare(b.size, a.size) })

	t := &n.total
	w.WriteString(`{"n":`)
	writeJSON(w, n.name)
	if n.kind != kindFolder {
		w.WriteString(`,"k":` + strconv.Itoa(int(n.kind)))
	}
	w.WriteString(`,"s":` + strconv.FormatInt(t.size, 10) + `,"c":` + strconv.FormatInt(t.count, 10) +
		`,"d":` + strconv.FormatInt(n.folders, 10) + `,"m":` + strconv.FormatInt(t.newest, 10) +
		`,"o":` + strconv.FormatInt(t.oldest, 10))
	writeInts(w, "t", t.tiers[:])
	writeInts(w, "a", t.ages[:])
	writeInts(w, "h", t.hot[:])
	writeInts(w, "q", t.cool[:])
	writeInts(w, "v", t.hid[:])
	writeInts(w, "vc", t.hidCount[:])
	writeInts(w, "vt", t.hidTiers[:])
	writeInts(w, "tc", t.tierCount[:])
	writeInts(w, "vtc", t.hidTierN[:])
	if n.failed {
		w.WriteString(`,"f":1`)
	}
	w.WriteString(`,"x":[`)
	for i, k := range kids {
		if i > 0 {
			w.WriteByte(',')
		}
		switch {
		case k.d != nil:
			writeNode(w, k.d, threshold, prune)
		case k.f != nil:
			w.WriteByte('[')
			writeJSON(w, k.f.name)
			w.WriteString("," + strconv.FormatInt(k.f.size, 10) + "," + strconv.Itoa(int(k.f.tier)) + "," +
				strconv.FormatInt(k.f.mod, 10) + "," + strconv.Itoa(int(k.f.btype)) + "," + strconv.FormatInt(k.f.created, 10) + "]")
		default:
			w.WriteString("[" + strconv.FormatInt(aggSize, 10) + "," + strconv.FormatInt(aggCount, 10) + "]")
		}
	}
	w.WriteString("]}")
}

// relist is when a folder was listed again after the scan (after the app's own
// uploads and edits, say): own is its own blobs, all is everything under it.
// relist is when a folder was listed again since the scan, on Azure's clock:
// its own blobs (own) or everything under it (all).
type relist struct{ own, all time.Time }

// reviewedAsOf returns, for a blob, the time the tree's knowledge of it dates
// from, on Azure's clock: when the scan started, or later when its folder was
// listed again. A blob modified after that wasn't seen. Zero when unknown.
// Call with the app's lock held: what it returns may be used without.
func (r *result) reviewedAsOf(c *blobClient) func(cont, name string) time.Time {
	start, re := r.started, maps.Clone(r.relisted)
	return func(cont, name string) time.Time {
		if start.IsZero() {
			return time.Time{}
		}
		t, dir := c.azureTime(start), name
		for own := true; ; own = false {
			if i := strings.LastIndexByte(dir, '/'); i >= 0 {
				dir = dir[:i]
			} else {
				dir = ""
			}
			if x, ok := re[cont+"/"+dir]; ok {
				if x.all.After(t) {
					t = x.all
				}
				if own && x.own.After(t) {
					t = x.own
				}
			}
			if dir == "" {
				return t
			}
		}
	}
}
