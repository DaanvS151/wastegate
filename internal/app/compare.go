package app

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// Comparing a scan with an earlier saved one: what was added, deleted,
// modified, and which folders grew or shrank. It reads the two indexes on this
// PC, folder by folder: no API calls.

type changeItem struct {
	Cont string `json:"cont"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	Old  int64  `json:"old,omitempty"` // modified: the size before
	Mod  int64  `json:"mod"`
}

type folderDelta struct {
	Cont     string `json:"cont"`
	Path     string `json:"path"`
	Old      int64  `json:"old"`
	New      int64  `json:"new"`
	OldCount int64  `json:"oldCount"`
	NewCount int64  `json:"newCount"`
}

type countBytes struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

type comparison struct {
	From       time.Time     `json:"from"`
	To         time.Time     `json:"to"`
	OldBytes   int64         `json:"oldBytes"`
	NewBytes   int64         `json:"newBytes"`
	OldBlobs   int64         `json:"oldBlobs"`
	NewBlobs   int64         `json:"newBlobs"`
	OldHidden  int64         `json:"oldHidden"`
	NewHidden  int64         `json:"newHidden"`
	Added      countBytes    `json:"added"`
	Deleted    countBytes    `json:"deleted"`
	Modified   countBytes    `json:"modified"`  // bytes: their size now
	ModDelta   int64         `json:"modDelta"`  // modified blobs' net change in bytes
	TierMoved  countBytes    `json:"tierMoved"` // unchanged blobs now in another tier (a tier change leaves the modified date alone)
	TierMoves  []tierMove    `json:"tierMoves"` // by from → to, most bytes first
	TopAdded   []changeItem  `json:"topAdded"`
	TopDeleted []changeItem  `json:"topDeleted"`
	TopMod     []changeItem  `json:"topModified"`
	Growing    []folderDelta `json:"growing"`
	Shrinking  []folderDelta `json:"shrinking"`
	Complete   bool          `json:"complete"`             // blob by blob (both indexes there)
	Incomplete string        `json:"incomplete,omitempty"` // why the scans can't be compared, if they can't
}

type recInfo struct {
	size, mod int64
	tier      uint8
}

type tierMove struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int64  `json:"count"`
	Bytes int64  `json:"bytes"`
}

func compareScans(prev, cur *result) *comparison {
	c := &comparison{From: prev.started, To: cur.started, OldBytes: prev.root.total.size, NewBytes: cur.root.total.size,
		OldBlobs: prev.root.total.count, NewBlobs: cur.root.total.count, OldHidden: prev.root.total.hiddenSize(), NewHidden: cur.root.total.hiddenSize(),
		Growing: []folderDelta{}, Shrinking: []folderDelta{}, TierMoves: []tierMove{}} // empty lists, never null
	moves := map[[2]uint8]*tierMove{}
	// A scan that missed folders would show what it missed as deleted.
	switch {
	case cur.partial:
		c.Incomplete = "This scan stopped before the end, so it isn't compared: what it didn't list would look deleted."
		return c
	case cur.errs > 0 || prev.errs > 0:
		c.Incomplete = "Some folders couldn't be listed in one of the scans, so they aren't compared: what's missing would look deleted."
		return c
	}
	// Hidden data counts only when both scans measured it.
	if hiddenMeasured(prev.include) != hiddenMeasured(cur.include) {
		c.OldHidden, c.NewHidden = -1, -1
	}
	c.Complete = prev.idx != nil && cur.idx != nil && !prev.idx.bad.Load() && !cur.idx.bad.Load()
	key := func(n *node) string { return n.cont + "\x00" + n.prefix }
	old := map[string]*node{}
	var index func(n *node)
	index = func(n *node) {
		old[key(n)] = n
		for _, d := range n.dirs {
			index(d)
		}
	}
	index(prev.root)
	var added, deleted, modified []changeItem
	var deltas []folderDelta
	var bufA, bufB []byte
	records := func(ix *blobIndex, n *node, buf *[]byte, fn func(name string, r recInfo)) {
		if ix == nil {
			return
		}
		ix.each(n.idx, buf, func(r *record) {
			if r.flags == 0 {
				fn(r.name, recInfo{r.size, r.mod, r.tier})
			}
		})
	}
	full := func(n *node, name string) string {
		if p := n.path(); p != "" {
			return p + "/" + name
		}
		return name
	}
	var walk func(n *node) int64
	walk = func(n *node) int64 {
		p := old[key(n)]
		delete(old, key(n))
		if c.Complete {
			before := map[string]recInfo{}
			if p != nil {
				records(prev.idx, p, &bufA, func(name string, r recInfo) { before[name] = r })
			}
			records(cur.idx, n, &bufB, func(name string, r recInfo) {
				was, ok := before[name]
				switch {
				case !ok:
					c.Added.Count++
					c.Added.Bytes += r.size
					added = append(added, changeItem{n.cont, full(n, name), r.size, 0, r.mod})
				case was.size != r.size || was.mod != r.mod:
					c.Modified.Count++
					c.Modified.Bytes += r.size
					c.ModDelta += r.size - was.size
					modified = append(modified, changeItem{n.cont, full(n, name), r.size, was.size, r.mod})
				case was.tier != r.tier:
					c.TierMoved.Count++
					c.TierMoved.Bytes += r.size
					k := [2]uint8{was.tier, r.tier}
					if moves[k] == nil {
						moves[k] = &tierMove{From: tierLabel(was.tier), To: tierLabel(r.tier)}
					}
					moves[k].Count++
					moves[k].Bytes += r.size
				}
				delete(before, name)
			})
			for name, r := range before {
				c.Deleted.Count++
				c.Deleted.Bytes += r.size
				deleted = append(deleted, changeItem{n.cont, full(n, name), r.size, 0, r.mod})
			}
		}
		// A folder is listed only where its change happened: not when one
		// sub-folder accounts for 80% or more of it.
		d := folderDelta{Cont: n.cont, Path: n.path(), New: n.total.size, NewCount: n.total.count}
		if p != nil {
			d.Old, d.OldCount = p.total.size, p.total.count
		}
		delta := d.New - d.Old
		// Covered: a few sub-folders (three at most) hold 80% of the change;
		// they are listed instead. Spread over many (a partitioned dataset
		// growing a folder a day), the folder itself is the place to point at.
		var same, big int64
		count := func(kd int64) {
			if delta != 0 && kd != 0 && (kd > 0) == (delta > 0) {
				same += abs64(kd)
				if abs64(kd)*20 >= abs64(delta) {
					big++
				}
			}
		}
		here := map[string]bool{}
		for _, k := range n.dirs {
			here[k.name] = true
			count(walk(k))
		}
		if p != nil { // sub-folders that are gone count too: they took their size with them
			for _, k := range p.dirs {
				if !here[k.name] {
					count(-k.total.size)
				}
			}
		}
		covered := delta != 0 && same*5 >= abs64(delta)*4 && big <= 3
		if n.kind != kindAccount && delta != 0 && !covered {
			deltas = append(deltas, d)
		}
		return delta
	}
	walk(cur.root)
	// Folders only in the earlier scan: gone, with everything in them.
	for _, p := range old {
		if p.kind == kindAccount {
			continue
		}
		if p.parent == nil || old[key(p.parent)] == nil { // report the top of each gone subtree once
			deltas = append(deltas, folderDelta{Cont: p.cont, Path: p.path(), Old: p.total.size, OldCount: p.total.count})
		}
		if c.Complete {
			records(prev.idx, p, &bufA, func(name string, r recInfo) {
				c.Deleted.Count++
				c.Deleted.Bytes += r.size
				deleted = append(deleted, changeItem{p.cont, full(p, name), r.size, 0, r.mod})
			})
		}
	}
	// Each change is pointed at once: a folder listed because its change is
	// spread over its sub-folders hides those sub-folders that changed the same
	// way, or Grew most would count that growth twice.
	listed := map[string]int64{}
	for _, d := range deltas {
		listed[d.Cont+"\x00"+d.Path] = d.New - d.Old
	}
	under := func(d folderDelta) bool {
		g := d.New - d.Old
		for p := d.Path; p != ""; {
			if i := strings.LastIndexByte(p, '/'); i >= 0 {
				p = p[:i]
			} else {
				p = ""
			}
			if pg, ok := listed[d.Cont+"\x00"+p]; ok && (pg > 0) == (g > 0) {
				return true
			}
		}
		return false
	}
	kept := deltas[:0]
	for _, d := range deltas {
		if !under(d) {
			kept = append(kept, d)
		}
	}
	deltas = kept
	top := func(list []changeItem, by func(changeItem) int64) []changeItem {
		sort.Slice(list, func(i, j int) bool { return by(list[i]) > by(list[j]) })
		if len(list) > 25 {
			list = list[:25]
		}
		return list
	}
	for _, m := range moves {
		c.TierMoves = append(c.TierMoves, *m)
	}
	sort.Slice(c.TierMoves, func(i, j int) bool {
		a, b := c.TierMoves[i], c.TierMoves[j]
		if a.Bytes != b.Bytes {
			return a.Bytes > b.Bytes
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.From+a.To < b.From+b.To
	})
	size := func(x changeItem) int64 { return x.Size }
	c.TopAdded, c.TopDeleted = append([]changeItem{}, top(added, size)...), append([]changeItem{}, top(deleted, size)...)
	c.TopMod = append([]changeItem{}, top(modified, func(x changeItem) int64 {
		if d := x.Size - x.Old; d < 0 {
			return -d
		} else {
			return d
		}
	})...)
	// The deepest folders that changed most: skip a folder whose change is
	// almost all in one child, which is listed instead.
	sort.Slice(deltas, func(i, j int) bool { return deltas[i].New-deltas[i].Old > deltas[j].New-deltas[j].Old })
	for _, d := range deltas {
		if g := d.New - d.Old; g > 0 && len(c.Growing) < 15 {
			c.Growing = append(c.Growing, d)
		}
	}
	for i := len(deltas) - 1; i >= 0 && len(c.Shrinking) < 15; i-- {
		if deltas[i].New-deltas[i].Old < 0 {
			c.Shrinking = append(c.Shrinking, deltas[i])
		}
	}
	return c
}

// tierLabel names a tier code for people; a blob without one (page and append
// blobs) has "no tier".
func tierLabel(t uint8) string {
	if int(t) < len(listing.TierNames) && listing.TierNames[t] != "" {
		return listing.TierNames[t]
	}
	return "no tier"
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (a *app) apiCompare(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	cur := a.res
	a.mu.RUnlock()
	if cur == nil {
		fail(w, 404, errNoScan)
		return
	}
	stamp := r.URL.Query().Get("stamp")
	if stamp == "" { // the newest saved scan of this scope from before this one
		for _, m := range savedFor(cur.scope) {
			if m.Started.Before(cur.started) && m.Errs == 0 { // a complete earlier scan
				stamp = m.Stamp
				break
			}
		}
	}
	if stamp == "" {
		writeJSONResp(w, map[string]any{"none": true})
		return
	}
	prev, err := loadSaved(cur.scope, stamp, false)
	if err != nil {
		fail(w, 500, err)
		return
	}
	defer prev.idx.close()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res != cur {
		fail(w, 409, errors.New("the scan changed: try again"))
		return
	}
	writeJSONResp(w, compareScans(prev, cur))
}

// ---------- growth from Azure Monitor ----------

type capPoint struct {
	Time  string `json:"t"`
	Bytes int64  `json:"b"`
}

// capacityHistory reads an account's daily capacity for the last days.
func (a *armClient) capacityHistory(ctx context.Context, id string, days int) ([]capPoint, error) {
	q := url.Values{"api-version": {"2023-10-01"}, "metricnames": {"BlobCapacity"}, "aggregation": {"Average"}, "interval": {"P1D"},
		"timespan": {"P" + itoa(days) + "D"}}
	var r struct {
		Value []struct {
			Timeseries []struct {
				Data []struct {
					Time    string   `json:"timeStamp"`
					Average *float64 `json:"average"`
				} `json:"data"`
			} `json:"timeseries"`
		} `json:"value"`
	}
	if err := a.call(ctx, http.MethodGet, armBase+id+"/blobServices/default/providers/microsoft.insights/metrics?"+q.Encode(), nil, &r); err != nil {
		return nil, err
	}
	var out []capPoint
	for _, v := range r.Value {
		for _, ts := range v.Timeseries {
			for _, d := range ts.Data {
				if d.Average != nil {
					out = append(out, capPoint{d.Time, int64(*d.Average)})
				}
			}
		}
	}
	return out, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func (a *app) apiCapacityHistory(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	arm := a.armFor(id, "")
	if arm == nil || id == "" {
		writeJSONResp(w, map[string]any{"error": "Azure Monitor needs a Microsoft Entra ID sign-in."})
		return
	}
	data, err := a.monitorCache().get("history|"+id, monitorTTL, false, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pts, err := arm.capacityHistory(ctx, id, 30)
		if err != nil {
			return nil, err
		}
		return map[string]any{"points": pts}, nil
	})
	if err != nil {
		writeJSONResp(w, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}
