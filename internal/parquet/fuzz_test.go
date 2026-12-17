package parquet

import (
	"os"
	"path/filepath"
	"testing"
)

// fixtures are the test files pyarrow wrote, whole.
func fixtures(f *testing.F) [][]byte {
	files, _ := filepath.Glob("testdata/pq/*.parquet")
	if len(files) == 0 {
		f.Fatal("no fixtures")
	}
	var out [][]byte
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			f.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// footer is a file's metadata bytes, as the app reads them from a blob's end.
func footer(b []byte) []byte {
	if len(b) < 12 || string(b[len(b)-4:]) != "PAR1" {
		return nil
	}
	n := int(uint32(b[len(b)-8]) | uint32(b[len(b)-7])<<8 | uint32(b[len(b)-6])<<16 | uint32(b[len(b)-5])<<24)
	if n < 0 || n > len(b)-8 {
		return nil
	}
	return b[len(b)-8-n : len(b)-8]
}

// FuzzFooter feeds arbitrary footers to both footer readers: an error at worst,
// never a panic or a runaway allocation.
func FuzzFooter(f *testing.F) {
	for _, b := range fixtures(f) {
		f.Add(footer(b))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		ParseInfo(b)
		ParseFile(b)
	})
}

// FuzzDecode feeds arbitrary files through the column decoder, every column of
// every row group, as a preview does.
func FuzzDecode(f *testing.F) {
	for _, b := range fixtures(f) {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		ft := footer(b)
		if ft == nil {
			return
		}
		pf, err := ParseFile(ft)
		if err != nil {
			return
		}
		for _, g := range pf.RowGroups {
			for i, ch := range g.Chunks {
				if i >= len(pf.Leaves) || ch.Start < 0 || ch.Size < 0 || ch.Start+ch.Size > int64(len(b)) || ch.Start+ch.Size < ch.Start {
					continue // the app reads only what the blob holds
				}
				Decode(b[ch.Start:ch.Start+ch.Size], ch, pf.Leaves[i])
			}
		}
	})
}
