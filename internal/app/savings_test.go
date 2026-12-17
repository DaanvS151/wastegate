package app

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// Last access times ride in the index only where they exist.
func TestIndexKeepsAccessTimes(t *testing.T) {
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	var buf []byte
	buf = appendRecord(buf, "read.bin", &listing.Blob{Size: 5, Modified: 100, Created: 90, Accessed: 2000, Tier: 1, BlobType: listing.BlockBlob})
	plain := len(buf)
	buf = appendRecord(buf, "plain.bin", &listing.Blob{Size: 7, Modified: 100, Created: 90, Tier: 2, BlobType: listing.BlockBlob})
	if len(buf)-plain != 1+len("plain.bin")+1+2+2+3 { // name, size, modified, created, tier/type/flags

		t.Errorf("a record without an access time grew: %d bytes", len(buf)-plain)
	}
	sp, ok := ix.add(buf)
	if !ok {
		t.Fatal("not added")
	}
	var got []record
	var rb []byte
	if err := ix.each([]span{sp}, &rb, func(r *record) { got = append(got, *r) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].accessed != 2000 || got[0].size != 5 || got[0].tier != 1 || got[1].accessed != 0 || got[1].name != "plain.bin" || got[1].tier != 2 {
		t.Errorf("records: %+v", got)
	}
}

// Hot data is aged by its last use: a blob written long ago but read lately is
// in use, not a candidate for Cool.
func TestHotAgedByLastUse(t *testing.T) {
	old := time.Now().AddDate(0, 0, -400)
	read, unread, untracked := blob("c/read", 10, old), blob("c/unread", 20, old), blob("c/untracked", 40, old)
	read.accessed, unread.accessed = time.Now().AddDate(0, 0, -3), time.Now().AddDate(0, 0, -200)
	res := newCmpFake(t, map[string][]*fakeBlob{"c": {read, unread, untracked}}).scan("")
	h := res.root.total.hot
	if h[0] != 10 || h[3] != 20 || h[4] != 40 || !res.access {
		t.Errorf("hot by last use: %v, access %v", h, res.access)
	}
	if a := res.root.total.ages; a[4] != 70 {
		t.Errorf("ages stay by last change: %v", a)
	}
	if plain := newCmpFake(t, map[string][]*fakeBlob{"c": {blob("c/x", 1, old)}}).scan(""); plain.access {
		t.Error("no access times, no access flag")
	}
}

// A rule by last access: Azure's policy, and the preview counting from the last read.
func TestRuleByLastAccess(t *testing.T) {
	rules := []lcRule{{Name: "coolDown", By: "access", Cool: 90}}
	pol, _ := json.Marshal(lcPolicy(rules))
	for _, want := range []string{`"daysAfterLastAccessTimeGreaterThan":90`, `"enableAutoTierToHotFromCool":true`} {
		if !strings.Contains(string(pol), want) {
			t.Errorf("policy lacks %s: %s", want, pol)
		}
	}
	if pol, _ := json.Marshal(lcPolicy([]lcRule{{Name: "x", Cool: 90}})); strings.Contains(string(pol), "enableAutoTier") {
		t.Errorf("only rules by last access move data back: %s", pol)
	}
	old := time.Now().AddDate(0, 0, -400)
	read, unread := blob("read", 10, old), blob("unread", 20, old)
	read.accessed, unread.accessed = time.Now().AddDate(0, 0, -3), time.Now().AddDate(0, 0, -200)
	res := newCmpFake(t, map[string][]*fakeBlob{"c": {read, unread}}).scan("")
	sim, err := simulateLifecycle(res.root, res.idx, rules, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sim.ToCool.Count != 1 || sim.ToCool.Bytes != 20 {
		t.Errorf("by last access, only the unread blob moves: %+v", sim.ToCool)
	}
	sim, _ = simulateLifecycle(res.root, res.idx, []lcRule{{Name: "x", Cool: 90}}, false, time.Now())
	if sim.ToCool.Count != 2 {
		t.Errorf("by last change, both move: %+v", sim.ToCool)
	}
}

// Reads from a cooler tier: retrieval per GB and the dearer operations; Data
// Lake bills an operation per 4 MiB.
func TestReadCost(t *testing.T) {
	pt := &priceTable{Read10k: [nTiers]float64{0, 0.005, 0.01, 0.1}, Retrieval: [nTiers]float64{0, 0, 0.01, 0.03}}
	rd := &readStats{Ops: 10_000, Bytes: 100 << 30}
	if c := readCost(pt, 2, rd, false); math.Abs(c-(1+0.005)) > 1e-9 {
		t.Errorf("flat: %v", c)
	}
	if c := readCost(pt, 2, rd, true); math.Abs(c-(1+25600.0/10000*0.005)) > 1e-9 {
		t.Errorf("Data Lake, per 4 MiB: %v", c)
	}
	if c := readCost(pt, 3, rd, false); math.Abs(c-(3+0.095)) > 1e-9 {
		t.Errorf("Cold: %v", c)
	}
}
