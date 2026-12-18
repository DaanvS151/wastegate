package app

// Operations on blobs: properties, download (zip or to a folder), delete,
// access-tier changes and refreshes, run as jobs that report progress.

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// opItem is one file, folder or container the user picked.
type opItem struct {
	Cont  string `json:"cont"`
	Path  string `json:"path"`
	Kind  string `json:"kind"` // file, folder, container
	Size  int64  `json:"size"`
	Count int64  `json:"count"`
}

func (it opItem) prefix() string {
	if it.Kind == "container" || it.Path == "" {
		return ""
	}
	return it.Path + "/"
}

// ---------- jobs ----------

type job struct {
	mu         sync.Mutex
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Title      string    `json:"title"`
	Status     string    `json:"status"` // running, done, failed, canceled
	Done       int64     `json:"done"`
	Total      int64     `json:"total"`
	Bytes      int64     `json:"bytes"`
	TotalBytes int64     `json:"totalBytes"`
	Failed     int64     `json:"failed"`
	Skipped    int64     `json:"skipped"`
	Errors     []string  `json:"errors"`
	Message    string    `json:"message"`
	Dest       string    `json:"dest,omitempty"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended,omitzero"`
	cancel     context.CancelFunc
	last       time.Time
	hub        *hub
	act        *actionRec    // the change's entry in the action log, if it changes Azure
	ended      chan struct{} // closed when the job has ended
}

// wait blocks until the job has ended.
func (j *job) wait() { <-j.ended }

func (j *job) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]any{
		"id": j.ID, "kind": j.Kind, "title": j.Title, "status": j.Status, "done": j.Done, "total": j.Total,
		"bytes": j.Bytes, "totalBytes": j.TotalBytes, "failed": j.Failed, "skipped": j.Skipped,
		"errors": j.Errors, "message": j.Message, "dest": j.Dest, "started": j.Started, "ended": j.Ended,
		"action": j.act.id(),
	}
}

func (j *job) emit(force bool) {
	j.mu.Lock()
	if !force && time.Since(j.last) < 200*time.Millisecond {
		j.mu.Unlock()
		return
	}
	j.last = time.Now()
	j.mu.Unlock()
	s := j.snapshot()
	s["type"] = "job"
	j.hub.send(s)
}

func (j *job) add(done, bytes int64) {
	j.mu.Lock()
	j.Done += done
	j.Bytes += bytes
	j.mu.Unlock()
	j.emit(false)
}

func (j *job) skip(bytes int64) {
	j.mu.Lock()
	j.Done++
	j.Skipped++
	j.Bytes += bytes
	j.mu.Unlock()
	j.emit(false)
}

func (j *job) failOne(what string, err error) {
	j.mu.Lock()
	j.Failed++
	if len(j.Errors) < 20 {
		j.Errors = append(j.Errors, what+": "+shortErr(err))
	}
	j.mu.Unlock()
	j.emit(false)
}

type jobManager struct {
	mu   sync.Mutex
	jobs []*job
	seq  int
	hub  *hub
}

func (m *jobManager) start(kind, title string, total, totalBytes int64, fn func(ctx context.Context, j *job) error) *job {
	return m.startWith(kind, title, total, totalBytes, nil, fn)
}

// startWith runs a job that changes Azure, recorded in the action log as act:
// when the job ends, so does the action, with the job's counts.
func (m *jobManager) startWith(kind, title string, total, totalBytes int64, act *actionRec, fn func(ctx context.Context, j *job) error) *job {
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.seq++
	j := &job{ID: strconv.Itoa(m.seq), Kind: kind, Title: title, Status: "running", Total: total, TotalBytes: totalBytes,
		Started: time.Now(), cancel: cancel, hub: m.hub, Errors: []string{}, act: act, ended: make(chan struct{})}
	m.jobs = append(m.jobs, j)
	m.mu.Unlock()
	if act != nil { // a record that can't be written stops the change
		act.mu.Lock()
		act.stop = cancel
		act.mu.Unlock()
	}
	j.emit(true)
	go func() {
		defer cancel()
		// Nothing changes that couldn't be recorded, so reviewed and undone.
		err := act.ready()
		if err == nil {
			err = fn(ctx, j)
		}
		logErr := j.act.logError()
		j.mu.Lock()
		e := jobEnd{at: time.Now(), message: j.Message}
		switch {
		case logErr != "" && j.Done+j.Failed > 0:
			e.status = "failed"
			e.message = "Stopped: the action log couldn't be written (" + logErr + "). What was changed before that is recorded."
		case ctx.Err() != nil:
			e.status = "canceled"
		case err != nil:
			e.status = "failed"
			e.message = explain(err).Error()
		case j.Failed > 0:
			e.status = "failed"
			if e.message == "" {
				e.message = fmt.Sprintf("%d of %d failed", j.Failed, j.Done+j.Failed)
			}
		default:
			e.status = "done"
		}
		if logErr != "" && e.message == "" {
			e.message = "Not everything could be written to the action log: " + logErr
		}
		j.mu.Unlock()
		// The record is complete before the job shows as ended.
		j.act.finish(j, e)
		j.mu.Lock()
		j.Status, j.Message, j.Ended = e.status, e.message, e.at
		j.mu.Unlock()
		close(j.ended)
		j.emit(true)
		if j.act != nil {
			j.hub.send(map[string]any{"type": "actions"})
		}
	}()
	return j
}

func (m *jobManager) list() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, 0, len(m.jobs))
	for i := len(m.jobs) - 1; i >= 0; i-- {
		out = append(out, m.jobs[i].snapshot())
	}
	return out
}

func (m *jobManager) get(id string) *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

func (m *jobManager) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		j.mu.Lock()
		r := j.Status == "running"
		j.mu.Unlock()
		if r {
			return true
		}
	}
	return false
}

// pool runs functions with bounded concurrency.
type pool struct {
	sem chan struct{}
	wg  sync.WaitGroup
}

func newPool(n int) *pool { return &pool{sem: make(chan struct{}, n)} }

func (p *pool) Go(ctx context.Context, fn func()) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	p.wg.Add(1)
	go func() {
		defer func() { <-p.sem; p.wg.Done() }()
		fn()
	}()
}

func (p *pool) Wait() { p.wg.Wait() }

// ---------- job API ----------

type jobReq struct {
	Kind         string   `json:"kind"` // delete, tier, download, refresh
	Items        []opItem `json:"items"`
	Tier         string   `json:"tier"`
	Priority     string   `json:"priority"`
	TierOpts     tierOpts `json:"tierOpts"`
	Dest         string   `json:"dest"`
	SkipExisting bool     `json:"skipExisting"`
}

func (a *app) apiJobStart(w http.ResponseWriter, r *http.Request) {
	var req jobReq
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil || len(req.Items) == 0 {
		fail(w, 400, errors.New("nothing to do"))
		return
	}
	var total, bytes int64
	for _, it := range req.Items {
		if it.Kind == "file" {
			it.Count = 1
		}
		total += max(it.Count, 1)
		bytes += it.Size
	}
	what := describe(req.Items)
	if req.Kind == "delete" || req.Kind == "tier" {
		if err := readOnly(conn); err != nil {
			fail(w, 403, err)
			return
		}
	}
	var j *job
	switch req.Kind {
	case "delete":
		title := "Delete " + what
		rec := a.beginAction(conn, action{Kind: "delete", Title: title, Items: req.Items, Baseline: a.baselineOf(conn)})
		// The review was of the tree: what changed after it was listed isn't deleted.
		var asOf func(cont, name string) time.Time
		a.mu.RLock()
		if a.res != nil {
			asOf = a.res.reviewedAsOf(conn.client)
		}
		a.mu.RUnlock()
		j = a.jobs.startWith("delete", title, total, bytes, rec, func(ctx context.Context, j *job) error {
			return a.runDelete(ctx, j, conn, req.Items, rec, asOf)
		})
	case "tier":
		t := strings.ToLower(req.Tier)
		if t != "" {
			t = strings.ToUpper(t[:1]) + t[1:]
		}
		if listing.TierCode(t) == 0 || listing.TierCode(t) == 5 {
			fail(w, 400, fmt.Errorf("unknown tier %q", req.Tier))
			return
		}
		title := "Move " + what + " to " + t
		opts := req.TierOpts
		rec := a.beginAction(conn, action{Kind: "tier", Title: title, Items: req.Items, Tier: t, TierOpts: &opts, Baseline: a.baselineOf(conn)})
		j = a.jobs.startWith("tier", title, total, bytes, rec, func(ctx context.Context, j *job) error {
			return a.runTier(ctx, j, conn, req.Items, t, req.Priority, req.TierOpts, rec)
		})
	case "download":
		dest, err := downloadDir(req.Dest, conn.Account)
		if err != nil {
			fail(w, 400, err)
			return
		}
		a.mu.Lock()
		a.downloads[filepath.Clean(dest)] = true
		a.mu.Unlock()
		j = a.jobs.start("download", "Download "+what, total, bytes, func(ctx context.Context, j *job) error {
			return a.runDownload(ctx, j, conn, req.Items, dest, req.SkipExisting)
		})
		j.Dest = dest
	case "refresh":
		j = a.jobs.start("refresh", "Refresh "+what, total, bytes, func(ctx context.Context, j *job) error {
			for _, it := range req.Items {
				if err := a.rescan(ctx, it.Cont, it.Path, false); err != nil {
					return err
				}
				j.add(max(it.Count, 1), it.Size)
			}
			return nil
		})
	default:
		fail(w, 400, fmt.Errorf("unknown job %q", req.Kind))
		return
	}
	writeJSONResp(w, map[string]string{"id": j.ID})
}

func describe(items []opItem) string {
	if len(items) == 1 {
		it := items[0]
		name := it.Path
		if i := strings.LastIndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		}
		if it.Kind == "container" {
			name = it.Cont
		}
		return strconv.Quote(name)
	}
	return fmt.Sprintf("%d items", len(items))
}

func (a *app) apiJobCancel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	readBody(r, &req)
	if j := a.jobs.get(req.ID); j != nil {
		j.cancel()
	}
	writeJSONResp(w, map[string]bool{"ok": true})
}

func (a *app) apiJobClear(w http.ResponseWriter, r *http.Request) {
	m := a.jobs
	m.mu.Lock()
	keep := m.jobs[:0]
	for _, j := range m.jobs {
		j.mu.Lock()
		if j.Status == "running" {
			keep = append(keep, j)
		}
		j.mu.Unlock()
	}
	m.jobs = keep
	m.mu.Unlock()
	writeJSONResp(w, map[string]bool{"ok": true})
}

// ---------- tree updates after a change ----------

type treeChange struct {
	remove  []opItem // folders and containers that are gone
	shallow []opItem // folders whose own blobs changed
	deep    []opItem // folders to list again completely
}

func parentOf(it opItem) opItem {
	p := ""
	if i := strings.LastIndexByte(it.Path, '/'); i >= 0 {
		p = it.Path[:i]
	}
	kind := "folder"
	if p == "" {
		kind = "container"
	}
	return opItem{Cont: it.Cont, Path: p, Kind: kind}
}

func (a *app) applyChange(ctx context.Context, ch treeChange) {
	a.mu.Lock()
	if a.res != nil {
		for _, it := range ch.remove {
			if n, fi := find(a.res.root, it.Cont, it.Path); n != nil && fi < 0 && n != a.res.root {
				n.remove()
			}
		}
		a.rev++
		a.res.rev = a.rev
		a.res.dupsStale = true
	}
	a.mu.Unlock()
	seen := map[string]bool{}
	for _, it := range ch.deep {
		if k := it.Cont + "/" + it.Path; !seen[k] {
			seen[k] = true
			a.rescan(ctx, it.Cont, it.Path, false)
		}
	}
	for _, it := range ch.shallow {
		if k := it.Cont + "/" + it.Path; !seen[k] {
			seen[k] = true
			a.rescan(ctx, it.Cont, it.Path, true)
		}
	}
	a.hub.send(map[string]any{"type": "tree"})
}

// rescan lists one folder again (only its own blobs when shallow) and puts the
// result into the tree.
func (a *app) rescan(ctx context.Context, cont, p string, shallow bool) error {
	a.mu.RLock()
	res, conn := a.res, a.conn
	var n *node
	if res != nil {
		n, _ = find(res.root, cont, p)
	}
	a.mu.RUnlock()
	if res == nil || n == nil {
		return nil
	}
	if n.kind == kindAccount {
		a.startScan(conn)
		return nil
	}
	fresh := &node{name: n.name, kind: n.kind, cont: n.cont, prefix: n.prefix}
	dates := &dateSink{}
	sctx, cancel := context.WithCancelCause(context.WithValue(ctx, dateSinkKey{}, dates))
	defer cancel(nil)
	s := newScanner(conn.client, res.include, res.topFiles, res.started.Unix(), cancel)
	s.shallow = shallow
	listedAt := time.Now()
	s.idx = res.idx
	s.run(sctx, []*node{fresh}, a.workers)
	gone := false
	if cause := context.Cause(sctx); cause != nil && !errors.Is(cause, context.Canceled) {
		if statusOf(cause) != 404 {
			return cause
		}
		gone = true
	}
	finalize(fresh)
	a.mu.Lock()
	if a.res == res {
		if n2, fi := find(res.root, cont, p); n2 != nil && fi < 0 {
			switch {
			case gone || (n2.kind == kindFolder && !shallow && len(fresh.dirs) == 0 && fresh.direct.count == 0):
				if n2 != res.root {
					n2.remove()
				}
			case shallow:
				n2.adoptShallow(fresh)
			default:
				n2.adopt(fresh)
			}
		}
		if res.relisted == nil {
			res.relisted = map[string]relist{}
		}
		// When it was listed, on Azure's clock as Azure said it.
		if at := dates.earliest(); !at.IsZero() {
			listedAt = at
		} else {
			listedAt = conn.client.azureTime(listedAt)
		}
		x := res.relisted[cont+"/"+p]
		x.own = listedAt
		if !shallow {
			x.all = listedAt
		}
		res.relisted[cont+"/"+p] = x
		a.rev++
		res.rev = a.rev
		res.dupsStale = true
		res.access = res.access || s.accessSeen.Load()
	}
	a.mu.Unlock()
	a.hub.send(map[string]any{"type": "tree"})
	return nil
}

// ---------- delete ----------

// runDelete deletes what was reviewed: asOf gives, for each blob, when the tree
// it was reviewed on listed it. A blob added or changed after that wasn't in
// the review, so it's left as it is, and a container or Data Lake folder
// holding one isn't deleted whole. The delete requests carry the time too, so
// Azure refuses even a change made a moment before.
func (a *app) runDelete(ctx context.Context, j *job, conn *connection, items []opItem, rec *actionRec, asOf func(cont, name string) time.Time) error {
	c := conn.client
	p := newPool(32)
	var ch treeChange
	var mu sync.Mutex
	var left leftAlone
	defer left.say(j, "since the scan")
	bound := func(cont, name string) time.Time {
		if asOf == nil {
			return time.Time{}
		}
		return asOf(cont, name)
	}
	newer := func(cont string, b *listing.Blob) bool {
		t := bound(cont, b.Name)
		return !t.IsZero() && b.Modified > t.Unix()
	}
	// changedIn counts blobs under a prefix added or changed since the scan: it
	// stops at the first.
	changedIn := func(cont, prefix string) (bool, error) {
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var found atomic.Bool
		var ferr error
		var fmu sync.Mutex
		c.walk(cctx, "", 16, []*walkTask{{cont: cont, prefix: prefix}}, walkFns{
			page: func(t *walkTask, pg *listing.Page) {
				for i := range pg.Blobs {
					if !pg.Blobs[i].IsDir && newer(cont, &pg.Blobs[i]) {
						found.Store(true)
						cancel()
						return
					}
				}
			},
			fail: func(t *walkTask, err error) {
				fmu.Lock()
				if ferr == nil && !found.Load() {
					ferr = err
				}
				fmu.Unlock()
			},
		}, nil)
		if found.Load() {
			return true, nil
		}
		return false, ferr
	}
	deleteOne := func(cont string, b listing.Blob, failed *atomic.Int64, kept *atomic.Int64) {
		if newer(cont, &b) {
			j.skip(b.Size)
			left.add(cont + "/" + b.Name)
			kept.Add(1)
			return
		}
		p.Go(ctx, func() {
			did, gone, err := c.deleteBlobID(ctx, cont, b.Name, "", bound(cont, b.Name))
			if statusOf(err) == 412 { // changed a moment ago
				j.skip(b.Size)
				left.add(cont + "/" + b.Name)
				kept.Add(1)
				return
			}
			if err != nil {
				failed.Add(1)
				j.failOne(b.Name, err)
				return
			}
			if gone {
				rec.record(change{Cont: cont, Name: b.Name, Size: b.Size, DeletionID: did})
			}
			j.add(1, b.Size)
		})
	}
	// eachBlob deletes the blobs under a prefix one by one, leaving newer ones.
	eachBlob := func(it opItem) (failed, kept int64) {
		var f, k atomic.Int64
		c.walk(ctx, "", 16, []*walkTask{{cont: it.Cont, prefix: it.prefix()}}, walkFns{
			page: func(t *walkTask, pg *listing.Page) {
				for _, b := range pg.Blobs {
					if !b.IsDir {
						deleteOne(it.Cont, b, &f, &k)
					}
				}
			},
			fail: func(t *walkTask, err error) { f.Add(1); j.failOne(t.prefix, err) },
		}, nil)
		p.Wait()
		return f.Load(), k.Load()
	}
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		switch it.Kind {
		case "container":
			if changed, err := changedIn(it.Cont, ""); err != nil || changed {
				if err == nil {
					err = errors.New("blobs were added or changed in it since the scan: scan again to review them before deleting the container")
				}
				j.failOne(it.Cont, err)
				continue
			}
			if err := c.deleteContainer(ctx, it.Cont); err != nil {
				j.failOne(it.Cont, err)
				continue
			}
			rec.record(change{Cont: it.Cont, Kind: "container", Size: it.Size})
			j.add(max(it.Count, 1), it.Size)
			ch.remove = append(ch.remove, opItem{Cont: it.Cont, Kind: "container"})
		case "folder":
			if conn.HNS {
				// One recursive call deletes everything in the folder: only when
				// nothing in it is newer than the review.
				changed, err := changedIn(it.Cont, it.prefix())
				if err != nil {
					j.failOne(it.Path, err)
					ch.deep = append(ch.deep, it)
					continue
				}
				if !changed {
					did, err := c.deleteDir(ctx, it.Cont, it.Path)
					if err != nil {
						j.failOne(it.Path, err)
						ch.deep = append(ch.deep, it)
						continue
					}
					rec.record(change{Cont: it.Cont, Name: it.Path, Kind: "dir", Size: it.Size, DeletionID: did})
					j.add(max(it.Count, 1), it.Size)
					ch.remove = append(ch.remove, it)
					continue
				}
			}
			failed, kept := eachBlob(it)
			mu.Lock()
			if failed > 0 || kept > 0 {
				ch.deep = append(ch.deep, it)
			} else {
				ch.remove = append(ch.remove, it)
			}
			mu.Unlock()
		default: // file
			var f, k atomic.Int64
			deleteOne(it.Cont, listing.Blob{Name: it.Path, Size: it.Size}, &f, &k)
			mu.Lock()
			ch.shallow = append(ch.shallow, parentOf(it))
			mu.Unlock()
		}
	}
	p.Wait()
	a.applyChange(context.Background(), ch)
	return nil
}

// ---------- access tier ----------

// tierOpts narrows a tier change to the blobs meant: a folder holds blobs in
// every tier, and moving all of them would warm cooler data up and start paid
// rehydrations nobody asked for.
type tierOpts struct {
	From          []string `json:"from"`          // only blobs now in these tiers; empty: any the rules below allow
	KeepCooler    bool     `json:"keepCooler"`    // leave blobs already cooler than the target where they are
	Rehydrate     bool     `json:"rehydrate"`     // move archived blobs too (hours, and charged)
	OlderThanDays int      `json:"olderThanDays"` // only blobs last modified at least this long ago
}

// allows says whether a blob now in tier from, last modified at mod, is to move to target.
func (o tierOpts) allows(from, target uint8, mod, now int64) bool {
	if from == target {
		return false
	}
	if len(o.From) > 0 && from != 255 && !slices.ContainsFunc(o.From, func(t string) bool { return listing.TierCode(t) == from }) {
		return false
	}
	if from == 4 && target != 4 && !o.Rehydrate {
		return false
	}
	if from != 255 && from > target && from != 4 && o.KeepCooler {
		return false
	}
	if o.OlderThanDays > 0 && mod > 0 && now-mod < int64(o.OlderThanDays)*86400 {
		return false
	}
	return true
}

func (a *app) runTier(ctx context.Context, j *job, conn *connection, items []opItem, tier, priority string, opts tierOpts, rec *actionRec) error {
	c := conn.client
	target := listing.TierCode(tier)
	p := newPool(32)
	now := time.Now().Unix()
	var ch treeChange
	var rehydrating atomic.Int64
	set := func(cont, name string, size int64, from, btype uint8, mod int64) {
		if btype != listing.BlockBlob || !opts.allows(from, target, mod, now) {
			j.skip(size)
			return
		}
		pr := ""
		if from == 4 {
			pr = firstNonEmpty(priority, "Standard")
			rehydrating.Add(1)
		}
		p.Go(ctx, func() {
			if err := c.setTier(ctx, cont, name, tier, pr); err != nil {
				j.failOne(name, err)
				return
			}
			fromName := ""
			if from < uint8(len(listing.TierNames)) {
				fromName = listing.TierNames[from]
			}
			rec.record(change{Cont: cont, Name: name, Size: size, From: fromName, To: tier})
			j.add(1, size)
		})
	}
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		if it.Kind == "file" {
			a.mu.RLock()
			var from, btype uint8 = 255, listing.BlockBlob
			var mod int64
			known := false
			if a.res != nil {
				if n, fi := find(a.res.root, it.Cont, it.Path); n != nil && fi >= 0 {
					from, btype, mod, known = n.files[fi].tier, n.files[fi].btype, n.files[fi].mod, true
				}
			}
			a.mu.RUnlock()
			if !known { // not in the tree (yet): ask Azure, so the rules and undo know where it was
				if h, err := c.blobProps(ctx, it.Cont, it.Path); err == nil {
					from = listing.TierCode(h.Get("x-ms-access-tier"))
					if t := h.Get("x-ms-blob-type"); t != "" && t != "BlockBlob" {
						btype = 0
					}
					if t, err := http.ParseTime(h.Get("Last-Modified")); err == nil {
						mod = t.Unix()
					}
				}
			}
			set(it.Cont, it.Path, it.Size, from, btype, mod)
			ch.shallow = append(ch.shallow, parentOf(it))
			continue
		}
		c.walk(ctx, "", 16, []*walkTask{{cont: it.Cont, prefix: it.prefix()}}, walkFns{
			page: func(t *walkTask, pg *listing.Page) {
				for _, b := range pg.Blobs {
					if !b.IsDir {
						set(it.Cont, b.Name, b.Size, b.Tier, b.BlobType, b.Modified)
					}
				}
			},
			fail: func(t *walkTask, err error) { j.failOne(t.prefix, err) },
		}, nil)
		ch.deep = append(ch.deep, it)
	}
	p.Wait()
	j.mu.Lock()
	if n := rehydrating.Load(); n > 0 {
		j.Message = fmt.Sprintf("%d blobs leaving Archive stay archived until rehydrated: up to 15 hours (Standard) or about 1 hour (High priority).", n)
	}
	j.mu.Unlock()
	a.applyChange(context.Background(), ch)
	return nil
}

// ---------- download to a folder ----------

func downloadDir(dest, account string) (string, error) {
	if dest == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dest = filepath.Join(home, "Downloads", "Wastegate", account)
	}
	if strings.HasPrefix(dest, "~") {
		home, _ := os.UserHomeDir()
		dest = filepath.Join(home, dest[1:])
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	return abs, os.MkdirAll(abs, 0o755)
}

var badName = strings.NewReplacer("<", "_", ">", "_", ":", "_", "\"", "_", "|", "_", "?", "_", "*", "_", "\\", "_")

// safeJoin maps a blob path below dest, so a name like "../../x" can't leave it.
func safeJoin(dest string, rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		p = strings.Map(func(r rune) rune {
			if r < 32 {
				return '_'
			}
			return r
		}, p)
		if runtime.GOOS == "windows" {
			p = badName.Replace(p)
			p = strings.TrimRight(p, ". ")
		}
		if p == "" || p == "." || p == ".." {
			p = "_"
		}
		parts[i] = p
	}
	return filepath.Join(append([]string{dest}, parts...)...)
}

func baseName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func (a *app) runDownload(ctx context.Context, j *job, conn *connection, items []opItem, dest string, skipExisting bool) error {
	c := conn.client
	p := newPool(16)
	names := newTargets()
	get := func(cont, name string, size, mod int64, target string) {
		target = names.unique(target)
		if skipExisting {
			if st, err := os.Stat(target); err == nil && st.Size() == size {
				j.skip(size)
				return
			}
		}
		p.Go(ctx, func() {
			if err := downloadFile(ctx, c, cont, name, target, mod, j); err != nil {
				j.failOne(name, err)
				return
			}
			j.add(1, 0)
		})
	}
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		switch it.Kind {
		case "file":
			get(it.Cont, it.Path, it.Size, 0, safeJoin(dest, baseName(it.Path)))
		default:
			top := it.Cont
			if it.Kind == "folder" {
				top = baseName(it.Path)
			}
			prefix := it.prefix()
			c.walk(ctx, "", 16, []*walkTask{{cont: it.Cont, prefix: prefix}}, walkFns{
				page: func(t *walkTask, pg *listing.Page) {
					for _, b := range pg.Blobs {
						if !b.IsDir {
							get(it.Cont, b.Name, b.Size, b.Modified, safeJoin(dest, top+"/"+strings.TrimPrefix(b.Name, prefix)))
						}
					}
				},
				fail: func(t *walkTask, err error) { j.failOne(t.prefix, err) },
			}, nil)
		}
	}
	p.Wait()
	return nil
}

// targets hands out download paths: two blobs that map to the same file (names
// that differ only by case, which Windows and macOS don't tell apart, or by
// characters Windows can't use) get "name (2).ext" rather than share one.
type targets struct {
	mu    sync.Mutex
	taken map[string]bool
}

func newTargets() *targets { return &targets{taken: map[string]bool{}} }

func (t *targets) unique(p string) string {
	key := func(s string) string {
		if runtime.GOOS == "linux" {
			return s
		}
		return strings.ToLower(s)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	cand := p
	ext := filepath.Ext(p)
	for i := 2; t.taken[key(cand)]; i++ {
		cand = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(p, ext), i, ext)
	}
	t.taken[key(cand)] = true
	return cand
}

type countWriter struct {
	w io.Writer
	j *job
}

func (cw countWriter) Write(b []byte) (int, error) {
	n, err := cw.w.Write(b)
	cw.j.add(0, int64(n))
	return n, err
}

func downloadFile(ctx context.Context, c *blobClient, cont, name, target string, mod int64, j *job) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	r, err := c.openBlob(ctx, cont, name)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := target + ".wastegate-part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	_, err = io.Copy(countWriter{bw, j}, r)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return err
	}
	t := r.modified
	if mod > 0 {
		t = time.Unix(mod, 0)
	}
	if !t.IsZero() {
		os.Chtimes(target, t, t)
	}
	return nil
}

// ---------- download through the browser ----------

func (a *app) apiZip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []opItem `json:"items"`
	}
	if err := readBody(r, &req); err != nil || len(req.Items) == 0 {
		fail(w, 400, errors.New("nothing to download"))
		return
	}
	b := make([]byte, 8)
	cryptoRand(b)
	id := fmt.Sprintf("%x", b)
	a.mu.Lock()
	a.zips[id] = req.Items
	a.mu.Unlock()
	writeJSONResp(w, map[string]string{"id": id})
}

// apiDownload streams one blob, or a zip of folders, containers or a selection.
func (a *app) apiDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a.mu.Lock()
	conn := a.conn
	var items []opItem
	id := q.Get("zip")
	if id != "" {
		items = a.zips[id]
		delete(a.zips, id)
	}
	a.mu.Unlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	if id != "" && items == nil { // used already, or never asked for: not a download of something else
		fail(w, 404, errors.New("this download has expired: start it again"))
		return
	}
	if items == nil {
		items = []opItem{{Cont: q.Get("cont"), Path: q.Get("path"), Kind: q.Get("kind")}}
	}
	ctx := r.Context()
	if len(items) == 1 && items[0].Kind == "file" {
		it := items[0]
		br, err := conn.client.openBlob(ctx, it.Cont, it.Path)
		if err != nil {
			fail(w, 502, err)
			return
		}
		defer br.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", contentDisposition(baseName(it.Path)))
		if br.size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(br.size, 10))
		}
		io.Copy(w, br)
		return
	}
	name := conn.Account
	if len(items) == 1 {
		name = items[0].Cont
		if items[0].Path != "" {
			name = baseName(items[0].Path)
		}
	}
	var total int64
	for _, it := range items {
		total += it.Size
	}
	done := make(chan error, 1)
	j := a.jobs.start("zip", "Download "+describe(items)+" as zip", 0, total, func(context.Context, *job) error { return <-done })
	// Everything is listed before anything is sent: a folder that can't be
	// listed fails the download rather than leave a smaller zip.
	entries, err := zipEntries(ctx, conn.client, items)
	if err != nil {
		done <- err
		fail(w, 502, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDisposition(name+".zip"))
	sent := &sentWriter{w: w}
	err = writeZip(ctx, conn.client, countWriter{sent, j}, entries)
	if err != nil && ctx.Err() != nil {
		err = errors.New("the download was stopped")
	}
	done <- err
	switch {
	case err == nil:
	case sent.n == 0: // nothing sent yet: an error the browser shows as a failed download
		w.Header().Del("Content-Disposition")
		fail(w, 502, err)
	default:
		// Part of the zip is sent: break the connection, so the browser marks
		// the download failed instead of saving a broken zip as finished.
		panic(http.ErrAbortHandler)
	}
}

// sentWriter counts what was written to a response.
type sentWriter struct {
	w io.Writer
	n int64
}

func (s *sentWriter) Write(b []byte) (int, error) {
	n, err := s.w.Write(b)
	s.n += int64(n)
	return n, err
}

type zipEntry struct {
	cont, name, zipName string
	size, mod           int64
}

var storedExts = map[string]bool{"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true, "zip": true, "gz": true,
	"tgz": true, "bz2": true, "xz": true, "zst": true, "7z": true, "rar": true, "mp4": true, "mov": true, "mkv": true,
	"mp3": true, "aac": true, "pdf": true, "parquet": true, "avro": true, "orc": true, "docx": true, "xlsx": true,
	"pptx": true, "heic": true, "avif": true, "snappy": true, "lz4": true, "vhd": true, "vhdx": true, "bak": true}

// zipEntries lists what a zip of items holds, sorted by name. A folder that
// can't be listed is an error: the zip would be missing it.
func zipEntries(ctx context.Context, c *blobClient, items []opItem) ([]zipEntry, error) {
	var entries []zipEntry
	var mu sync.Mutex
	var failed error
	for _, it := range items {
		switch it.Kind {
		case "file":
			entries = append(entries, zipEntry{cont: it.Cont, name: it.Path, zipName: baseName(it.Path), size: it.Size})
		default:
			top := it.Cont
			if it.Kind == "folder" {
				top = baseName(it.Path)
			}
			prefix := it.prefix()
			c.walk(ctx, "", 16, []*walkTask{{cont: it.Cont, prefix: prefix}}, walkFns{
				page: func(t *walkTask, pg *listing.Page) {
					mu.Lock()
					for _, b := range pg.Blobs {
						if !b.IsDir {
							entries = append(entries, zipEntry{cont: it.Cont, name: b.Name, zipName: top + "/" + strings.TrimPrefix(b.Name, prefix), size: b.Size, mod: b.Modified})
						}
					}
					mu.Unlock()
				},
				fail: func(t *walkTask, err error) {
					mu.Lock()
					if failed == nil {
						failed = fmt.Errorf("%s couldn't be listed: %w", strings.TrimSuffix(t.cont+"/"+t.prefix, "/"), err)
					}
					mu.Unlock()
				},
			}, nil)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if failed != nil {
		return nil, failed
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].zipName < entries[j].zipName })
	return entries, nil
}

// writeZip streams entries into a zip. Small blobs are fetched a few at a time
// ahead of the writer; big ones stream straight through. A blob that can't be
// read fails the zip: a stand-in under its name would pass for the file.
func writeZip(ctx context.Context, c *blobClient, w io.Writer, entries []zipEntry) error {

	const small = 8 << 20
	type fetched struct {
		data []byte
		err  error
	}
	results := make([]chan fetched, len(entries))
	for i, e := range entries {
		if e.size <= small {
			results[i] = make(chan fetched, 1)
		}
	}
	sem := make(chan struct{}, 8)
	go func() {
		for i, e := range entries {
			if e.size > small {
				continue
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			go func(ch chan fetched, e zipEntry) {
				r, err := c.openBlob(ctx, e.cont, e.name)
				if err != nil {
					ch <- fetched{err: err}
					return
				}
				data, err := io.ReadAll(r)
				r.Close()
				ch <- fetched{data, err}
			}(results[i], e)
		}
	}()
	zw := zip.NewWriter(w)
	for i, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		h := &zip.FileHeader{Name: strings.TrimPrefix(path.Clean("/"+e.zipName), "/"), Method: zip.Deflate}
		if storedExts[extOf(e.name)] {
			h.Method = zip.Store
		}
		if e.mod > 0 {
			h.Modified = time.Unix(e.mod, 0)
		}
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if e.size <= small {
			var f fetched
			select {
			case f = <-results[i]:
			case <-ctx.Done():
				return ctx.Err()
			}
			<-sem
			if f.err != nil {
				return fmt.Errorf("%s/%s: %w", e.cont, e.name, f.err)
			}
			if _, err := fw.Write(f.data); err != nil {
				return err
			}
			continue
		}
		r, err := c.openBlob(ctx, e.cont, e.name)
		if err != nil {
			return fmt.Errorf("%s/%s: %w", e.cont, e.name, err)
		}
		_, err = io.Copy(fw, r)
		r.Close()
		if err != nil {
			return fmt.Errorf("%s/%s: %w", e.cont, e.name, err)
		}
	}
	return zw.Close()
}

// ---------- properties ----------

func (a *app) apiProps(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cont, p, kind := q.Get("cont"), q.Get("path"), q.Get("kind")
	a.mu.RLock()
	conn, res := a.conn, a.res
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	c := conn.client
	out := map[string]any{"url": c.BlobURL(cont, p)}
	var wg sync.WaitGroup
	var mu sync.Mutex
	// Requests run at once and fill out as they answer: every write takes mu.
	put := func(k string, v any) { mu.Lock(); out[k] = v; mu.Unlock() }
	try := func(k string, fn func() (any, error)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := fn()
			if err != nil {
				put(k+"Error", shortErr(err))
				return
			}
			put(k, v)
		}()
	}
	switch kind {
	case "file":
		h, err := c.blobProps(ctx, cont, p)
		if err != nil {
			fail(w, 502, err)
			return
		}
		hdrs, meta := splitHeaders(h)
		put("headers", hdrs)
		put("metadata", meta)
		try("tags", func() (any, error) { return c.blobTags(ctx, cont, p) })
		try("versions", func() (any, error) {
			vs, err := c.versions(ctx, cont, p)
			if err != nil {
				return nil, err
			}
			rows := make([]map[string]any, 0, len(vs))
			for _, v := range vs {
				rows = append(rows, map[string]any{"version": v.VersionID, "snapshot": v.Snapshot, "current": v.IsCurrent,
					"deleted": v.Deleted, "size": v.Size, "modified": v.Modified, "tier": v.Tier})
			}
			return rows, nil
		})
		if h.Get("x-ms-blob-type") == "BlockBlob" {
			try("blocks", func() (any, error) {
				n, mn, mx, err := c.blockList(ctx, cont, p)
				return map[string]any{"count": n, "min": mn, "max": mx}, err
			})
		}
		if conn.HNS {
			try("acl", func() (any, error) { return aclOf(c.accessControl(ctx, cont, p)) })
		}
	case "folder":
		if conn.HNS {
			try("acl", func() (any, error) { return aclOf(c.accessControl(ctx, cont, p)) })
		}
	case "container":
		try("container", func() (any, error) {
			h, err := c.containerProps(ctx, cont)
			if err != nil {
				return nil, err
			}
			hd, md := splitHeaders(h)
			return map[string]any{"headers": hd, "metadata": md}, nil
		})
		if conn.HNS {
			try("acl", func() (any, error) { return aclOf(c.accessControl(ctx, cont, "")) })
		}
	case "account":
		put("url", c.base)
		a.mu.RLock()
		acct := map[string]any{"info": conn.Info, "svc": conn.Svc, "sku": conn.SKU, "kind": conn.Kind, "hns": conn.HNS}
		a.mu.RUnlock()
		for k, v := range acct {
			put(k, v)
		}
		if arm := a.armOf(conn); arm != nil {
			try("capacity", func() (any, error) { return arm.capacity(ctx, conn.Info.ID) })
		}
		try("service", func() (any, error) { return c.serviceProps(ctx) })
	}
	if res != nil && kind != "file" {
		a.mu.RLock()
		if n, fi := find(res.root, cont, p); n != nil && fi < 0 {
			put("summary", summarize(n))
		} else if kind == "account" {
			put("summary", summarize(res.root))
		}
		a.mu.RUnlock()
	}
	wg.Wait()
	writeJSONResp(w, out)
}

func aclOf(h http.Header, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return map[string]string{"owner": h.Get("x-ms-owner"), "group": h.Get("x-ms-group"),
		"permissions": h.Get("x-ms-permissions"), "acl": h.Get("x-ms-acl")}, nil
}

// splitHeaders returns the response headers worth showing, and the user metadata.
func splitHeaders(h http.Header) (map[string]string, map[string]string) {
	hd, md := map[string]string{}, map[string]string{}
	for k, v := range h {
		lk := strings.ToLower(k)
		switch {
		case strings.HasPrefix(lk, "x-ms-meta-"):
			md[strings.TrimPrefix(lk, "x-ms-meta-")] = strings.Join(v, ", ")
		case lk == "date" || lk == "server" || lk == "x-ms-request-id" || lk == "x-ms-client-request-id" || lk == "x-ms-version" || lk == "connection" || lk == "keep-alive":
		default:
			hd[lk] = strings.Join(v, ", ")
		}
	}
	return hd, md
}

// summarize describes a folder from the tree: totals, types, biggest items.
func summarize(n *node) map[string]any {
	t := &n.total
	exts := statRows(extTotals(n, nil), 12)
	type item struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		Count  int64  `json:"count,omitempty"`
		Folder bool   `json:"folder,omitempty"`
	}
	var dirs []item
	for _, d := range n.dirs {
		dirs = append(dirs, item{Name: d.name, Size: d.total.size, Count: d.total.count, Folder: true})
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Size > dirs[j].Size })
	if len(dirs) > 8 {
		dirs = dirs[:8]
	}
	var files []item
	for _, f := range n.files {
		files = append(files, item{Name: f.name, Size: f.size})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Size > files[j].Size })
	if len(files) > 8 {
		files = files[:8]
	}
	return map[string]any{
		"size": t.size, "count": t.count, "folders": n.folders, "newest": t.newest, "oldest": t.oldest,
		"tiers": t.tiers, "tierCount": t.tierCount, "ages": t.ages, "hot": t.hot, "cool": t.cool,
		"direct": n.direct.count, "directSize": n.direct.size, "exts": exts, "dirs": dirs, "files": files,
		"subfolders": len(n.dirs), "failed": n.failed,
	}
}

// ---------- export ----------

func (a *app) apiExport(w http.ResponseWriter, r *http.Request) {
	what := r.URL.Query().Get("what")
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res == nil {
		fail(w, 404, errors.New("no scan yet"))
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition("wastegate-"+sanitize(a.res.scope)+"-"+what+".csv"))
	bw := bufio.NewWriterSize(w, 1<<20)
	bw.WriteString("\ufeff") // so Excel reads UTF-8
	cw := csv.NewWriter(bw)
	date := func(t int64) string {
		if t == 0 {
			return ""
		}
		return time.Unix(t, 0).UTC().Format("2006-01-02 15:04:05")
	}
	i64 := func(v int64) string { return strconv.FormatInt(v, 10) }
	switch what {
	case "types":
		cw.Write([]string{"extension", "bytes", "blobs"})
		for _, row := range statRows(extTotals(a.res.root, nil), 0) {
			cw.Write([]string{row[0].(string), i64(row[1].(int64)), i64(row[2].(int64))})
		}
	case "files":
		cw.Write([]string{"container", "path", "bytes", "modified (UTC)", "created (UTC)", "tier", "blob type", "state"})
		types := []string{"Block", "Page", "Append"}
		var walk func(n *node)
		// Every blob from the index; the tree keeps only each folder's largest.
		if ix := a.res.idx; ix != nil && !ix.bad.Load() {
			var buf []byte
			walk = func(n *node) {
				p := n.path()
				ix.each(n.idx, &buf, func(rc *record) {
					name, state := rc.name, "current"
					if i := strings.Index(name, " · "); i >= 0 {
						name = name[:i]
					}
					switch {
					case rc.flags&recDeleted != 0:
						state = "soft-deleted"
					case rc.flags&recSnapshot != 0:
						state = "snapshot"
					case rc.flags&recVersion != 0:
						state = "previous version"
					}
					full := name
					if p != "" {
						full = p + "/" + name
					}
					cw.Write([]string{n.cont, full, i64(rc.size), date(rc.mod), date(rc.created), listing.TierNames[rc.tier], types[rc.btype%3], state})
				})
				for _, d := range n.dirs {
					walk(d)
				}
			}
			walk(a.res.root)
			break
		}
		walk = func(n *node) {
			p := n.path()
			for _, f := range n.files {
				full := f.name
				if p != "" {
					full = p + "/" + f.name
				}
				cw.Write([]string{n.cont, full, i64(f.size), date(f.mod), date(f.created), listing.TierNames[f.tier], types[f.btype%3], "current"})
			}
			for _, d := range n.dirs {
				walk(d)
			}
		}
		walk(a.res.root)
	default:
		cw.Write([]string{"container", "folder", "bytes", "blobs", "sub-folders", "newest (UTC)", "oldest (UTC)", "hot bytes", "cool bytes", "cold bytes", "archive bytes"})
		var walk func(n *node)
		walk = func(n *node) {
			if n.kind != kindAccount {
				t := &n.total
				cw.Write([]string{n.cont, n.path(), i64(t.size), i64(t.count), i64(n.folders), date(t.newest), date(t.oldest),
					i64(t.tiers[1]), i64(t.tiers[2]), i64(t.tiers[3]), i64(t.tiers[4])})
			}
			for _, d := range n.dirs {
				walk(d)
			}
		}
		walk(a.res.root)
	}
	cw.Flush()
	bw.Flush()
}
