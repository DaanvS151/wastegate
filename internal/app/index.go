package app

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// blobIndex keeps a record of every blob a scan lists, in a temporary file, so
// search covers all of them. The tree in memory keeps only each folder's
// largest blobs by name and counts the rest; the index has them all.
//
// Each folder owns the records of its own blobs (node.idx). A folder that is
// listed again gets fresh records and drops its old ones, so the index always
// matches the tree. Records that nothing points to any more stay in the file
// until it is deleted with the scan.
type blobIndex struct {
	f    *os.File
	end  atomic.Int64
	bad  atomic.Bool // a write or read failed: search falls back to the tree
	keep bool        // a saved scan's index, opened to read: closing must not delete it
}

// span is one page of a folder's records in the index file.
type span struct {
	off int64
	n   int32
}

// record flags
const (
	recDeleted  = 1 << 0 // soft-deleted
	recVersion  = 1 << 1 // a previous version, not the current one
	recSnapshot = 1 << 2
	recAccessed = 1 << 3 // a last access time follows (only where tracking is on: free elsewhere)
)

type record struct {
	name                         string // relative to the folder
	size, mod, created, accessed int64  // accessed: 0 unless last access tracking recorded a time
	tier, btype, flags           uint8
}

func indexDir() string { return filepath.Join(os.TempDir(), "Wastegate") }

func newBlobIndex() (*blobIndex, error) {
	if err := os.MkdirAll(indexDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(indexDir(), "index-*.bin")
	if err != nil {
		return nil, err
	}
	return &blobIndex{f: f}, nil
}

// close deletes the index file. Safe on nil.
func (x *blobIndex) close() {
	if x == nil {
		return
	}
	name := x.f.Name()
	x.f.Close()
	if !x.keep {
		os.Remove(name)
	}
}

// removeStaleIndexes deletes index files that runs which ended without
// cleaning up (a crash, a killed process) left behind.
func removeStaleIndexes() {
	ents, _ := os.ReadDir(indexDir())
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "index-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 3*24*time.Hour {
			os.Remove(filepath.Join(indexDir(), e.Name()))
		}
	}
}

// add writes one page of records and returns where they are.
func (x *blobIndex) add(buf []byte) (span, bool) {
	if x.bad.Load() {
		return span{}, false
	}
	off := x.end.Add(int64(len(buf))) - int64(len(buf))
	if _, err := x.f.WriteAt(buf, off); err != nil {
		x.bad.Store(true)
		return span{}, false
	}
	return span{off, int32(len(buf))}, true
}

func recFlags(b *listing.Blob) uint8 {
	var f uint8
	if b.Deleted {
		f |= recDeleted
	}
	if b.Snapshot != "" {
		f |= recSnapshot
	} else if b.VersionID != "" && !b.IsCurrent {
		f |= recVersion
	}
	return f
}

func appendRecord(buf []byte, rel string, b *listing.Blob) []byte {
	buf = binary.AppendUvarint(buf, uint64(len(rel)))
	buf = append(buf, rel...)
	buf = binary.AppendUvarint(buf, uint64(b.Size))
	buf = binary.AppendVarint(buf, b.Modified)
	buf = binary.AppendVarint(buf, b.Created)
	if b.Accessed > 0 {
		buf = append(buf, b.Tier, b.BlobType, recFlags(b)|recAccessed)
		return binary.AppendVarint(buf, b.Accessed)
	}
	return append(buf, b.Tier, b.BlobType, recFlags(b))
}

var errBadIndex = errors.New("blob index is damaged")

// each calls fn for every record in spans, reusing buf for reads.
func (x *blobIndex) each(spans []span, buf *[]byte, fn func(r *record)) error {
	var r record
	for _, s := range spans {
		if cap(*buf) < int(s.n) {
			*buf = make([]byte, s.n)
		}
		b := (*buf)[:s.n]
		if _, err := x.f.ReadAt(b, s.off); err != nil {
			x.bad.Store(true)
			return err
		}
		for len(b) > 0 {
			l, k := binary.Uvarint(b)
			if k <= 0 || uint64(len(b)-k) < l {
				x.bad.Store(true)
				return errBadIndex
			}
			r.name = string(b[k : k+int(l)])
			b = b[k+int(l):]
			size, k1 := binary.Uvarint(b)
			if k1 <= 0 {
				return errBadIndex
			}
			b = b[k1:]
			mod, k2 := binary.Varint(b)
			if k2 <= 0 {
				return errBadIndex
			}
			b = b[k2:]
			cr, k3 := binary.Varint(b)
			if k3 <= 0 || len(b)-k3 < 3 {
				return errBadIndex
			}
			b = b[k3:]
			r.size, r.mod, r.created = int64(size), mod, cr
			r.tier, r.btype, r.flags = b[0], b[1], b[2]
			b = b[3:]
			r.accessed = 0
			if r.flags&recAccessed != 0 {
				at, k4 := binary.Varint(b)
				if k4 <= 0 {
					return errBadIndex
				}
				r.accessed, b = at, b[k4:]
			}
			fn(&r)
		}
	}
	return nil
}
