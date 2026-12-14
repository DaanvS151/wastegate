package main

import (
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Data health diagnostics, computed from the listing alone: no file is read.
// They answer "is something wrong with how this data is laid out or fed?":
// small-file fragmentation, partitioned datasets with gaps, stale feeds or
// skew, dated file series and backups piling up, empty or invalid files, and
// big volumes of uncompressed text. Every blob counts: they read the index.

type smallFinding struct {
	Cont     string `json:"cont"`
	Path     string `json:"path"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes"`
	Ext      string `json:"ext"`
	Columnar bool   `json:"columnar"`
}

type partFinding struct {
	Cont       string   `json:"cont"`
	Path       string   `json:"path"`
	Key        string   `json:"key"`     // partition key, or "date"
	Cadence    string   `json:"cadence"` // daily, monthly, yearly, or "" (not dates)
	Parts      int      `json:"parts"`
	Bytes      int64    `json:"bytes"`
	First      string   `json:"first,omitempty"`
	Last       string   `json:"last,omitempty"`
	Missing    int      `json:"missing"`
	MissingEx  []string `json:"missingEx,omitempty"`
	StaleDays  int      `json:"staleDays"` // days since the last partition's date, by the scan's date
	TopName    string   `json:"topName"`
	TopShare   float64  `json:"topShare"` // biggest partition's share of the bytes
	MedianSize int64    `json:"medianSize"`
}

type seriesFinding struct {
	Cont      string   `json:"cont"`
	Path      string   `json:"path"`    // folder
	Pattern   string   `json:"pattern"` // file name with the date as {date}
	Files     int      `json:"files"`
	Bytes     int64    `json:"bytes"`
	First     string   `json:"first"`
	Last      string   `json:"last"`
	Cadence   string   `json:"cadence"`
	Missing   int      `json:"missing"`
	MissingEx []string `json:"missingEx,omitempty"`
	StaleDays int      `json:"staleDays"`
	Backup    bool     `json:"backup"`
}

type emptyFinding struct {
	Cont   string   `json:"cont"`
	Path   string   `json:"path"`
	Files  int      `json:"files"`
	Sample []string `json:"sample"`
	Why    string   `json:"why"` // "empty" or "invalid parquet"
}

type textFinding struct {
	Cont     string `json:"cont"`
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Files    int64  `json:"files"`
	OldBytes int64  `json:"oldBytes"` // not modified in 30 days
	Ext      string `json:"ext"`
}

type diagnostics struct {
	Small        []smallFinding  `json:"small"`
	SmallFiles   int64           `json:"smallFiles"` // across the flagged folders
	Partitions   []partFinding   `json:"partitions"`
	Series       []seriesFinding `json:"series"`
	Empty        []emptyFinding  `json:"empty"`
	EmptyFiles   int             `json:"emptyFiles"`
	Uncompressed []textFinding   `json:"uncompressed"`
	Delta        []deltaTable    `json:"delta"` // Delta Lake tables
	TextBytes    int64           `json:"textBytes"`
	Complete     bool            `json:"complete"` // every blob was seen (the index was there)
	Day          string          `json:"day"`      // the scan's date, the reference for staleness
}

var (
	columnarExts = map[string]bool{"parquet": true, "orc": true, "avro": true}
	textDataExts = map[string]bool{"csv": true, "tsv": true, "json": true, "jsonl": true, "ndjson": true, "txt": true, "log": true, "xml": true}
	dataExts     = map[string]bool{"csv": true, "tsv": true, "json": true, "jsonl": true, "ndjson": true, "parquet": true, "orc": true, "avro": true, "xml": true, "txt": true, "gz": true, "xlsx": true}
	markerName   = regexp.MustCompile(`(?i)^(_success|_committed_.*|_started_.*|\.keep|\.gitkeep|_temporary|.*\.crc)$`)
	backupWord   = regexp.MustCompile(`(?i)(backup|bckup|bkp|bak|snapshot|dump|archive|export)`)
	backupExt    = map[string]bool{"bak": true, "bacpac": true, "dump": true, "dmp": true, "tar": true, "7z": true, "zip": true}
	dateInName   = regexp.MustCompile(`(19|20)\d{2}[-_.]?(0[1-9]|1[0-2])[-_.]?(0[1-9]|[12]\d|3[01])`)
	timeAfter    = regexp.MustCompile(`^[-_T ]?\d{4,6}`)
	hiveDir      = regexp.MustCompile(`^([A-Za-z_][\w.-]*)=(.*)$`)
	yearDir      = regexp.MustCompile(`^(?:year=)?((?:19|20)\d{2})$`)
	monthDir     = regexp.MustCompile(`^(?:month=)?(0?[1-9]|1[0-2])$`)
	dayDir       = regexp.MustCompile(`^(?:day=)?(0?[1-9]|[12]\d|3[01])$`)
)

// parseDay reads a date written as 2024-05-17, 20240517 or 2024_05_17.
func parseDay(s string) (time.Time, bool) {
	d := strings.NewReplacer("-", "", "_", "", ".", "").Replace(s)
	if len(d) >= 8 {
		if t, err := time.Parse("20060102", d[:8]); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var errNoScan = errors.New("no scan yet")

func (a *app) apiDiagnostics(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock() // fills the cache
	defer a.mu.Unlock()
	if a.res == nil {
		fail(w, 404, errNoScan)
		return
	}
	if a.res.diag == nil || a.res.diagRev != a.res.rev {
		a.res.diag, a.res.diagRev = computeDiagnostics(a.res.root, a.res.idx, a.res.started), a.res.rev
	}
	writeJSONResp(w, a.res.diag)
}

func computeDiagnostics(root *node, ix *blobIndex, started time.Time) *diagnostics {
	if ix != nil && ix.bad.Load() {
		ix = nil
	}
	today := started.UTC().Truncate(24 * time.Hour)
	d := &diagnostics{Complete: ix != nil, Day: today.Format("2006-01-02"), // empty lists, never null
		Small: []smallFinding{}, Partitions: []partFinding{}, Series: []seriesFinding{}, Empty: []emptyFinding{}, Uncompressed: []textFinding{}}
	var buf []byte
	d.Delta = deltaTables(root, ix, started)
	var walk func(n *node, inDelta bool)
	walk = func(n *node, inDelta bool) {
		if n.name == "_delta_log" && n.kind != kindContainer {
			return // a Delta table's log: deltaTables reads it
		}
		inDelta = inDelta || isDeltaTable(n) != nil
		p := n.path()
		// The folder's own blobs: from the index (all), or what the tree kept.
		type file struct {
			name      string
			size, mod int64
		}
		var files []file
		if ix != nil {
			ix.each(n.idx, &buf, func(rc *record) {
				if rc.flags == 0 {
					files = append(files, file{rc.name, rc.size, rc.mod})
				}
			})
		} else {
			for _, f := range n.files {
				files = append(files, file{f.name, f.size, f.mod})
			}
		}
		// Small files: many files far below a useful size.
		if dc := n.direct.count; dc > 0 && !inDelta { // Delta tables report their own small files
			avg := n.direct.size / dc
			ext, extN := "", int64(0)
			for _, e := range n.exts {
				if e.count > extN {
					ext, extN = e.ext, e.count
				}
			}
			col := columnarExts[ext]
			if (col && dc >= 100 && avg < 8<<20) || (!col && dc >= 1000 && avg < 256<<10) {
				d.Small = append(d.Small, smallFinding{n.cont, p, dc, n.direct.size, ext, col})
				d.SmallFiles += dc
			}
		}
		// Empty or invalid data files (job markers excluded).
		var bad []string
		var empties, invalid int
		for _, f := range files {
			if f.size >= 12 {
				continue
			}
			base := f.name[strings.LastIndexByte(f.name, '/')+1:]
			ext := extOf(base)
			switch {
			case !dataExts[ext] || markerName.MatchString(base):
			case f.size == 0:
				bad, empties = append(bad, base), empties+1
			case ext == "parquet" && f.size < 12:
				bad, invalid = append(bad, base), invalid+1
			}
		}
		why := "empty" // all of them empty, all invalid, or some of each
		switch {
		case invalid > 0 && empties == 0:
			why = "invalid parquet"
		case invalid > 0:
			why = "mixed"
		}
		if len(bad) > 0 {
			sample := bad
			if len(sample) > 5 {
				sample = sample[:5]
			}
			d.Empty = append(d.Empty, emptyFinding{n.cont, p, len(bad), sample, why})
			d.EmptyFiles += len(bad)
		}
		// Uncompressed text, per folder.
		var tb, tf, old int64
		byExt := map[string]int64{}
		for _, f := range files {
			if e := extOf(f.name); textDataExts[e] {
				tb += f.size
				tf++
				byExt[e] += f.size
				if started.Unix()-f.mod > 30*86400 {
					old += f.size
				}
			}
		}
		tx := ""
		for e, b := range byExt {
			if tx == "" || b > byExt[tx] {
				tx = e
			}
		}
		if tb > 0 {
			d.TextBytes += tb
			if tb >= 1<<30 {
				d.Uncompressed = append(d.Uncompressed, textFinding{n.cont, p, tb, tf, old, tx})
			}
		}
		// Dated file series in this folder.
		series := map[string]*seriesFinding{}
		dates := map[string][]time.Time{}
		for _, f := range files {
			base := f.name[strings.LastIndexByte(f.name, '/')+1:]
			digits := 0
			for i := 0; i < len(base) && digits < 8; i++ {
				if base[i] >= '0' && base[i] <= '9' {
					digits++
				}
			}
			if digits < 8 {
				continue
			}
			loc := dateInName.FindAllStringIndex(base, -1)
			if len(loc) == 0 {
				continue
			}
			l := loc[len(loc)-1]
			day, ok := parseDay(base[l[0]:l[1]])
			if !ok {
				continue
			}
			rest := base[l[1]:]
			if m := timeAfter.FindString(rest); m != "" {
				rest = "{time}" + rest[len(m):]
			}
			pat := base[:l[0]] + "{date}" + rest
			s := series[pat]
			if s == nil {
				s = &seriesFinding{Cont: n.cont, Path: p, Pattern: pat, Backup: backupWord.MatchString(base) || backupExt[extOf(base)]}
				series[pat] = s
			}
			s.Files++
			s.Bytes += f.size
			dates[pat] = append(dates[pat], day)
		}
		for pat, s := range series {
			if s.Files < 5 {
				continue
			}
			dateStats(dates[pat], today, &s.First, &s.Last, &s.Cadence, &s.Missing, &s.MissingEx, &s.StaleDays)
			d.Series = append(d.Series, *s)
		}
		// Partitioned datasets: most sub-folders are partitions of one key.
		if pf := partitions(n, today); pf != nil {
			d.Partitions = append(d.Partitions, *pf)
			return // its partitions are reported as one dataset
		}
		for _, c := range n.dirs {
			walk(c, inDelta)
		}
	}
	walk(root, false)
	sort.Slice(d.Small, func(i, j int) bool { return d.Small[i].Files > d.Small[j].Files })
	sort.Slice(d.Partitions, func(i, j int) bool { return d.Partitions[i].Bytes > d.Partitions[j].Bytes })
	sort.Slice(d.Series, func(i, j int) bool { return d.Series[i].Bytes > d.Series[j].Bytes })
	sort.Slice(d.Empty, func(i, j int) bool { return d.Empty[i].Files > d.Empty[j].Files })
	sort.Slice(d.Uncompressed, func(i, j int) bool { return d.Uncompressed[i].Bytes > d.Uncompressed[j].Bytes })
	cut := func(n int) int {
		if n > 50 {
			return 50
		}
		return n
	}
	d.Small, d.Partitions, d.Series = d.Small[:cut(len(d.Small))], d.Partitions[:cut(len(d.Partitions))], d.Series[:cut(len(d.Series))]
	d.Empty, d.Uncompressed = d.Empty[:cut(len(d.Empty))], d.Uncompressed[:cut(len(d.Uncompressed))]
	return d
}

// dateStats finds a date list's range, cadence, gaps and staleness.
func dateStats(ds []time.Time, today time.Time, first, last, cadence *string, missing *int, ex *[]string, stale *int) {
	sort.Slice(ds, func(i, j int) bool { return ds[i].Before(ds[j]) })
	uniq := ds[:0:0]
	for i, t := range ds {
		if i == 0 || !t.Equal(ds[i-1]) {
			uniq = append(uniq, t)
		}
	}
	if len(uniq) == 0 {
		return
	}
	*first, *last = uniq[0].Format("2006-01-02"), uniq[len(uniq)-1].Format("2006-01-02")
	// The cadence is the most common step between dates.
	steps := map[int]int{}
	for i := 1; i < len(uniq); i++ {
		steps[int(uniq[i].Sub(uniq[i-1]).Hours()/24)]++
	}
	best, bestN := 0, 0
	for s, c := range steps {
		if c > bestN || (c == bestN && s < best) {
			best, bestN = s, c
		}
	}
	switch {
	case best == 1:
		*cadence = "daily"
	case best == 7:
		*cadence = "weekly"
	case best >= 28 && best <= 31:
		*cadence = "monthly"
	}
	*stale = int(today.Sub(uniq[len(uniq)-1]).Hours() / 24)
	if *cadence == "daily" && bestN*2 >= len(uniq)-1 { // gaps only where the feed really is daily
		have := map[string]bool{}
		for _, t := range uniq {
			have[t.Format("2006-01-02")] = true
		}
		for t := uniq[0]; !t.After(uniq[len(uniq)-1]); t = t.AddDate(0, 0, 1) {
			if k := t.Format("2006-01-02"); !have[k] {
				*missing++
				if len(*ex) < 10 {
					*ex = append(*ex, k)
				}
			}
		}
	}
}

// partitions reports n as a partitioned dataset when at least three
// sub-folders, and 80% of them, are partitions of one key: key=value,
// year/month/day folders, or folders named by date.
func partitions(n *node, today time.Time) *partFinding {
	if len(n.dirs) == 0 {
		return nil
	}
	keys := map[string]int{}
	for _, c := range n.dirs {
		switch {
		case hiveDir.MatchString(c.name):
			keys[hiveDir.FindStringSubmatch(c.name)[1]]++
		case yearDir.MatchString(c.name):
			keys["year"]++
		default:
			if _, ok := parseDay(c.name); ok && len(c.name) <= 10 {
				keys["date"]++
			}
		}
	}
	key, kn := "", 0
	for k, v := range keys {
		if v > kn {
			key, kn = k, v
		}
	}
	// Year folders count by the days below them (checked once dates are read).
	if (kn < 3 && key != "year") || kn*5 < len(n.dirs)*4 {
		return nil
	}
	pf := &partFinding{Cont: n.cont, Path: n.path(), Key: key, Bytes: n.total.size}
	type part struct {
		name string
		size int64
	}
	var parts, leaves []part // leaves: day (or month) folders under year folders
	var days []time.Time
	monthly := false
	for _, c := range n.dirs {
		parts = append(parts, part{c.name, c.total.size})
		// Dates: the folder's own value, or year folders down to month and day.
		val := c.name
		if m := hiveDir.FindStringSubmatch(c.name); m != nil {
			val = m[2]
		}
		if t, ok := parseDay(val); ok {
			days = append(days, t)
			continue
		}
		if m := yearDir.FindStringSubmatch(c.name); m != nil {
			y, _ := strconv.Atoi(m[1])
			for _, mo := range c.dirs {
				mm := monthDir.FindStringSubmatch(mo.name)
				if mm == nil {
					continue
				}
				mon, _ := strconv.Atoi(mm[1])
				found := false
				for _, dd := range mo.dirs {
					if dm := dayDir.FindStringSubmatch(dd.name); dm != nil {
						day, _ := strconv.Atoi(dm[1])
						t := time.Date(y, time.Month(mon), day, 0, 0, 0, 0, time.UTC)
						days = append(days, t)
						leaves = append(leaves, part{t.Format("2006-01-02"), dd.total.size})
						found = true
					}
				}
				if !found {
					t := time.Date(y, time.Month(mon), 1, 0, 0, 0, 0, time.UTC)
					days = append(days, t)
					leaves = append(leaves, part{t.Format("2006-01"), mo.total.size})
					monthly = true
				}
			}
		}
	}
	if key == "year" && len(days) < 3 {
		return nil
	}
	if len(leaves) > 0 { // skew among days (or months), not years
		parts = leaves
	}
	pf.Parts = len(parts)
	sizes := make([]int64, len(parts))
	for i, p := range parts {
		sizes[i] = p.size
		if share := float64(p.size) / float64(max(n.total.size, 1)); p.size > 0 && share > pf.TopShare {
			pf.TopShare, pf.TopName = share, p.name
		}
	}
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] < sizes[j] })
	pf.MedianSize = sizes[len(sizes)/2]
	if len(days) >= 3 {
		pf.Parts = len(days)
		dateStats(days, today, &pf.First, &pf.Last, &pf.Cadence, &pf.Missing, &pf.MissingEx, &pf.StaleDays)
		if monthly && pf.Cadence == "" {
			pf.Cadence = "monthly"
		}
	}
	return pf
}
