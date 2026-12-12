package main

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Delta Lake tables, found from the listing alone: a folder with a _delta_log
// sub-folder is a table. Its data files, partitions and transaction log are
// all in the scan's index, so the inventory and most health checks cost no
// requests. Reading the log itself (deltalog.go) is on demand.

type deltaTable struct {
	Cont         string   `json:"cont"`
	Path         string   `json:"path"`
	Bytes        int64    `json:"bytes"`      // data: everything outside _delta_log
	Files        int64    `json:"files"`      //
	DataFiles    int64    `json:"dataFiles"`  // .parquet data files
	DataBytes    int64    `json:"dataBytes"`  //
	SmallFiles   int64    `json:"smallFiles"` // data files under deltaSmall
	SmallBytes   int64    `json:"smallBytes"` //
	LogBytes     int64    `json:"logBytes"`
	LogFiles     int64    `json:"logFiles"`
	Commits      int64    `json:"commits"`      // commit files kept in the log
	Version      int64    `json:"version"`      // the latest; -1 when no commit is listed
	FirstVersion int64    `json:"firstVersion"` // the oldest commit kept
	Checkpoint   int64    `json:"checkpoint"`   // the latest checkpoint; -1 for none
	Checkpoints  int64    `json:"checkpoints"`  // checkpoints kept
	LastCommit   int64    `json:"lastCommit"`   // Unix seconds
	FirstCommit  int64    `json:"firstCommit"`  // the oldest kept commit's time
	PartKeys     []string `json:"partKeys"`     // partition columns, outermost first
	Parts        int64    `json:"parts"`        // partition folders at the deepest level
	DVFiles      int64    `json:"dvFiles"`      // deletion vector files
	DVBytes      int64    `json:"dvBytes"`
	CDFBytes     int64    `json:"cdfBytes"`     // change data feed (_change_data)
	IcebergFiles int64    `json:"icebergFiles"` // Iceberg metadata kept beside the log (Fabric, UniForm)
	IcebergBytes int64    `json:"icebergBytes"`
	Issues       []string `json:"issues"` // optimize, checkpoint, logs, stale, empty
}

const (
	deltaSmall     = 32 << 20 // a data file under this is small for Delta (OPTIMIZE targets 128 MiB-1 GiB)
	deltaStaleDays = 90
)

var (
	deltaCommit     = regexp.MustCompile(`^(\d{20})\.json$`)
	deltaCheckpoint = regexp.MustCompile(`^(\d{20})\.checkpoint(\.\d{10}\.\d{10}|\.[0-9a-fA-F-]{36})?\.(parquet|json)$`)
	partDir         = regexp.MustCompile(`^([^=]+)=`)
)

// icebergMeta returns the table's Iceberg metadata folder, if it has one.
// Fabric (and Delta UniForm) keep Iceberg metadata for a Delta table in
// metadata/ beside _delta_log, so Iceberg engines can read it. It is neither
// the table's data nor anything VACUUM should remove.
func icebergMeta(n *node, ix *blobIndex) *node {
	for _, d := range n.dirs {
		if d.name != "metadata" {
			continue
		}
		found := false
		var buf []byte
		eachFile(d, ix, &buf, func(name string, size, mod int64) {
			base := name[strings.LastIndexByte(name, '/')+1:]
			if base == "version-hint.text" || strings.HasSuffix(base, ".metadata.json") {
				found = true
			}
		}, false)
		if found {
			return d
		}
	}
	return nil
}

// isDeltaTable says whether a folder holds a Delta table.
func isDeltaTable(n *node) *node {
	for _, d := range n.dirs {
		if d.name == "_delta_log" {
			return d
		}
	}
	return nil
}

// deltaTables finds every Delta table under root and measures it from the index.
func deltaTables(root *node, ix *blobIndex, started time.Time) []deltaTable {
	out := []deltaTable{}
	var buf []byte
	var walk func(n *node)
	walk = func(n *node) {
		logN := isDeltaTable(n)
		if logN == nil {
			for _, c := range n.dirs {
				walk(c)
			}
			return
		}
		t := deltaTable{Cont: n.cont, Path: n.path(), Version: -1, FirstVersion: -1, Checkpoint: -1, PartKeys: []string{}, Issues: []string{}}
		t.LogBytes, t.LogFiles = logN.total.size, logN.total.count
		t.Bytes, t.Files = n.total.size-logN.total.size, n.total.count-logN.total.count
		ice := icebergMeta(n, ix)
		if ice != nil {
			t.IcebergFiles, t.IcebergBytes = ice.total.count, ice.total.size
			t.Bytes, t.Files = t.Bytes-ice.total.size, t.Files-ice.total.count
		}
		// The log: commits and checkpoints by version.
		eachFile(logN, ix, &buf, func(name string, size, mod int64) {
			base := name[strings.LastIndexByte(name, '/')+1:]
			if m := deltaCommit.FindStringSubmatch(base); m != nil {
				v, _ := strconv.ParseInt(m[1], 10, 64)
				t.Commits++
				if v > t.Version {
					t.Version, t.LastCommit = v, mod
				}
				if t.FirstVersion < 0 || v < t.FirstVersion {
					t.FirstVersion, t.FirstCommit = v, mod
				}
			} else if m := deltaCheckpoint.FindStringSubmatch(base); m != nil {
				v, _ := strconv.ParseInt(m[1], 10, 64)
				if v > t.Checkpoint {
					t.Checkpoint = v
				}
				if m[2] == "" || strings.HasPrefix(m[2], ".0000000001.") || len(m[2]) == 37 {
					t.Checkpoints++ // count a multi-part checkpoint once
				}
			}
		}, true)
		// Partition columns: nested key=value folders.
		for p := n; ; {
			var next *node
			for _, d := range p.dirs {
				if m := partDir.FindStringSubmatch(d.name); m != nil {
					t.PartKeys = append(t.PartKeys, m[1])
					next = d
					break
				}
			}
			if next == nil {
				break
			}
			p = next
		}
		// Data files, deletion vectors and change data.
		var data func(d *node, depth int)
		data = func(d *node, depth int) {
			if depth == len(t.PartKeys) && depth > 0 && partDir.MatchString(d.name) {
				t.Parts++
			}
			cdf := strings.HasPrefix(d.prefix, n.prefix+"_change_data/")
			if cdf {
				t.CDFBytes += d.direct.size
			}
			eachFile(d, ix, &buf, func(name string, size, mod int64) {
				base := name[strings.LastIndexByte(name, '/')+1:]
				switch {
				case cdf:
				case strings.HasPrefix(base, "deletion_vector_") && strings.HasSuffix(base, ".bin"):
					t.DVFiles++
					t.DVBytes += size
				case strings.HasSuffix(base, ".parquet"):
					t.DataFiles++
					t.DataBytes += size
					if size < deltaSmall {
						t.SmallFiles++
						t.SmallBytes += size
					}
				}
			}, false)
			for _, c := range d.dirs {
				if c != logN && c != ice {
					data(c, depth+1)
				}
			}
		}
		data(n, 0)
		// What deserves attention.
		if t.SmallFiles >= 50 && t.SmallFiles*2 >= t.DataFiles {
			t.Issues = append(t.Issues, "optimize")
		}
		if t.Version >= 0 && t.Version-max(t.Checkpoint, 0) > 100 {
			t.Issues = append(t.Issues, "checkpoint")
		}
		if t.FirstCommit > 0 && t.Commits > 500 && started.Unix()-t.FirstCommit > 90*86400 {
			t.Issues = append(t.Issues, "logs")
		}
		if t.Version < 0 && t.Checkpoint < 0 {
			t.Issues = append(t.Issues, "empty") // a leftover: no commit, so its files belong to no table
		}
		if t.LastCommit > 0 && started.Unix()-t.LastCommit > deltaStaleDays*86400 {
			t.Issues = append(t.Issues, "stale")
		}
		out = append(out, t)
		// A table can hold no other table.
	}
	walk(root)
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes+out[i].LogBytes > out[j].Bytes+out[j].LogBytes })
	return out
}

// eachFile calls fn for each current blob directly in n (deep: and below it),
// from the index when there is one, otherwise from what the tree kept.
func eachFile(n *node, ix *blobIndex, buf *[]byte, fn func(name string, size, mod int64), deep bool) {
	if ix != nil {
		ix.each(n.idx, buf, func(rc *record) {
			if rc.flags == 0 {
				fn(rc.name, rc.size, rc.mod)
			}
		})
	} else {
		for _, f := range n.files {
			fn(f.name, f.size, f.mod)
		}
	}
	if deep {
		for _, c := range n.dirs {
			eachFile(c, ix, buf, fn, true)
		}
	}
}
