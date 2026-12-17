package app

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestDeltaLogReader reads a real Delta table (written by delta-rs: appends,
// a partition overwrite, a checkpoint, commits after it, OPTIMIZE, and an
// orphan file) through the fake service, and checks the replayed state.
func TestDeltaLogReader(t *testing.T) {
	var want struct {
		Version, Checkpoint, CurrentFiles, CurrentBytes, Rows, ListedFiles, UnusedBytes int64
		Unused, PartitionColumns, Schema, Ops                                           []string
		Orphan                                                                          string
		Generated                                                                       int64
	}
	b, err := os.ReadFile("testdata/delta/sales.expect.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	gen := time.Unix(want.Generated, 0)
	var blobs []*fakeBlob
	filepath.WalkDir("testdata/delta/sales", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := os.ReadFile(p)
		rel, _ := filepath.Rel("testdata/delta", p)
		blobs = append(blobs, &fakeBlob{name: filepath.ToSlash(rel), size: int64(len(data)), data: data, tier: "Hot", btype: "BlockBlob", mod: gen, created: gen})
		return nil
	})
	// Iceberg metadata beside the log, as Fabric writes it: neither data nor VACUUM's.
	for _, n := range []string{"sales/metadata/v1.metadata.json", "sales/metadata/version-hint.text", "sales/metadata/snap-1-a.avro"} {
		blobs = append(blobs, &fakeBlob{name: n, size: 100, tier: "Hot", btype: "BlockBlob", mod: gen, created: gen})
	}
	f := newFake(map[string][]*fakeBlob{"lake": blobs})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 1000, gen.Unix(), cancel)
	s.idx = ix
	root := &node{name: "lake", kind: kindContainer, cont: "lake"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	table, _ := find(root, "lake", "sales")
	if table == nil {
		t.Fatal("no sales folder")
	}
	// A month later every unused file is past the 7-day retention.
	rep, err := readDeltaLog(context.Background(), c, table, ix, gen.Add(30*24*time.Hour), 25, false)
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, got, exp any) {
		if !reflect.DeepEqual(got, exp) {
			t.Errorf("%s: %v, want %v", what, got, exp)
		}
	}
	check("version", rep.Version, want.Version)
	check("checkpoint", rep.Checkpoint, want.Checkpoint)
	check("checkpoint kind", rep.CheckpointKind, "classic")
	check("current", rep.Current, deltaFiles{want.CurrentFiles, want.CurrentBytes})
	check("rows", rep.Rows, want.Rows)
	check("rows known", rep.RowsKnown, want.CurrentFiles)
	check("listed", rep.Listed.Files, want.ListedFiles)
	check("vacuum now", rep.VacuumNow, deltaFiles{int64(len(want.Unused)), want.UnusedBytes})
	check("vacuum later", rep.VacuumLater.Files, int64(0))
	check("removed by the log", rep.Removed.Files, int64(len(want.Unused)-1))
	check("untracked", rep.Untracked.Files, int64(1))
	check("missing", rep.Missing, int64(0))
	check("iceberg", rep.Iceberg, deltaFiles{3, 300})
	check("partition columns", rep.PartitionCols, want.PartitionColumns)
	var names []string
	for _, f := range rep.Schema {
		names = append(names, f.Name)
	}
	check("schema", names, want.Schema)
	var ops []string
	for _, h := range rep.History {
		ops = append(ops, h.Op)
	}
	check("history", ops, want.Ops)
	if rep.LastOptimize == 0 || rep.MinReader == 0 || rep.MinWriter == 0 || rep.RetentionHours != 168 {
		t.Errorf("optimize %d, protocol %d/%d, retention %v", rep.LastOptimize, rep.MinReader, rep.MinWriter, rep.RetentionHours)
	}
	if rep.CommitsRead != int(want.Version)+1 || rep.Reads < 3 {
		t.Errorf("read %d commits in %d requests", rep.CommitsRead, rep.Reads)
	}
	// An hour after the writes, nothing is past retention yet.
	rep, err = readDeltaLog(context.Background(), c, table, ix, gen.Add(time.Hour), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	check("commits read without history", rep.CommitsRead, int(want.Version-want.Checkpoint))
	check("vacuum now, an hour on", rep.VacuumNow.Files, int64(0))
	check("vacuum later, an hour on", rep.VacuumLater.Files, int64(len(want.Unused)))
	// A current file gone from storage is reported missing.
	var gone string
	for _, b := range blobs {
		if strings.HasPrefix(b.name, "sales/region=apac/") {
			gone = b.name
		}
	}
	f.mu.Lock()
	acct := f.conts["lake"]
	for i, b := range acct {
		if b.name == gone {
			f.conts["lake"] = append(acct[:i:i], acct[i+1:]...)
			break
		}
	}
	f.mu.Unlock()
	ix2, _ := newBlobIndex()
	defer ix2.close()
	s2 := newScanner(c, "", 1000, gen.Unix(), cancel)
	s2.idx = ix2
	root2 := &node{name: "lake", kind: kindContainer, cont: "lake"}
	s2.run(ctx, []*node{root2}, 4)
	finalize(root2)
	t2, _ := find(root2, "lake", "sales")
	rep, err = readDeltaLog(context.Background(), c, t2, ix2, gen.Add(time.Hour), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	check("missing", rep.Missing, int64(1))
	check("missing example", rep.MissingEx, []string{strings.TrimPrefix(gone, "sales/")})
}

func TestZ85DeletionVectorPath(t *testing.T) {
	// The example in the Delta protocol.
	d := &deltaDV{StorageType: "u", PathOrInlineDv: "ab^-aqEH.-t@S}K{vb[*k^"}
	p, ok := d.file()
	if !ok || p != "ab/deletion_vector_d2c639aa-8816-431a-aaf6-d3fe2512ff61.bin" {
		t.Errorf("%q %v", p, ok)
	}
	for in, want := range map[string]float64{"interval 7 days": 168, "interval 1 weeks": 168, "interval 36 hours": 36, "": 168, "interval 30 minutes": 0.5} {
		if got := retentionHours(in, 168); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}
