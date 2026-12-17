package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DaanvS151/wastegate/internal/parquet"
)

// Reading a Delta table's transaction log, on demand: the latest checkpoint
// (Parquet, only the columns needed) and the commits after it. Replayed, the
// log says which files the table uses; set against the listing, it shows what
// VACUUM can remove, and whether any file the table needs is missing.
//
// The replay stops at the last commit the scan listed, so the log and the
// listing describe the same moment.

type deltaFiles struct {
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
}

func (f *deltaFiles) add(size int64) { f.Files++; f.Bytes += size }

type deltaField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

type deltaHistory struct {
	Version      int64  `json:"version"`
	Time         int64  `json:"time"` // Unix ms
	Op           string `json:"op"`
	Params       string `json:"params"`
	Rows         int64  `json:"rows"` // rows written, when the engine says
	Added        int64  `json:"added"`
	Removed      int64  `json:"removed"`
	AddedBytes   int64  `json:"addedBytes"`
	RemovedBytes int64  `json:"removedBytes"`
	Engine       string `json:"engine"`
}

type deltaReport struct {
	Cont           string            `json:"cont"`
	Path           string            `json:"path"`
	Version        int64             `json:"version"`
	Checkpoint     int64             `json:"checkpoint"`
	CheckpointKind string            `json:"checkpointKind"`
	CommitsRead    int               `json:"commitsRead"`
	Reads          int64             `json:"reads"`
	ReadBytes      int64             `json:"readBytes"`
	Millis         int64             `json:"millis"`
	MinReader      int64             `json:"minReader"`
	MinWriter      int64             `json:"minWriter"`
	Features       []string          `json:"features"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Format         string            `json:"format"`
	Created        int64             `json:"created"`
	PartitionCols  []string          `json:"partitionColumns"`
	Schema         []deltaField      `json:"schema"`
	Config         map[string]string `json:"config"`
	Current        deltaFiles        `json:"current"` // the files the table uses
	Rows           int64             `json:"rows"`
	RowsKnown      int64             `json:"rowsKnown"` // files with a row count
	Small          deltaFiles        `json:"small"`
	DV             deltaFiles        `json:"dv"`     // deletion vector files in use
	Listed         deltaFiles        `json:"listed"` // data files in the folder
	VacuumNow      deltaFiles        `json:"vacuumNow"`
	VacuumLater    deltaFiles        `json:"vacuumLater"`
	VacuumNext     int64             `json:"vacuumNext"` // Unix seconds the next one is past retention
	Removed        deltaFiles        `json:"removed"`    // unused files the log removed
	Untracked      deltaFiles        `json:"untracked"`  // unused files the log doesn't know (failed writes, expired tombstones)
	Missing        int64             `json:"missing"`
	MissingEx      []string          `json:"missingEx"`
	External       int64             `json:"external"` // files outside the table's folder
	Iceberg        deltaFiles        `json:"iceberg"`  // Iceberg metadata beside the log: not data, never VACUUM's
	RetentionHours float64           `json:"retentionHours"`
	LogRetention   float64           `json:"logRetentionHours"`
	History        []deltaHistory    `json:"history"`
	LastOptimize   int64             `json:"lastOptimize"` // Unix ms; 0 when not among the commits read
	LastVacuum     int64             `json:"lastVacuum"`
	Notes          []string          `json:"notes"`
	HistoryRead    int               `json:"historyRead"` // recent commits asked for
	NoCommits      bool              `json:"noCommits"`   // an empty log: a leftover folder, not a table
}

// deltaDV identifies a deletion vector.
type deltaDV struct {
	StorageType    string `json:"storageType"`
	PathOrInlineDv string `json:"pathOrInlineDv"`
	Offset         *int64 `json:"offset"`
	Cardinality    int64  `json:"cardinality"`
}

func (d *deltaDV) id() string {
	if d == nil {
		return ""
	}
	off := ""
	if d.Offset != nil {
		off = strconv.FormatInt(*d.Offset, 10)
	}
	return d.StorageType + d.PathOrInlineDv + "@" + off
}

// file is the deletion vector's file, relative to the table; "" when inline.
func (d *deltaDV) file() (string, bool) {
	if d == nil {
		return "", false
	}
	switch d.StorageType {
	case "u":
		s := d.PathOrInlineDv
		if len(s) < 20 {
			return "", false
		}
		id, ok := z85UUID(s[len(s)-20:])
		if !ok {
			return "", false
		}
		name := "deletion_vector_" + id + ".bin"
		if p := s[:len(s)-20]; p != "" {
			name = p + "/" + name
		}
		return name, true
	case "p":
		return d.PathOrInlineDv, true
	}
	return "", false
}

const z85Chars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ.-:+=^!/*?&<>()[]{}@%$#"

func z85UUID(s string) (string, bool) {
	var b [16]byte
	for g := 0; g < 4; g++ {
		var v uint32
		for i := 0; i < 5; i++ {
			k := strings.IndexByte(z85Chars, s[g*5+i])
			if k < 0 {
				return "", false
			}
			v = v*85 + uint32(k)
		}
		binary.BigEndian.PutUint32(b[g*4:], v)
	}
	h := fmt.Sprintf("%x", b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], true
}

type deltaAdd struct {
	Path             string   `json:"path"`
	Size             int64    `json:"size"`
	ModificationTime int64    `json:"modificationTime"`
	Stats            string   `json:"stats"`
	DeletionVector   *deltaDV `json:"deletionVector"`
	rows             int64    // -1 unknown
}

type deltaRemove struct {
	Path              string   `json:"path"`
	DeletionTimestamp int64    `json:"deletionTimestamp"`
	Size              int64    `json:"size"`
	DeletionVector    *deltaDV `json:"deletionVector"`
}

type deltaMeta struct {
	ID               string                    `json:"id"`
	Name             string                    `json:"name"`
	Description      string                    `json:"description"`
	Format           struct{ Provider string } `json:"format"`
	SchemaString     string                    `json:"schemaString"`
	PartitionColumns []string                  `json:"partitionColumns"`
	Configuration    map[string]string         `json:"configuration"`
	CreatedTime      int64                     `json:"createdTime"`
}

type deltaProto struct {
	MinReaderVersion int64    `json:"minReaderVersion"`
	MinWriterVersion int64    `json:"minWriterVersion"`
	ReaderFeatures   []string `json:"readerFeatures"`
	WriterFeatures   []string `json:"writerFeatures"`
}

type deltaAction struct {
	Add        *deltaAdd              `json:"add"`
	Remove     *deltaRemove           `json:"remove"`
	MetaData   *deltaMeta             `json:"metaData"`
	Protocol   *deltaProto            `json:"protocol"`
	CommitInfo map[string]any         `json:"commitInfo"`
	Sidecar    *struct{ Path string } `json:"sidecar"`
}

// deltaState is the table as the replay builds it.
type deltaState struct {
	active map[string]*deltaAdd // path + DV id
	tomb   map[string]int64     // removed path -> deletion time (ms)
	meta   *deltaMeta
	proto  *deltaProto
}

func (s *deltaState) apply(a *deltaAction) {
	switch {
	case a.Add != nil:
		a.Add.rows = rowsOf(a.Add.Stats)
		s.active[a.Add.Path+"\x00"+a.Add.DeletionVector.id()] = a.Add
		delete(s.tomb, a.Add.Path)
	case a.Remove != nil:
		delete(s.active, a.Remove.Path+"\x00"+a.Remove.DeletionVector.id())
		if a.Remove.DeletionTimestamp > s.tomb[a.Remove.Path] {
			s.tomb[a.Remove.Path] = a.Remove.DeletionTimestamp
		}
	case a.MetaData != nil:
		s.meta = a.MetaData
	case a.Protocol != nil:
		s.proto = a.Protocol
	}
}

// rowsOf reads numRecords from an add's statistics JSON; -1 when absent.
func rowsOf(stats string) int64 {
	i := strings.Index(stats, `"numRecords":`)
	if i < 0 {
		return -1
	}
	s := stats[i+len(`"numRecords":`):]
	j := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	n, err := strconv.ParseInt(s[:j], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// deltaReader carries one log read: the client, and what it cost.
type deltaReader struct {
	ctx         context.Context
	c           *blobClient
	cont        string
	reads, read atomic.Int64
}

func (r *deltaReader) get(name string, off, n int64) ([]byte, int64, error) {
	b, total, _, err := r.c.rangeRead(r.ctx, r.cont, name, off, n)
	r.reads.Add(1)
	r.read.Add(int64(len(b)))
	return b, total, err
}

// readDeltaLog reads the log of the table in folder n.
// history is how many recent commits to read for the table's history, beyond
// those the replay needs.
func readDeltaLog(ctx context.Context, c *blobClient, n *node, ix *blobIndex, now time.Time, history int, partial bool) (*deltaReport, error) {
	t0 := time.Now()
	logN := isDeltaTable(n)
	if logN == nil {
		return nil, errors.New("not a Delta table: no _delta_log folder")
	}
	if ix == nil || ix.bad.Load() {
		return nil, errors.New("reading a Delta log needs the scan's blob index: scan again")
	}
	rep := &deltaReport{Cont: n.cont, Path: n.path(), Version: -1, Checkpoint: -1, Features: []string{}, PartitionCols: []string{},
		Schema: []deltaField{}, Config: map[string]string{}, MissingEx: []string{}, History: []deltaHistory{}, Notes: []string{}, HistoryRead: history}
	logDir := logN.prefix // container-relative, ends in "/"
	// What the scan listed in the log.
	commits := map[int64]bool{}
	cpParts := map[int64][]string{} // version -> checkpoint files
	cpWant := map[int64]int{}       // version -> parts expected
	commitMod := map[int64]int64{}
	sizes := map[string]int64{}
	var buf []byte
	ix.each(logN.idx, &buf, func(rc *record) {
		if rc.flags != 0 {
			return
		}
		if m := deltaCommit.FindStringSubmatch(rc.name); m != nil {
			v, _ := strconv.ParseInt(m[1], 10, 64)
			commits[v] = true
			commitMod[v] = rc.mod
			if v > rep.Version {
				rep.Version = v
			}
		} else if m := deltaCheckpoint.FindStringSubmatch(rc.name); m != nil {
			v, _ := strconv.ParseInt(m[1], 10, 64)
			cpParts[v] = append(cpParts[v], rc.name)
			sizes[rc.name] = rc.size
			want := 1
			if strings.Count(m[2], ".") == 2 { // .0000000001.0000000003
				want, _ = strconv.Atoi(m[2][12:])
			}
			cpWant[v] = want
		}
	})
	if rep.Version < 0 && len(cpParts) == 0 {
		if partial {
			rep.Notes = append(rep.Notes, "The scan stopped before it listed this table's log: scan again to read it.")
		} else {
			// No commit at all: a leftover folder (failed or temporary writes). Its
			// files belong to no table; VACUUM can't run on it, but nothing needs them.
			rep.NoCommits = true
			rep.Notes = append(rep.Notes, "_delta_log holds no commits: this folder is not a table, and none of its files are in use.")
		}
	}
	// The latest complete checkpoint.
	var cps []int64
	for v, parts := range cpParts {
		if v <= rep.Version && len(parts) >= cpWant[v] {
			cps = append(cps, v)
		}
	}
	sort.Slice(cps, func(i, j int) bool { return cps[i] > cps[j] })
	if len(cps) > 0 {
		rep.Checkpoint = cps[0]
	}
	// Commits to replay, and recent ones for history.
	var need []int64
	for v := rep.Checkpoint + 1; v <= rep.Version; v++ {
		if !commits[v] {
			if rep.Checkpoint < 0 {
				return nil, fmt.Errorf("the log has no checkpoint and starts at a later commit than %d: it can't be replayed", v)
			}
			rep.Notes = append(rep.Notes, fmt.Sprintf("Commit %d isn't in the listing: the state after the checkpoint may be incomplete.", v))
			continue
		}
		need = append(need, v)
	}
	if len(need) > 5000 {
		return nil, fmt.Errorf("%d commits since the last checkpoint: too many to replay here (a checkpoint would fix this for every reader)", len(need))
	}
	read := map[int64]bool{}
	for _, v := range need {
		read[v] = true
	}
	var all []int64
	for v := range commits {
		all = append(all, v)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] > all[j] })
	for i := 0; i < len(all) && i < history; i++ {
		read[all[i]] = true
	}
	dr := &deltaReader{ctx: ctx, c: c, cont: n.cont}
	st := &deltaState{active: map[string]*deltaAdd{}, tomb: map[string]int64{}}
	// The checkpoint.
	if rep.Checkpoint >= 0 {
		parts := cpParts[rep.Checkpoint]
		sort.Strings(parts)
		rep.CheckpointKind = "classic"
		if len(parts) > 1 {
			rep.CheckpointKind = fmt.Sprintf("multi-part (%d)", len(parts))
		} else if strings.Count(parts[0], ".") == 3 && len(parts[0]) > 60 {
			rep.CheckpointKind = "v2"
		}
		var sidecars []string
		for _, p := range parts {
			acts, err := dr.checkpoint(logDir+p, sizes[p])
			if err != nil {
				return nil, fmt.Errorf("checkpoint %s: %w", p, err)
			}
			for _, a := range acts {
				if a.Sidecar != nil {
					sidecars = append(sidecars, a.Sidecar.Path)
					continue
				}
				st.apply(a)
			}
		}
		for _, sc := range sidecars {
			name := logDir + "_sidecars/" + sc
			if strings.Contains(sc, "/") {
				name = logDir + sc
			}
			acts, err := dr.checkpoint(name, -1)
			if err != nil {
				return nil, fmt.Errorf("sidecar %s: %w", sc, err)
			}
			for _, a := range acts {
				st.apply(a)
			}
		}
	} else {
		rep.CheckpointKind = "none"
	}
	// Commits, read in parallel, applied in order.
	vs := make([]int64, 0, len(read))
	for v := range read {
		vs = append(vs, v)
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i] < vs[j] })
	acts := make([][]*deltaAction, len(vs))
	errs := make([]error, len(vs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i, v := range vs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, v int64) {
			defer wg.Done()
			defer func() { <-sem }()
			b, _, err := dr.get(fmt.Sprintf("%s%020d.json", logDir, v), 0, -1)
			if err != nil {
				errs[i] = err
				return
			}
			acts[i], errs[i] = parseDeltaJSON(b)
		}(i, v)
	}
	wg.Wait()
	rep.CommitsRead = len(vs)
	for i, v := range vs {
		if errs[i] != nil {
			if statusOf(errs[i]) == 404 {
				return nil, fmt.Errorf("commit %d is gone: the log changed since the scan, scan again", v)
			}
			return nil, fmt.Errorf("commit %d: %w", v, errs[i])
		}
		ci := deltaHistory{Version: v, Time: commitMod[v] * 1000}
		for _, a := range acts[i] {
			switch {
			case a.Add != nil:
				ci.Added++
				ci.AddedBytes += a.Add.Size
			case a.Remove != nil:
				ci.Removed++
				ci.RemovedBytes += a.Remove.Size
			case a.CommitInfo != nil:
				commitInfo(&ci, a.CommitInfo)
			}
			if v > rep.Checkpoint {
				st.apply(a)
			}
		}
		rep.History = append(rep.History, ci)
	}
	sort.Slice(rep.History, func(i, j int) bool { return rep.History[i].Version > rep.History[j].Version })
	for _, h := range rep.History {
		if rep.LastOptimize == 0 && strings.HasPrefix(h.Op, "OPTIMIZE") {
			rep.LastOptimize = h.Time
		}
		if rep.LastVacuum == 0 && strings.HasPrefix(h.Op, "VACUUM") {
			rep.LastVacuum = h.Time
		}
	}
	if len(rep.History) > 25 {
		rep.History = rep.History[:25]
	}
	// Metadata and protocol.
	if m := st.meta; m != nil {
		rep.ID, rep.Name, rep.Description, rep.Format, rep.Created = m.ID, m.Name, m.Description, m.Format.Provider, m.CreatedTime
		if m.PartitionColumns != nil {
			rep.PartitionCols = m.PartitionColumns
		}
		if m.Configuration != nil {
			rep.Config = m.Configuration
		}
		rep.Schema = deltaSchema(m.SchemaString)
	}
	if p := st.proto; p != nil {
		rep.MinReader, rep.MinWriter = p.MinReaderVersion, p.MinWriterVersion
		seen := map[string]bool{}
		for _, f := range append(append([]string{}, p.ReaderFeatures...), p.WriterFeatures...) {
			if !seen[f] {
				seen[f] = true
				rep.Features = append(rep.Features, f)
			}
		}
	}
	rep.RetentionHours = retentionHours(rep.Config["delta.deletedFileRetentionDuration"], 7*24)
	rep.LogRetention = retentionHours(rep.Config["delta.logRetentionDuration"], 30*24)
	// The files the table uses. A path is relative to the table, or an absolute
	// URI, which may point inside it too.
	rel := func(p string) (string, bool) {
		if r, ok := relPath(p); ok {
			return r, true
		}
		return tableRel(p, c.account, n.cont, n.prefix)
	}
	used, dvs := map[string]bool{}, map[string]bool{}
	for _, a := range st.active {
		p, ok := rel(a.Path)
		if !ok {
			rep.External++
			continue
		}
		used[p] = true
		rep.Current.add(a.Size)
		if a.Size < deltaSmall {
			rep.Small.add(a.Size)
		}
		if a.rows >= 0 {
			r := a.rows
			if a.DeletionVector != nil {
				r -= a.DeletionVector.Cardinality
			}
			rep.Rows += r
			rep.RowsKnown++
		}
		if f, ok := a.DeletionVector.file(); ok {
			if fp, ok := rel(f); ok {
				used[fp] = true
				dvs[fp] = true
			}
		}
	}
	tomb := map[string]int64{}
	for p, ts := range st.tomb {
		if rp, ok := rel(p); ok {
			tomb[rp] = ts
		}
	}
	// Set against the listing.
	retain := int64(rep.RetentionHours * 3600)
	listed := map[string]bool{}
	complete := !partial // a stopped scan didn't reach every folder: a file it didn't list isn't missing
	var walk func(d *node)
	ice := icebergMeta(n, ix)
	if ice != nil {
		rep.Iceberg = deltaFiles{ice.total.count, ice.total.size}
	}
	walk = func(d *node) {
		if d == logN || d == ice {
			return
		}
		complete = complete && !d.failed
		rel := strings.TrimPrefix(d.prefix, n.prefix)
		if hiddenPath(rel) {
			return
		}
		ix.each(d.idx, &buf, func(rc *record) {
			if rc.flags != 0 || hiddenPath(rc.name) {
				return
			}
			p := rel + rc.name
			listed[p] = true
			rep.Listed.add(rc.size)
			if used[p] {
				if dvs[p] {
					rep.DV.add(rc.size)
				}
				return
			}
			due := rc.mod + retain
			if ts, ok := tomb[p]; ok {
				rep.Removed.add(rc.size)
				due = ts/1000 + retain
			} else {
				rep.Untracked.add(rc.size)
			}
			if due <= now.Unix() {
				rep.VacuumNow.add(rc.size)
			} else {
				rep.VacuumLater.add(rc.size)
				if rep.VacuumNext == 0 || due < rep.VacuumNext {
					rep.VacuumNext = due
				}
			}
		})
		for _, c := range d.dirs {
			walk(c)
		}
	}
	walk(n)
	if complete {
		for p := range used {
			if !listed[p] {
				rep.Missing++
				if len(rep.MissingEx) < 5 {
					rep.MissingEx = append(rep.MissingEx, p)
				}
			}
		}
		sort.Strings(rep.MissingEx)
	}
	if rep.Current.Files > 0 && rep.RowsKnown < rep.Current.Files {
		rep.Notes = append(rep.Notes, fmt.Sprintf("Row counts are known for %d of %d files (the others were written without statistics).", rep.RowsKnown, rep.Current.Files))
	}
	rep.Reads, rep.ReadBytes = dr.reads.Load(), dr.read.Load()
	rep.Millis = time.Since(t0).Milliseconds()
	return rep, nil
}

// hiddenPath says whether a path has a part starting with _ or . (the log,
// change data, job markers): VACUUM leaves those alone, and so does this.
// It follows Delta's VACUUM: a folder or file named with "_" or "." is left
// alone, except change data (_change_data), Delta's index (_delta_index) and
// partition folders (_col=value), whose files VACUUM does remove.
func hiddenPath(p string) bool {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if s == "" || (s[0] != '_' && s[0] != '.') {
			continue
		}
		folder := i < len(segs)-1
		if folder && (strings.HasPrefix(s, "_change_data") || strings.HasPrefix(s, "_delta_index") || strings.Contains(s, "=")) {
			continue
		}
		return true
	}
	return false
}

// tableRel turns an absolute file URI that points inside the table into a path
// relative to it: abfss://cont@account.dfs.core.windows.net/table/…,
// wasbs://cont@account.blob.core.windows.net/table/…, or
// https://account.blob.core.windows.net/cont/table/….
func tableRel(p, account, cont, prefix string) (string, bool) {
	u, err := url.Parse(p)
	if err != nil || u.Host == "" || account == "" {
		return "", false
	}
	var c, path string
	if u.User != nil && u.User.Username() != "" {
		c, path = u.User.Username(), strings.TrimPrefix(u.Path, "/")
	} else {
		parts := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 2)
		if len(parts) < 2 {
			return "", false
		}
		c, path = parts[0], parts[1]
	}
	if !strings.HasPrefix(strings.ToLower(u.Hostname()), strings.ToLower(account)+".") || !strings.EqualFold(c, cont) || !strings.HasPrefix(path, prefix) {
		return "", false
	}
	return strings.TrimPrefix(path, prefix), true
}

// relPath turns a log path (relative, URL-encoded) into a listing path.
func relPath(p string) (string, bool) {
	if strings.Contains(p, "://") {
		return "", false
	}
	u, err := url.PathUnescape(p)
	if err != nil {
		u = p
	}
	return strings.TrimPrefix(u, "/"), true
}

// retentionHours parses Delta's "interval 7 days" style durations.
func retentionHours(s string, def float64) float64 {
	f := strings.Fields(strings.ToLower(strings.TrimPrefix(strings.TrimSpace(strings.ToLower(s)), "interval")))
	if len(f) < 2 {
		return def
	}
	n, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return def
	}
	u := strings.TrimSuffix(f[1], "s")
	switch u {
	case "week":
		return n * 168
	case "day":
		return n * 24
	case "hour":
		return n
	case "minute":
		return n / 60
	case "second":
		return n / 3600
	case "millisecond":
		return n / 3.6e6
	}
	return def
}

func commitInfo(ci *deltaHistory, m map[string]any) {
	if ts, ok := m["timestamp"].(float64); ok {
		ci.Time = int64(ts)
	}
	ci.Op, _ = m["operation"].(string)
	if e, ok := m["engineInfo"].(string); ok {
		ci.Engine = e
	} else if e, ok := m["clientVersion"].(string); ok {
		ci.Engine = e
	}
	if p, ok := m["operationParameters"].(map[string]any); ok {
		keys := make([]string, 0, len(p))
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			v := fmt.Sprint(p[k])
			if v == "" || v == "[]" || v == "{}" || v == "<nil>" {
				continue
			}
			parts = append(parts, k+"="+v)
		}
		s := strings.Join(parts, ", ")
		if len(s) > 160 {
			s = s[:160] + "…"
		}
		ci.Params = s
	}
	if om, ok := m["operationMetrics"].(map[string]any); ok {
		for _, k := range []string{"numOutputRows", "numTargetRowsInserted"} {
			if v, ok := om[k]; ok {
				if n, err := strconv.ParseInt(fmt.Sprint(v), 10, 64); err == nil {
					ci.Rows = n
					break
				}
			}
		}
	}
}

func parseDeltaJSON(b []byte) ([]*deltaAction, error) {
	var out []*deltaAction
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 256<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		a := &deltaAction{}
		if err := json.Unmarshal(line, a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, sc.Err()
}

// deltaSchema lists a table's top-level columns.
func deltaSchema(s string) []deltaField {
	var st struct {
		Fields []struct {
			Name     string          `json:"name"`
			Type     json.RawMessage `json:"type"`
			Nullable bool            `json:"nullable"`
		} `json:"fields"`
	}
	out := []deltaField{}
	if json.Unmarshal([]byte(s), &st) != nil {
		return out
	}
	for _, f := range st.Fields {
		out = append(out, deltaField{f.Name, deltaType(f.Type), f.Nullable})
	}
	return out
}

func deltaType(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var t struct {
		Type        string          `json:"type"`
		ElementType json.RawMessage `json:"elementType"`
		KeyType     json.RawMessage `json:"keyType"`
		ValueType   json.RawMessage `json:"valueType"`
		Fields      []any           `json:"fields"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return "?"
	}
	switch t.Type {
	case "array":
		return "array<" + deltaType(t.ElementType) + ">"
	case "map":
		return "map<" + deltaType(t.KeyType) + ", " + deltaType(t.ValueType) + ">"
	case "struct":
		return fmt.Sprintf("struct (%d fields)", len(t.Fields))
	}
	return t.Type
}

// checkpoint reads one checkpoint file (Parquet or JSON) into actions.
func (r *deltaReader) checkpoint(name string, size int64) ([]*deltaAction, error) {
	if strings.HasSuffix(name, ".json") {
		b, _, err := r.get(name, 0, -1)
		if err != nil {
			return nil, err
		}
		return parseDeltaJSON(b)
	}
	// The footer: one read of the tail usually holds it.
	tail := int64(256 << 10)
	if size >= 0 && size < tail {
		tail = size
	}
	var b []byte
	var total int64
	var err error
	if size < 0 {
		b, total, err = r.get(name, 0, -1) // a sidecar of unknown size: small, read whole
		if err != nil {
			return nil, err
		}
		size = total
		if total == 0 {
			total = int64(len(b))
			size = total
		}
		b = b[max(0, int64(len(b))-tail):]
	} else {
		b, _, err = r.get(name, size-tail, tail)
		if err != nil {
			return nil, err
		}
	}
	if len(b) < 8 || string(b[len(b)-4:]) != "PAR1" {
		return nil, errors.New("not a Parquet file")
	}
	fl := int64(binary.LittleEndian.Uint32(b[len(b)-8:]))
	if fl+8 > size {
		return nil, parquet.ErrMalformed
	}
	if fl+8 > int64(len(b)) {
		if b, _, err = r.get(name, size-8-fl, fl+8); err != nil {
			return nil, err
		}
	}
	f, err := parquet.ParseFile(b[len(b)-8-int(fl) : len(b)-8])
	if err != nil {
		return nil, err
	}
	want := map[string]int{}
	look := func(path string, alts ...string) {
		for _, p := range append([]string{path}, alts...) {
			if i := f.Find(p); i >= 0 {
				want[path] = i
				return
			}
		}
	}
	for _, p := range []string{"add.path", "add.size", "add.modificationTime", "add.deletionVector.storageType", "add.deletionVector.pathOrInlineDv",
		"add.deletionVector.offset", "add.deletionVector.cardinality", "remove.path", "remove.deletionTimestamp", "remove.size",
		"remove.deletionVector.storageType", "remove.deletionVector.pathOrInlineDv", "remove.deletionVector.offset",
		"metaData.id", "metaData.name", "metaData.description", "metaData.schemaString", "metaData.format.provider", "metaData.createdTime",
		"metaData.configuration.key", "metaData.configuration.value", "protocol.minReaderVersion", "protocol.minWriterVersion", "sidecar.path"} {
		look(p)
	}
	look("metaData.partitionColumns.element", "metaData.partitionColumns.array", "metaData.partitionColumns.item")
	look("protocol.readerFeatures.element", "protocol.readerFeatures.array", "protocol.readerFeatures.item")
	look("protocol.writerFeatures.element", "protocol.writerFeatures.array", "protocol.writerFeatures.item")
	if i := f.Find("add.stats_parsed.numRecords"); i >= 0 && f.Leaves[i].Path == "add.stats_parsed.numRecords" {
		want["rows"] = i
	} else if i, ok := f.Lookup("add.stats"); ok {
		var sz int64
		for _, g := range f.RowGroups {
			if i < len(g.Chunks) {
				sz += g.Chunks[i].Size
			}
		}
		if sz <= 256<<20 {
			want["add.stats"] = i
		}
	}
	if _, ok := want["add.path"]; !ok {
		return nil, errors.New("no add.path column: not a Delta checkpoint")
	}
	var out []*deltaAction
	for _, g := range f.RowGroups {
		cols, err := r.rowGroup(name, f, g, want)
		if err != nil {
			return nil, err
		}
		out = append(out, checkpointActions(cols, int(g.Rows))...)
	}
	return out, nil
}

// rowGroup reads and decodes the wanted columns of one row group, fetching
// nearby chunks together.
func (r *deltaReader) rowGroup(name string, f *parquet.File, g parquet.RowGroup, want map[string]int) (map[string]*parquet.Column, error) {
	type span struct {
		off, end int64
		keys     []string
	}
	keys := make([]string, 0, len(want))
	for k, i := range want {
		if i < len(g.Chunks) {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(a, b int) bool { return g.Chunks[want[keys[a]]].Start < g.Chunks[want[keys[b]]].Start })
	var spans []span
	for _, k := range keys {
		ch := g.Chunks[want[k]]
		if l := len(spans); l > 0 && ch.Start <= spans[l-1].end+(512<<10) {
			spans[l-1].end = max(spans[l-1].end, ch.Start+ch.Size)
			spans[l-1].keys = append(spans[l-1].keys, k)
			continue
		}
		spans = append(spans, span{ch.Start, ch.Start + ch.Size, []string{k}})
	}
	cols := map[string]*parquet.Column{}
	for _, s := range spans {
		b, _, err := r.get(name, s.off, s.end-s.off)
		if err != nil {
			return nil, err
		}
		for _, k := range s.keys {
			i := want[k]
			ch := g.Chunks[i]
			lo := ch.Start - s.off
			if lo < 0 || lo+ch.Size > int64(len(b)) {
				return nil, parquet.ErrMalformed
			}
			col, err := parquet.Decode(b[lo:lo+ch.Size], ch, f.Leaves[i])
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", f.Leaves[i].Path, err)
			}
			cols[k] = col
		}
	}
	return cols, nil
}

// checkpointActions turns decoded checkpoint columns into actions, row by row.
func checkpointActions(cols map[string]*parquet.Column, rows int) []*deltaAction {
	flat := func(k string) []any {
		c := cols[k]
		out := make([]any, rows)
		if c == nil {
			return out
		}
		for i, row := range c.Rows {
			if int(row) < rows && row >= 0 {
				out[row] = c.Vals[i]
			}
		}
		return out
	}
	list := func(k string) [][]any {
		c := cols[k]
		out := make([][]any, rows)
		if c == nil {
			return out
		}
		for i, row := range c.Rows {
			if c.Vals[i] != nil && int(row) < rows && row >= 0 {
				out[row] = append(out[row], c.Vals[i])
			}
		}
		return out
	}
	str := func(v any) string { s, _ := v.(string); return s }
	i64 := func(v any) int64 { n, _ := v.(int64); return n }
	addPath, addSize, addMod, addStats, addRows := flat("add.path"), flat("add.size"), flat("add.modificationTime"), flat("add.stats"), flat("rows")
	aDT, aDP, aDO, aDC := flat("add.deletionVector.storageType"), flat("add.deletionVector.pathOrInlineDv"), flat("add.deletionVector.offset"), flat("add.deletionVector.cardinality")
	remPath, remTS, remSize := flat("remove.path"), flat("remove.deletionTimestamp"), flat("remove.size")
	rDT, rDP, rDO := flat("remove.deletionVector.storageType"), flat("remove.deletionVector.pathOrInlineDv"), flat("remove.deletionVector.offset")
	mID, mName, mDesc, mSchema, mProv, mCreated := flat("metaData.id"), flat("metaData.name"), flat("metaData.description"), flat("metaData.schemaString"), flat("metaData.format.provider"), flat("metaData.createdTime")
	mParts := list("metaData.partitionColumns.element")
	pR, pW := flat("protocol.minReaderVersion"), flat("protocol.minWriterVersion")
	pRF, pWF := list("protocol.readerFeatures.element"), list("protocol.writerFeatures.element")
	sPath := flat("sidecar.path")
	// The configuration map: keys and values pair up by entry.
	conf := make([]map[string]string, rows)
	if kc, vc := cols["metaData.configuration.key"], cols["metaData.configuration.value"]; kc != nil {
		for i, row := range kc.Rows {
			if kc.Vals[i] == nil || int(row) >= rows || row < 0 {
				continue
			}
			if conf[row] == nil {
				conf[row] = map[string]string{}
			}
			v := ""
			if vc != nil && i < len(vc.Vals) {
				v = str(vc.Vals[i])
			}
			conf[row][str(kc.Vals[i])] = v
		}
	}
	dv := func(t, p, o, c any) *deltaDV {
		if t == nil {
			return nil
		}
		d := &deltaDV{StorageType: str(t), PathOrInlineDv: str(p), Cardinality: i64(c)}
		if o != nil {
			off := i64(o)
			d.Offset = &off
		}
		return d
	}
	var out []*deltaAction
	for i := 0; i < rows; i++ {
		switch {
		case addPath[i] != nil:
			a := &deltaAdd{Path: str(addPath[i]), Size: i64(addSize[i]), ModificationTime: i64(addMod[i]), Stats: str(addStats[i]),
				DeletionVector: dv(aDT[i], aDP[i], aDO[i], aDC[i])}
			if addRows[i] != nil {
				a.Stats = `{"numRecords":` + strconv.FormatInt(i64(addRows[i]), 10) + `}`
			}
			out = append(out, &deltaAction{Add: a})
		case remPath[i] != nil:
			out = append(out, &deltaAction{Remove: &deltaRemove{Path: str(remPath[i]), DeletionTimestamp: i64(remTS[i]), Size: i64(remSize[i]),
				DeletionVector: dv(rDT[i], rDP[i], rDO[i], nil)}})
		case mID[i] != nil:
			m := &deltaMeta{ID: str(mID[i]), Name: str(mName[i]), Description: str(mDesc[i]), SchemaString: str(mSchema[i]), CreatedTime: i64(mCreated[i]), Configuration: conf[i]}
			m.Format.Provider = str(mProv[i])
			for _, v := range mParts[i] {
				m.PartitionColumns = append(m.PartitionColumns, str(v))
			}
			out = append(out, &deltaAction{MetaData: m})
		case pR[i] != nil:
			p := &deltaProto{MinReaderVersion: i64(pR[i]), MinWriterVersion: i64(pW[i])}
			for _, v := range pRF[i] {
				p.ReaderFeatures = append(p.ReaderFeatures, str(v))
			}
			for _, v := range pWF[i] {
				p.WriterFeatures = append(p.WriterFeatures, str(v))
			}
			out = append(out, &deltaAction{Protocol: p})
		case sPath[i] != nil:
			out = append(out, &deltaAction{Sidecar: &struct{ Path string }{str(sPath[i])}})
		}
	}
	return out
}

// ---------- API ----------

var deltaCache sync.Map // result pointer + table -> *deltaReport

func (a *app) apiDeltaLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cont, path := q.Get("cont"), q.Get("path")
	a.mu.RLock()
	res, conn := a.res, a.conn
	var n *node
	var ix *blobIndex
	if res != nil {
		n, _ = find(res.root, cont, path)
		ix = res.idx
	}
	a.mu.RUnlock()
	if res == nil {
		fail(w, 404, errNoScan)
		return
	}
	if conn == nil || conn.client == nil {
		fail(w, 400, errors.New("connect to the account to read the log"))
		return
	}
	if n == nil {
		fail(w, 404, errors.New("no such folder in the scan"))
		return
	}
	history := 25
	if h, err := strconv.Atoi(q.Get("history")); err == nil && h >= 0 && h <= 200 {
		history = h
	}
	key := fmt.Sprintf("%p|%s|%s|%d", res, cont, path, history)
	if v, ok := deltaCache.Load(key); ok && q.Get("fresh") == "" {
		writeJSONResp(w, v)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	rep, err := readDeltaLog(ctx, conn.client, n, ix, res.started, history, res.partial)
	if err != nil {
		fail(w, 502, explain(err))
		return
	}
	deltaCache.Store(key, rep)
	writeJSONResp(w, rep)
}
