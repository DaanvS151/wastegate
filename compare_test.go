package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

// What changed, case by case: two scans of the fake service, the account
// changed between them, and every figure the card shows checked.

type cmpFake struct {
	t   *testing.T
	f   *fakeAccount
	c   *blobClient
	now time.Time
}

func newCmpFake(t *testing.T, data map[string][]*fakeBlob) *cmpFake {
	f := newFake(data)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &cmpFake{t: t, f: f, c: newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4), now: time.Now().Add(-48 * time.Hour)}
}

func blob(name string, size int64, mod time.Time) *fakeBlob {
	return &fakeBlob{name: name, size: size, tier: "Hot", btype: "BlockBlob", mod: mod, created: mod}
}

// scan lists the whole account, as a scan of it does.
func (x *cmpFake) scan(include string) *result {
	x.t.Helper()
	ix, err := newBlobIndex()
	if err != nil {
		x.t.Fatal(err)
	}
	x.t.Cleanup(func() { ix.close() })
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	x.now = x.now.Add(time.Hour)
	s := newScanner(x.c, include, 1000, x.now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "acct", kind: kindAccount}
	page, err := x.c.listContainers(ctx, "")
	if err != nil {
		x.t.Fatal(err)
	}
	var roots []*node
	for _, n := range page.Names {
		ch := &node{name: n, kind: kindContainer, parent: root, cont: n}
		root.dirs = append(root.dirs, ch)
		roots = append(roots, ch)
	}
	s.run(ctx, roots, 4)
	finalize(root)
	return &result{root: root, account: "acct", scope: "acct", started: x.now, idx: ix, topFiles: 1000, include: include, access: s.accessSeen.Load()}
}

// set replaces the account's content.
func (x *cmpFake) set(data map[string][]*fakeBlob) {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	for _, b := range data {
		sort.SliceStable(b, func(i, j int) bool { return b[i].name < b[j].name })
	}
	x.f.conts = data
}

func deltaNames(list []folderDelta) []string {
	out := []string{}
	for _, d := range list {
		out = append(out, fmt.Sprintf("%s/%s %+d", d.Cont, d.Path, d.New-d.Old))
	}
	return out
}

func TestCompareContainersFoldersAndRenames(t *testing.T) {
	old := time.Now().AddDate(0, -1, 0)
	x := newCmpFake(t, map[string][]*fakeBlob{
		"c1": {blob("d/e/1", 10, old), blob("d/e/2", 20, old), blob("d/f/3", 30, old), blob("k", 1, old), blob("old/x", 100, old), blob("old/y", 200, old)},
		"c2": {blob("x", 5, old)},
	})
	prev := x.scan("")
	later := time.Now()
	x.set(map[string][]*fakeBlob{
		"c1": {blob("k", 1, old), blob("new/x", 100, old), blob("new/y", 200, old)}, // d/ deleted, old/ renamed to new/
		"c3": {blob("y", 7, later), blob("z", 8, later)},                            // c2 deleted, c3 new
	})
	c := compareScans(prev, x.scan(""))
	if !c.Complete || c.Incomplete != "" {
		t.Fatalf("%+v", c)
	}
	// Added: new/x, new/y, c3/y, c3/z. Deleted: d's three, old's two, c2/x.
	if c.Added != (countBytes{4, 315}) || c.Deleted != (countBytes{6, 365}) || c.Modified != (countBytes{0, 0}) {
		t.Errorf("added %+v deleted %+v modified %+v", c.Added, c.Deleted, c.Modified)
	}
	if c.OldBlobs != 7 || c.NewBlobs != 5 || c.OldBytes != 366 || c.NewBytes != 316 {
		t.Errorf("totals %d/%d → %d/%d", c.OldBlobs, c.OldBytes, c.NewBlobs, c.NewBytes)
	}
	grew, shrank := strings.Join(deltaNames(c.Growing), ", "), strings.Join(deltaNames(c.Shrinking), ", ")
	if grew != "c1/new +300, c3/ +15" {
		t.Errorf("grew most: %s", grew)
	}
	// A gone folder or container is named once, at its top.
	if shrank != "c1/old -300, c1/d -60, c2/ -5" {
		t.Errorf("shrank most: %s", shrank)
	}
}

func TestCompareModifiedAndTopLists(t *testing.T) {
	old := time.Now().AddDate(0, -1, 0)
	before := []*fakeBlob{blob("same/size.csv", 50, old), blob("same/grows.csv", 10, old), blob("same/shrinks.csv", 90, old), blob("same/still.csv", 7, old)}
	x := newCmpFake(t, map[string][]*fakeBlob{"c": before})
	prev := x.scan("")
	now := time.Now()
	after := []*fakeBlob{blob("same/size.csv", 50, now), blob("same/grows.csv", 40, now), blob("same/shrinks.csv", 30, now), blob("same/still.csv", 7, old)}
	data := map[string][]*fakeBlob{"c": after}
	for i := 1; i <= 40; i++ { // 40 new blobs, in a folder in each of 20 new containers: 20 places that grew
		k := fmt.Sprintf("k%02d", i%20)
		data[k] = append(data[k], blob(fmt.Sprintf("x/f%02d.bin", i), int64(i*1000), now))
	}
	x.set(data)
	c := compareScans(prev, x.scan(""))
	// A blob rewritten at the same size counts as modified: its date moved.
	if c.Modified != (countBytes{3, 120}) || c.ModDelta != -30 {
		t.Errorf("modified %+v, net %+d", c.Modified, c.ModDelta)
	}
	if len(c.TopAdded) != 25 || c.TopAdded[0].Size != 40000 || c.TopAdded[24].Size != 16000 {
		t.Errorf("largest added: %d, from %d to %d", len(c.TopAdded), c.TopAdded[0].Size, c.TopAdded[len(c.TopAdded)-1].Size)
	}
	// Largest modified by how much they changed, either way.
	if len(c.TopMod) != 3 || c.TopMod[0].Path != "same/shrinks.csv" || c.TopMod[1].Path != "same/grows.csv" || c.TopMod[0].Old != 90 || c.TopMod[0].Size != 30 {
		t.Errorf("largest modified: %+v", c.TopMod)
	}
	if len(c.Growing) != 15 || c.Growing[0].New-c.Growing[0].Old < c.Growing[14].New-c.Growing[14].Old {
		t.Errorf("grew most, 15 largest first: %v", deltaNames(c.Growing))
	}
}

// A folder whose growth is spread over its sub-folders is named instead of
// them; one that grew in one or two places names those places. Never both.
func TestCompareWhereChangeHappened(t *testing.T) {
	old := time.Now().AddDate(0, -1, 0)
	x := newCmpFake(t, map[string][]*fakeBlob{"c": {blob("keep", 1, old)}})
	prev := x.scan("")
	now := time.Now()
	var after []*fakeBlob
	after = append(after, blob("keep", 1, old))
	for i := 0; i < 5; i++ { // spread: five day folders of 22 each
		after = append(after, blob(fmt.Sprintf("spread/day=%d/part.parquet", i), 22, now))
	}
	after = append(after, blob("focus/big/part.parquet", 900, now), blob("focus/small/part.parquet", 100, now))
	after = append(after, blob("deep/a/b/c/part.parquet", 50, now))
	x.set(map[string][]*fakeBlob{"c": after})
	c := compareScans(prev, x.scan(""))
	got := deltaNames(c.Growing)
	want := []string{"c/focus/big +900", "c/spread +110", "c/focus/small +100", "c/deep/a/b/c +50"}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("grew most:\n got %v\nwant %v", got, want)
	}
	// Whatever is listed, no entry holds another, so the list never counts twice.
	for _, a := range c.Growing {
		for _, b := range c.Growing {
			if a != b && a.Cont == b.Cont && (a.Path == "" || strings.HasPrefix(b.Path, a.Path+"/")) {
				t.Errorf("%s/%s is listed inside %s/%s", b.Cont, b.Path, a.Cont, a.Path)
			}
		}
	}
}

// A tier change isn't a modification (the modified date stays), but it is a
// change: counted, by from → to.
func TestCompareTierMoves(t *testing.T) {
	old := time.Now().AddDate(0, -1, 0)
	x := newCmpFake(t, map[string][]*fakeBlob{"c": {blob("a", 100, old), blob("b", 200, old), blob("c", 300, old), blob("d", 5, old)}})
	prev := x.scan("")
	moved := []*fakeBlob{blob("a", 100, old), blob("b", 200, old), blob("c", 300, old), blob("d", 5, old)}
	moved[0].tier, moved[1].tier, moved[2].tier = "Cool", "Cool", "Archive"
	x.set(map[string][]*fakeBlob{"c": moved})
	c := compareScans(prev, x.scan(""))
	if c.Modified.Count != 0 || c.TierMoved != (countBytes{3, 600}) {
		t.Fatalf("modified %+v, tier moved %+v", c.Modified, c.TierMoved)
	}
	if len(c.TierMoves) != 2 || c.TierMoves[0] != (tierMove{"Hot", "Cool", 2, 300}) || c.TierMoves[1] != (tierMove{"Hot", "Archive", 1, 300}) {
		t.Errorf("moves: %+v", c.TierMoves)
	}
	if len(c.Growing)+len(c.Shrinking) != 0 {
		t.Errorf("a tier change moved no bytes between folders: %v %v", deltaNames(c.Growing), deltaNames(c.Shrinking))
	}
}

func TestCompareNothingIncompleteAndHidden(t *testing.T) {
	old := time.Now().AddDate(0, -1, 0)
	data := map[string][]*fakeBlob{"c": {blob("a/1", 10, old), blob("a/2", 20, old),
		{name: "a/gone", size: 99, tier: "Hot", btype: "BlockBlob", mod: old, created: old, deleted: true}}}
	x := newCmpFake(t, data)
	prev := x.scan("")
	same := compareScans(prev, x.scan(""))
	if !same.Complete || same.Added.Count+same.Deleted.Count+same.Modified.Count != 0 || same.Growing == nil || same.Shrinking == nil || len(same.Growing)+len(same.Shrinking) != 0 {
		t.Errorf("nothing changed: %+v", same)
	}
	// Hidden data is compared only when both scans measured it.
	measured := x.scan("versions,snapshots,deleted")
	if h := compareScans(prev, measured); h.OldHidden != -1 || h.NewHidden != -1 || h.Added.Count+h.Deleted.Count != 0 {
		t.Errorf("one scan measured hidden data: old %d new %d, %+v", h.OldHidden, h.NewHidden, h)
	}
	if h := compareScans(measured, x.scan("versions,snapshots,deleted")); h.OldHidden != 99 || h.NewHidden != 99 {
		t.Errorf("both measured: old %d new %d", h.OldHidden, h.NewHidden)
	}
	// A scan that stopped, or missed folders, isn't compared: what it missed would look deleted.
	cur := x.scan("")
	cur.partial = true
	if c := compareScans(prev, cur); c.Incomplete == "" || c.Complete || c.Deleted.Count != 0 {
		t.Errorf("stopped scan compared: %+v", c)
	}
	cur.partial, cur.errs = false, 1
	if c := compareScans(prev, cur); c.Incomplete == "" || c.Complete {
		t.Errorf("scan with failed folders compared: %+v", c)
	}
}
