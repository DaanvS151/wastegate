package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DaanvS151/wastegate/internal/parquet"
)

// Schema drift, on demand: the footers of up to driftFiles Parquet files under
// a folder, spread from the oldest to the newest, compared column by column.
// Each footer costs one small read (two when it is bigger than the tail read).

const (
	driftFiles = 32
	driftTail  = 64 << 10
)

type driftColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type driftSchema struct {
	Columns []driftColumn `json:"columns"`
	Files   int           `json:"files"` // sampled files with this schema
	First   int64         `json:"first"` // modified time of the oldest sampled
	Last    int64         `json:"last"`
	Example string        `json:"example"`
}

type driftChange struct {
	From    int      `json:"from"` // indexes into Schemas
	To      int      `json:"to"`
	When    int64    `json:"when"` // first seen
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"` // "amount: INT32 → DOUBLE"
}

type driftReport struct {
	Cont      string        `json:"cont"`
	Path      string        `json:"path"`
	Total     int           `json:"total"`   // Parquet files under the folder
	Sampled   int           `json:"sampled"` // footers read
	Failed    int           `json:"failed"`  // footers that couldn't be read
	ReadBytes int64         `json:"readBytes"`
	Schemas   []driftSchema `json:"schemas"` // by first appearance
	Changes   []driftChange `json:"changes"` // each new schema against the one before it
	// Alternating: an earlier schema came back after another, so files with
	// different schemas were written over the same period (several writers).
	Alternating bool  `json:"alternating"`
	Delta       bool  `json:"delta"` // a Delta table: its schema is in the log; these are its files on storage
	Millis      int64 `json:"millis"`
}

func colType(c parquet.ColumnInfo) string {
	t := c.Type
	if c.Logical != "" {
		t += " (" + c.Logical + ")"
	}
	if c.Repeated {
		t = "repeated " + t
	}
	return t
}

// footerSchema reads a Parquet file's footer and returns its columns.
func footerSchema(ctx context.Context, c *blobClient, cont, name string, size int64) ([]driftColumn, int64, error) {
	if size < 12 {
		return nil, 0, errors.New("too small for Parquet")
	}
	tail := min(size, int64(driftTail))
	b, _, _, err := c.rangeRead(ctx, cont, name, size-tail, tail)
	read := int64(len(b))
	if err != nil {
		return nil, read, err
	}
	if len(b) < 8 || string(b[len(b)-4:]) != "PAR1" {
		return nil, read, errors.New("not a Parquet file")
	}
	fl := int64(binary.LittleEndian.Uint32(b[len(b)-8:]))
	if fl+8 > size {
		return nil, read, parquet.ErrMalformed
	}
	if fl+8 > int64(len(b)) {
		if b, _, _, err = c.rangeRead(ctx, cont, name, size-8-fl, fl+8); err != nil {
			return nil, read, err
		}
		read += int64(len(b))
	}
	info, err := parquet.ParseInfo(b[len(b)-8-int(fl) : len(b)-8])
	if err != nil {
		return nil, read, err
	}
	cols := make([]driftColumn, len(info.Columns))
	for i, col := range info.Columns {
		cols[i] = driftColumn{col.Name, colType(col)}
	}
	return cols, read, nil
}

func schemaKey(cols []driftColumn) string {
	var sb strings.Builder
	for _, c := range cols {
		sb.WriteString(c.Name + "\x00" + c.Type + "\x01")
	}
	return sb.String()
}

func measureDrift(ctx context.Context, c *blobClient, n *node, ix *blobIndex) (*driftReport, error) {
	t0 := time.Now()
	rep := &driftReport{Cont: n.cont, Path: n.path(), Schemas: []driftSchema{}, Changes: []driftChange{}}
	type file struct {
		name      string
		size, mod int64
	}
	var files []file
	var buf []byte
	var walk func(d *node)
	walk = func(d *node) {
		if d.name == "_delta_log" && d != n {
			return
		}
		eachFile(d, ix, &buf, func(name string, size, mod int64) {
			if strings.HasSuffix(strings.ToLower(name), ".parquet") {
				files = append(files, file{d.prefix + name, size, mod})
			}
		}, false)
		for _, k := range d.dirs {
			walk(k)
		}
	}
	walk(n)
	rep.Total = len(files)
	if len(files) == 0 {
		return nil, errors.New("no Parquet files under this folder")
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].mod != files[j].mod {
			return files[i].mod < files[j].mod
		}
		return files[i].name < files[j].name
	})
	// Evenly spread over time, always the oldest and the newest.
	var pick []file
	if len(files) <= driftFiles {
		pick = files
	} else {
		for i := 0; i < driftFiles; i++ {
			pick = append(pick, files[i*(len(files)-1)/(driftFiles-1)])
		}
	}
	got := make([][]driftColumn, len(pick))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, f := range pick {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, f file) {
			defer wg.Done()
			defer func() { <-sem }()
			cols, read, err := footerSchema(ctx, c, n.cont, f.name, f.size)
			mu.Lock()
			rep.ReadBytes += read
			if err != nil {
				rep.Failed++
			} else {
				got[i] = cols
				rep.Sampled++
			}
			mu.Unlock()
		}(i, f)
	}
	wg.Wait()
	if rep.Sampled == 0 {
		return nil, fmt.Errorf("no footer could be read (%d tried)", len(pick))
	}
	// Group by schema, in order of first appearance (files are by time).
	index := map[string]int{}
	prev := -1
	for i, cols := range got {
		if cols == nil {
			continue
		}
		k := schemaKey(cols)
		si, ok := index[k]
		if !ok {
			si = len(rep.Schemas)
			index[k] = si
			rep.Schemas = append(rep.Schemas, driftSchema{Columns: cols, First: pick[i].mod, Example: pick[i].name})
		}
		s := &rep.Schemas[si]
		s.Files++
		s.Last = pick[i].mod
		if prev >= 0 && prev != si {
			if ok { // an earlier schema again
				rep.Alternating = true
			} else {
				rep.Changes = append(rep.Changes, schemaDiff(rep.Schemas[prev].Columns, cols, prev, si, pick[i].mod))
			}
		}
		prev = si
	}
	rep.Delta = isDeltaTable(n) != nil
	rep.Millis = time.Since(t0).Milliseconds()
	return rep, nil
}

// schemaDiff says what changed from one schema to the next.
func schemaDiff(a, b []driftColumn, from, to int, when int64) driftChange {
	ch := driftChange{From: from, To: to, When: when, Added: []string{}, Removed: []string{}, Changed: []string{}}
	at := map[string]string{}
	for _, c := range a {
		at[c.Name] = c.Type
	}
	bt := map[string]bool{}
	for _, c := range b {
		bt[c.Name] = true
		if t, ok := at[c.Name]; !ok {
			ch.Added = append(ch.Added, c.Name+" ("+c.Type+")")
		} else if t != c.Type {
			ch.Changed = append(ch.Changed, c.Name+": "+t+" → "+c.Type)
		}
	}
	for _, c := range a {
		if !bt[c.Name] {
			ch.Removed = append(ch.Removed, c.Name)
		}
	}
	return ch
}

func (a *app) apiDrift(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a.mu.RLock()
	res, conn := a.res, a.conn
	var n *node
	var ix *blobIndex
	if res != nil {
		n, _ = find(res.root, q.Get("cont"), q.Get("path"))
		ix = res.idx
	}
	a.mu.RUnlock()
	if res == nil || conn == nil || conn.client == nil {
		fail(w, 400, errNoScan)
		return
	}
	if n == nil {
		fail(w, 404, errors.New("no such folder in the scan"))
		return
	}
	if ix != nil && ix.bad.Load() {
		ix = nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	rep, err := measureDrift(ctx, conn.client, n, ix)
	if err != nil {
		fail(w, 502, explain(err))
		return
	}
	writeJSONResp(w, rep)
}
