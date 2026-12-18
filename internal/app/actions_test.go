package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// The action log and undo, end to end through the app against the fake Blob
// service: every change is written down blob by blob, and undo puts it back.

type actionsResp struct {
	Actions []actionView `json:"actions"`
}

func (ac *appClient) actions() []actionView {
	ac.t.Helper()
	var r actionsResp
	if code := ac.call("GET", "/api/actions", nil, &r); code != 200 {
		ac.t.Fatalf("actions: %d", code)
	}
	return r.Actions
}

func (ac *appClient) changesOf(id string) []change {
	ac.t.Helper()
	var r struct {
		Changes []change `json:"changes"`
	}
	if code := ac.call("GET", "/api/actions/changes?id="+id, nil, &r); code != 200 {
		ac.t.Fatalf("changes: %d", code)
	}
	return r.Changes
}

// waitJob waits for a job by ID and returns it.
func (ac *appClient) waitJob(id string) map[string]any {
	ac.t.Helper()
	for i := 0; i < 800; i++ {
		for _, j := range ac.state()["jobs"].([]any) {
			jm := j.(map[string]any)
			if jm["id"] == id && jm["status"] != "running" {
				return jm
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	ac.t.Fatal("job didn't finish")
	return nil
}

// undo undoes an action and returns the undo's job.
func (ac *appClient) undo(id string) map[string]any {
	ac.t.Helper()
	var r map[string]string
	if code := ac.call("POST", "/api/actions/undo", map[string]string{"id": id}, &r); code != 200 {
		ac.t.Fatalf("undo: %d %v", code, r)
	}
	j := ac.waitJob(r["id"])
	if j["status"] != "done" || num(j["failed"]) > 0 {
		return j // an undo that didn't finish leaves the change undoable
	}
	for i := 0; i < 200; i++ { // the original is marked undone just after
		for _, a := range ac.actions() {
			if a.ID == id && a.UndoneBy != "" {
				return j
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	ac.t.Fatal("the original wasn't marked undone")
	return j
}

func openFake(t *testing.T, f *fakeAccount) *appClient {
	t.Helper()
	t.Setenv("WASTEGATE_ACTIONS_DIR", t.TempDir())
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	ac := startApp(t)
	if code := ac.call("POST", "/api/signin", authSpec{Method: "sas", SAS: "sv=fake", Endpoint: srv.URL + "/acct"}, nil); code != 200 {
		t.Fatalf("signin: %d", code)
	}
	if code := ac.call("POST", "/api/connect", connectReq{}, nil); code != 200 {
		t.Fatalf("connect: %d", code)
	}
	ac.waitScan()
	return ac
}

func blobsNamed(f *fakeAccount, cont string, live bool) map[string]*fakeBlob {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]*fakeBlob{}
	for _, b := range f.conts[cont] {
		if b.snapshot == "" && b.deleted != live {
			out[b.name] = b
		}
	}
	return out
}

func TestActionLogDeleteAndRestore(t *testing.T) {
	now := time.Now().Add(-time.Minute) // before the scan: deletes leave what changed after it
	mk := func(n string, size int64) *fakeBlob {
		return &fakeBlob{name: n, size: size, tier: "Hot", btype: "BlockBlob", mod: now, created: now}
	}
	f := newFake(map[string][]*fakeBlob{
		"docs": {mk("a/1.txt", 10), mk("a/2.txt", 20), mk("a/sub/3.txt", 30), mk("b.txt", 40)},
		"keep": {mk("x.txt", 5)},
	})
	f.softDelete = true
	ac := openFake(t, f)

	j := ac.job(jobReq{Kind: "delete", Items: []opItem{{Cont: "docs", Path: "a", Kind: "folder", Size: 60, Count: 3}}})
	if j["status"] != "done" || len(blobsNamed(f, "docs", true)) != 1 {
		t.Fatalf("delete: %v; live %v", j, blobsNamed(f, "docs", true))
	}
	acts := ac.actions()
	if len(acts) != 1 || acts[0].Kind != "delete" || acts[0].Changes != 3 || acts[0].Status != "done" || acts[0].Who == "" || !acts[0].Undo.OK ||
		acts[0].Protect == nil || !acts[0].Protect.SoftDelete || acts[0].Account != "acct" || j["action"] != acts[0].ID {
		t.Fatalf("logged: %+v, job %v", acts, j)
	}
	if acts[0].Undo.Until == "" {
		t.Errorf("a soft-deleted restore has a deadline: %+v", acts[0].Undo)
	}
	got := map[string]int64{}
	for _, c := range ac.changesOf(acts[0].ID) {
		got[c.Name] = c.Size
	}
	if len(got) != 3 || got["a/1.txt"] != 10 || got["a/sub/3.txt"] != 30 {
		t.Errorf("changes: %v", got)
	}
	if _, folders := ac.tree(); folders["/acct/docs/a"] != nil {
		t.Errorf("the deleted folder is still in the tree")
	}

	u := ac.undo(acts[0].ID)
	if u["status"] != "done" || len(blobsNamed(f, "docs", true)) != 4 {
		t.Fatalf("undo: %v; live %v", u, blobsNamed(f, "docs", true))
	}
	if _, folders := ac.tree(); folders["/acct/docs/a"] == nil || folders["/acct/docs/a"].S != 60 {
		t.Errorf("the restored folder isn't back in the tree: %+v", folders["/acct/docs/a"])
	}
	acts = ac.actions()
	if len(acts) != 2 || acts[0].Kind != "undo" || acts[0].UndoOf != acts[1].ID || acts[0].Changes != 3 || acts[1].UndoneBy != acts[0].ID || acts[1].Undo.OK || acts[0].Undo.OK {
		t.Fatalf("after undo: %+v", acts)
	}
	var r map[string]any
	if code := ac.call("POST", "/api/actions/undo", map[string]string{"id": acts[1].ID}, &r); code != 409 {
		t.Errorf("undoing twice: %d", code)
	}

	// A container comes back from container soft delete.
	ac.job(jobReq{Kind: "delete", Items: []opItem{{Cont: "keep", Kind: "container", Size: 5, Count: 1}}})
	if f.conts["keep"] != nil {
		t.Fatal("container not deleted")
	}
	u = ac.undo(ac.actions()[0].ID)
	if u["status"] != "done" || len(blobsNamed(f, "keep", true)) != 1 {
		t.Fatalf("container restore: %v", u)
	}
	if _, folders := ac.tree(); folders["/acct/keep"] == nil || folders["/acct/keep"].S != 5 {
		t.Errorf("the restored container isn't back in the tree")
	}

	// The CSV lists every change.
	var csv []byte
	ac.call("GET", "/api/actions/changes?format=csv&id="+acts[1].ID, nil, &csv)
	if !bytes.Contains(csv, []byte("docs,a/sub/3.txt,blob,30")) || bytes.Count(csv, []byte("\n")) != 4 {
		t.Errorf("csv: %s", csv)
	}
}

func TestActionLogDataLakeRestore(t *testing.T) {
	now := time.Now().Add(-time.Minute) // before the scan: deletes leave what changed after it
	f := newFake(map[string][]*fakeBlob{"lake": {
		{name: "d/f1.parquet", size: 100, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
		{name: "d/f2.parquet", size: 200, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
	}})
	f.softDelete, f.hns = true, true
	ac := openFake(t, f)
	ac.job(jobReq{Kind: "delete", Items: []opItem{{Cont: "lake", Path: "d/f1.parquet", Kind: "file", Size: 100}}})
	act := ac.actions()[0]
	ch := ac.changesOf(act.ID)
	if len(ch) != 1 || ch[0].DeletionID == "" || !act.Protect.HNS {
		t.Fatalf("a Data Lake delete keeps its deletion ID: %+v %+v", ch, act.Protect)
	}
	if u := ac.undo(act.ID); u["status"] != "done" || len(blobsNamed(f, "lake", true)) != 2 {
		t.Fatalf("restore by deletion ID: %v", u)
	}
}

func TestActionLogTierUndo(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{"c": {
		{name: "t/1.bin", size: 10, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
		{name: "t/2.bin", size: 20, tier: "Cool", btype: "BlockBlob", mod: now, created: now},
		{name: "t/3.bin", size: 30, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
	}})
	ac := openFake(t, f)
	j := ac.job(jobReq{Kind: "tier", Tier: "Cold", Items: []opItem{{Cont: "c", Path: "t", Kind: "folder", Size: 60, Count: 3}}})
	if j["status"] != "done" {
		t.Fatal(j)
	}
	act := ac.actions()[0]
	if act.Tier != "Cold" || act.Changes != 3 || !act.Undo.OK {
		t.Fatalf("%+v", act)
	}
	for _, c := range ac.changesOf(act.ID) {
		want := map[string]string{"t/1.bin": "Hot", "t/2.bin": "Cool", "t/3.bin": "Hot"}[c.Name]
		if c.From != want || c.To != "Cold" {
			t.Errorf("%s: %s → %s, want %s → Cold", c.Name, c.From, c.To, want)
		}
	}
	f.mu.Lock()
	f.conts["c"][2].tier = "Archive" // someone moved it on since: undo leaves it
	f.mu.Unlock()
	u := ac.undo(act.ID)
	live := blobsNamed(f, "c", true)
	if u["status"] != "done" || live["t/1.bin"].tier != "Hot" || live["t/2.bin"].tier != "Cool" || live["t/3.bin"].tier != "Archive" || num(u["skipped"]) != 1 {
		t.Errorf("undo: %v; tiers %s %s %s", u, live["t/1.bin"].tier, live["t/2.bin"].tier, live["t/3.bin"].tier)
	}
}

func TestActionLogUploadUndo(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{"up": {{name: "old.txt", size: 3, data: []byte("old"), tier: "Hot", btype: "BlockBlob", mod: now, created: now}}})
	ac := openFake(t, f)
	put := func(name string, body string, replace string) {
		req, _ := http.NewRequest("POST", ac.base+"/api/upload?cont=up&batch=b1&path="+name+"&replace="+replace, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := ac.c.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("upload %s: %v %v", name, err, resp)
		}
		resp.Body.Close()
	}
	put("new.txt", "brand new", "0")
	put("old.txt", "replaced", "1")
	put("chg.txt", "will change", "0")
	ac.call("POST", "/api/upload/done", map[string]any{"batch": "b1", "cont": "up", "folder": "", "files": 3, "bytes": 28}, nil)
	var act actionView
	for i := 0; i < 200 && act.Status != "done"; i++ {
		act = ac.actions()[0]
		time.Sleep(10 * time.Millisecond)
	}
	if act.Kind != "upload" || act.Changes != 3 || !strings.HasPrefix(act.Title, "Uploaded 3 files") || !act.Undo.OK {
		t.Fatalf("%+v", act)
	}
	f.mu.Lock()
	_, chg := f.findLive("up", "chg.txt") // someone writes to it after the upload
	chg.data, chg.md5 = []byte("someone else's"), nil
	chg.etag++
	f.mu.Unlock()
	u := ac.undo(act.ID)
	live := blobsNamed(f, "up", true)
	if u["status"] != "done" || live["new.txt"] != nil || live["old.txt"] == nil || string(live["old.txt"].data) != "replaced" || live["chg.txt"] == nil ||
		num(u["skipped"]) != 2 || !strings.Contains(u["message"].(string), "changed since the upload: chg.txt") {
		t.Errorf("undo: %v; live %v", u, live)
	}
}

func TestActionLogEditUndo(t *testing.T) {
	now := time.Now()
	orig := []byte("id,name\n1,alpha\n")
	f := newFake(map[string][]*fakeBlob{"c": {{name: "e/doc.csv", size: int64(len(orig)), data: orig, tier: "Hot", btype: "BlockBlob", ctype: "text/csv", mod: now, created: now}}})
	ac := openFake(t, f)
	ac.a.mu.Lock()
	ac.a.conn.Svc = &blobServiceInfo{Source: "arm"} // no versioning, no soft delete: only an explicit snapshot keeps the text
	ac.a.mu.Unlock()
	save := func(text string, snap bool) {
		var doc struct {
			ETag string `json:"etag"`
		}
		ac.call("GET", "/api/edit?cont=c&path=e/doc.csv", nil, &doc)
		var res editResult
		if code := ac.call("POST", "/api/edit", editSave{Cont: "c", Path: "e/doc.csv", ETag: doc.ETag, Text: text, Snapshot: snap}, &res); code != 200 || res.Conflict {
			t.Fatalf("save: %d %+v", code, res)
		}
	}
	save("id,name\n1,beta\n", true)
	var act actionView
	for i := 0; i < 200 && act.Status != "done"; i++ {
		act = ac.actions()[0]
		time.Sleep(10 * time.Millisecond)
	}
	if act.Kind != "edit" || !act.Kept || !act.Undo.OK {
		t.Fatalf("%+v", act)
	}
	if u := ac.undo(act.ID); u["status"] != "done" || string(blobsNamed(f, "c", true)["e/doc.csv"].data) != string(orig) {
		t.Errorf("undo: %v; text %q", u, blobsNamed(f, "c", true)["e/doc.csv"].data)
	}
	// Without a copy kept, undo says why instead of offering.
	save("id,name\n1,gamma\n", false)
	for i := 0; i < 200; i++ {
		if act = ac.actions()[0]; act.Kind == "edit" && act.Status == "done" && act.ID != "" && !act.Kept {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if act.Undo.OK || !strings.Contains(act.Undo.Why, "No copy") {
		t.Errorf("an edit with nothing kept: %+v", act.Undo)
	}
}

func TestActionLogLifecycleRestore(t *testing.T) {
	var puts [][]byte
	deleted := 0
	cur := `{"rules":[{"enabled":true,"name":"mine","type":"Lifecycle","definition":{"actions":{},"filters":{"blobTypes":["blockBlob"]}}}]}`
	arm := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			puts = append(puts, b)
			w.Write(b)
		case http.MethodDelete:
			deleted++
		default:
			w.Write([]byte(`{"properties":{"policy":` + cur + `}}`))
		}
	}))
	defer arm.Close()
	defer func(b string, tr policy.Transporter) { armBase, armTransport = b, tr }(armBase, armTransport)
	armBase, armTransport = arm.URL, arm.Client()
	a := newARM(&fakeCred{})
	ctx := context.Background()
	if err := a.putLifecycle(ctx, "/x", json.RawMessage(cur)); err != nil || len(puts) != 1 {
		t.Fatalf("put back: %v %s", err, puts)
	}
	var body struct {
		Properties struct {
			Policy json.RawMessage `json:"policy"`
		} `json:"properties"`
	}
	if json.Unmarshal(puts[0], &body) != nil || !samePolicy(body.Properties.Policy, json.RawMessage(cur)) {
		t.Errorf("the policy put back: %s", puts[0])
	}
	if err := a.deleteLifecycle(ctx, "/x"); err != nil || deleted != 1 {
		t.Errorf("remove: %v %d", err, deleted)
	}
	if !samePolicy(json.RawMessage(`{"a":1,"b":[1,2]}`), json.RawMessage(`{ "b":[1,2], "a":1 }`)) || samePolicy(json.RawMessage(`{"a":1}`), json.RawMessage(`{"a":2}`)) {
		t.Error("samePolicy")
	}
}

func TestActionLogSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	l := newActionLog(dir)
	r := l.begin(action{Kind: "delete", Title: "Delete 2 items", Account: "acct", Protect: &protection{SoftDelete: true, Days: 7}})
	r.record(change{Cont: "c", Name: "a"})
	r.record(change{Cont: "c", Name: "b"})
	r.w.Flush() // as if Wastegate stopped here
	r.f.Close()
	l2 := newActionLog(dir)
	got := l2.list()
	if len(got) != 1 || got[0].Status != "interrupted" || got[0].Changes != 2 || !planUndo(got[0]).OK {
		t.Fatalf("after a restart: %+v", got)
	}
	if _, err := l2.changes("../log", 0); err == nil {
		t.Error("an ID reaching outside the folder was read")
	}
	if fi, err := os.Stat(filepath.Join(dir, "log.jsonl")); err != nil || fi.Size() == 0 {
		t.Error("no log file")
	}
}

func TestActionUndoPlans(t *testing.T) {
	ended := time.Now().Add(-10 * 24 * time.Hour)
	for _, c := range []struct {
		a    action
		ok   bool
		says string
	}{
		{action{Kind: "delete", Changes: 1, Ended: ended, Protect: &protection{Known: true}}, false, "gone for good"},
		{action{Kind: "delete", Changes: 1, Ended: ended, Protect: &protection{Known: true, SoftDelete: true, Days: 7}}, false, "gone now"},
		{action{Kind: "delete", Changes: 1, Ended: ended, Protect: &protection{Known: true, SoftDelete: true, Days: 14}}, true, ""},
		{action{Kind: "delete", Changes: 1, Ended: ended, Protect: &protection{Known: true, Versioning: true}}, true, ""},
		{action{Kind: "delete", Changes: 1, Ended: ended, Protect: &protection{Known: true, HNS: true, Versioning: true}}, false, "gone for good"},
		{action{Kind: "edit", Changes: 1, Protect: &protection{HNS: true}}, false, "Data Lake"},
		{action{Kind: "tier", Changes: 0}, false, "Nothing"},
		{action{Kind: "undo", Changes: 3}, false, "isn't undone"},
	} {
		p := planUndo(c.a)
		if p.OK != c.ok || !strings.Contains(p.Why, c.says) {
			t.Errorf("%s %+v: %+v", c.a.Kind, c.a.Protect, p)
		}
	}
}

// An undo that fails part-way can be run again: what the first attempt put
// back counts as done, and the change is marked undone only once all of it is.
func TestUndoRetryAfterFailure(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{"c": {
		{name: "t/1.bin", size: 10, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
		{name: "t/2.bin", size: 20, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
		{name: "t/3.bin", size: 30, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
	}})
	ac := openFake(t, f)
	if j := ac.job(jobReq{Kind: "tier", Tier: "Cold", Items: []opItem{{Cont: "c", Path: "t", Kind: "folder", Size: 60, Count: 3}}}); j["status"] != "done" {
		t.Fatal(j)
	}
	act := ac.actions()[0]
	f.mu.Lock()
	f.failTier = "t/2.bin"
	f.mu.Unlock()
	u := ac.undo(act.ID)
	live := blobsNamed(f, "c", true)
	if u["status"] != "failed" || live["t/1.bin"].tier != "Hot" || live["t/2.bin"].tier != "Cold" || live["t/3.bin"].tier != "Hot" {
		t.Fatalf("first undo: %v; tiers %s %s %s", u, live["t/1.bin"].tier, live["t/2.bin"].tier, live["t/3.bin"].tier)
	}
	var again actionView
	for _, a := range ac.actions() {
		if a.ID == act.ID {
			again = a
		}
	}
	if again.UndoneBy != "" || !again.Undo.OK {
		t.Fatalf("after a partial undo the change must stay undoable: %+v", again)
	}
	u = ac.undo(act.ID)
	live = blobsNamed(f, "c", true)
	if u["status"] != "done" || live["t/2.bin"].tier != "Hot" || num(u["skipped"]) != 2 || num(u["failed"]) != 0 {
		t.Fatalf("second undo: %v; t/2 is %s", u, live["t/2.bin"].tier)
	}
	if strings.Contains(fmt.Sprint(u["message"]), "since") { // the two put back before aren't "changed since"
		t.Errorf("the second undo calls blobs it put back itself changed: %v", u["message"])
	}
	for _, a := range ac.actions() {
		if a.ID == act.ID && a.UndoneBy == "" {
			t.Error("a complete undo marks the change undone")
		}
	}
}

// Without an action log nothing changes: a change that couldn't be recorded
// couldn't be reviewed or undone.
func TestNoChangeWithoutActionLog(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{"c": {{name: "keep.bin", size: 10, tier: "Hot", btype: "BlockBlob", mod: now, created: now},
		{name: "notes.txt", size: 3, data: []byte("old"), ctype: "text/plain", tier: "Hot", btype: "BlockBlob", mod: now, created: now}}})
	ac := openFake(t, f)
	var doc struct{ ETag string }
	ac.call("GET", "/api/edit?cont=c&path=notes.txt", nil, &doc)
	blocker := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ac.a.actions = newActionLog(filepath.Join(blocker, "actions")) // can't be a folder: a file is in the way
	j := ac.job(jobReq{Kind: "delete", Items: []opItem{{Cont: "c", Path: "keep.bin", Kind: "file", Size: 10}}})
	if j["status"] != "failed" || !strings.Contains(fmt.Sprint(j["message"]), "action log can't be written") {
		t.Errorf("delete: %v", j)
	}
	if _, b := f.findLive("c", "keep.bin"); b == nil {
		t.Error("the blob was deleted without a record")
	}
	req, _ := http.NewRequest("POST", ac.base+"/api/upload?cont=c&batch=b&path=new.txt", strings.NewReader("new"))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := ac.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, b := f.findLive("c", "new.txt"); resp.StatusCode != 500 || b != nil {
		t.Errorf("upload: %d, written %v", resp.StatusCode, b != nil)
	}
	if doc.ETag == "" {
		t.Fatal("the file to edit didn't open")
	}
	code := ac.call("POST", "/api/edit", editSave{Cont: "c", Path: "notes.txt", ETag: doc.ETag, Text: "new"}, nil)
	if _, b := f.findLive("c", "notes.txt"); code != 500 || string(b.data) != "old" {
		t.Errorf("edit: %d, the file now holds %q", code, b.data)
	}
}

// Two copies of the app sharing one log folder never give two changes one ID.
func TestActionIDsUnique(t *testing.T) {
	dir := t.TempDir()
	l1, l2 := newActionLog(dir), newActionLog(dir)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		for _, l := range []*actionLog{l1, l2} {
			r := l.begin(action{Kind: "tier", Title: "x"})
			if seen[r.id()] {
				t.Fatalf("duplicate ID %s", r.id())
			}
			seen[r.id()] = true
			r.finish(nil, jobEnd{})
		}
	}
}

// History keeps the newest actions, and older ones while they can still be
// undone, for up to a year; what it drops goes with its changes file.
func TestActionLogKeepsWhatCanBeUndone(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	day := 24 * time.Hour
	var lines []byte
	add := func(a action) {
		b, _ := json.Marshal(a)
		lines = append(append(lines, b...), '\n')
		os.WriteFile(filepath.Join(dir, a.ID+".jsonl"), []byte(`{"c":"c","n":"x"}`+"\n"), 0o600)
	}
	for i := 0; i < keepActions; i++ { // the newest: kept whatever they are
		add(action{ID: fmt.Sprintf("new-%d", i), Kind: "tier", Status: "done", Changes: 0, Started: now.Add(-time.Duration(i) * time.Minute)})
	}
	soft := &protection{Known: true, SoftDelete: true, Days: 90}
	old := now.Add(-30 * day)
	kept := []action{
		{ID: "delete-in-soft-delete", Kind: "delete", Status: "done", Changes: 3, Started: old, Ended: old, Protect: soft},
		{ID: "tier-months-ago", Kind: "tier", Status: "done", Changes: 2, Started: now.Add(-200 * day)},
	}
	dropped := []action{
		{ID: "undone", Kind: "tier", Status: "done", Changes: 2, Started: old, UndoneBy: "x"},
		{ID: "nothing-changed", Kind: "tier", Status: "failed", Started: old},
		{ID: "soft-delete-over", Kind: "delete", Status: "done", Changes: 3, Started: now.Add(-100 * day), Ended: now.Add(-100 * day), Protect: soft},
		{ID: "over-a-year", Kind: "tier", Status: "done", Changes: 2, Started: now.Add(-400 * day)},
	}
	for _, a := range append(slices.Clone(kept), dropped...) {
		add(a)
	}
	os.WriteFile(filepath.Join(dir, "log.jsonl"), lines, 0o600)
	l := newActionLog(dir)
	l.mu.Lock()
	l.compactLocked()
	l.mu.Unlock()
	have := map[string]bool{}
	for _, a := range l.list() {
		have[a.ID] = true
	}
	if len(have) != keepActions+len(kept) {
		t.Errorf("kept %d actions, want %d", len(have), keepActions+len(kept))
	}
	for _, a := range kept {
		if !have[a.ID] || !fileExists(filepath.Join(dir, a.ID+".jsonl")) {
			t.Errorf("%s: dropped, but it can still be undone", a.ID)
		}
	}
	for _, a := range dropped {
		if have[a.ID] || fileExists(filepath.Join(dir, a.ID+".jsonl")) {
			t.Errorf("%s: kept", a.ID)
		}
	}
	if l.compactAt == 0 {
		t.Error("no size set for the next compaction")
	}
}

// A delete removes what was reviewed: blobs added or changed after the scan
// stay, a Data Lake folder holding one isn't deleted whole, and a container
// holding one isn't deleted at all.
func TestDeleteLeavesWhatChangedSinceTheScan(t *testing.T) {
	for _, hns := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "data lake"}[hns], func(t *testing.T) {
			old := time.Now().Add(-48 * time.Hour)
			f := newFake(map[string][]*fakeBlob{
				"c":    {blob("logs/a.txt", 10, old), blob("logs/b.txt", 20, old), blob("logs/c.txt", 30, old)},
				"keep": {blob("x.txt", 5, old)},
			})
			f.hns, f.softDelete = hns, true
			ac := openFake(t, f)
			// After the scan: one blob changes, one arrives, and the other container gets one.
			f.mu.Lock()
			_, b := f.findLive("c", "logs/b.txt")
			b.mod = time.Now().Add(time.Minute)
			f.insert("c", blob("logs/new.txt", 40, time.Now().Add(time.Minute)))
			f.insert("keep", blob("late.txt", 7, time.Now().Add(time.Minute)))
			f.mu.Unlock()
			j := ac.job(jobReq{Kind: "delete", Items: []opItem{{Cont: "c", Path: "logs", Kind: "folder", Size: 60, Count: 3}, {Cont: "keep", Kind: "container", Size: 5, Count: 1}}})
			live := blobsNamed(f, "c", true)
			if live["logs/a.txt"] != nil || live["logs/c.txt"] != nil || live["logs/b.txt"] == nil || live["logs/new.txt"] == nil {
				t.Errorf("folder: left %v", keysOf(live))
			}
			if !strings.Contains(fmt.Sprint(j["message"]), "changed since the scan") {
				t.Errorf("message: %v", j["message"])
			}
			if len(blobsNamed(f, "keep", true)) != 2 || !strings.Contains(fmt.Sprint(j["errors"]), "scan again") {
				t.Errorf("container: %v, errors %v", keysOf(blobsNamed(f, "keep", true)), j["errors"])
			}
		})
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// The limit is on Azure's clock, not the PC's, and moves on for folders the app
// listed again after its own uploads: those it can delete.
func TestDeleteAfterScanClockAndOwnUploads(t *testing.T) {
	behind := -time.Hour // Azure's clock runs an hour behind this PC
	azureNow := func() time.Time { return time.Now().Add(behind) }
	f := newFake(map[string][]*fakeBlob{"c": {blob("logs/a.txt", 10, azureNow().Add(-48*time.Hour)), blob("mine/old.txt", 3, azureNow().Add(-48*time.Hour))}})
	f.clock, f.softDelete = behind, true
	ac := openFake(t, f)
	f.mu.Lock()
	f.insert("c", blob("logs/late.txt", 5, azureNow().Add(time.Minute))) // someone else's, after the scan
	f.mu.Unlock()
	// The app's own upload, then its folder listed again.
	req, _ := http.NewRequest("POST", ac.base+"/api/upload?cont=c&batch=b&path=mine/up.txt", strings.NewReader("mine"))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := ac.c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("upload: %v %v", err, resp)
	}
	resp.Body.Close()
	ac.call("POST", "/api/upload/done", map[string]any{"batch": "b", "cont": "c", "folder": "mine", "files": 1, "bytes": 4}, nil)
	for i := 0; ; i++ {
		ac.a.mu.RLock()
		_, ok := ac.a.res.relisted["c/mine"]
		ac.a.mu.RUnlock()
		if ok {
			break
		}
		if i == 500 {
			t.Fatal("the upload's folder wasn't listed again")
		}
		time.Sleep(10 * time.Millisecond)
	}
	j := ac.job(jobReq{Kind: "delete", Items: []opItem{{Cont: "c", Path: "logs", Kind: "folder", Size: 10, Count: 1}, {Cont: "c", Path: "mine/up.txt", Kind: "file", Size: 4}}})
	live := blobsNamed(f, "c", true)
	if live["logs/a.txt"] != nil || live["logs/late.txt"] == nil || live["mine/up.txt"] != nil {
		t.Errorf("left %v; job %v", keysOf(live), j)
	}
}

// Started read-only, the app scans and reads but changes nothing, whatever the
// sign-in allows: every change is refused before it reaches Azure.
func TestReadOnlyMode(t *testing.T) {
	t.Setenv("WASTEGATE_ACTIONS_DIR", t.TempDir())
	old := time.Now().Add(-time.Hour)
	f := newFake(map[string][]*fakeBlob{"c": {blob("a.txt", 10, old)}})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	ac := startApp(t)
	ac.a.mu.Lock()
	ac.a.readOnly = true
	ac.a.mu.Unlock()
	if code := ac.call("POST", "/api/signin", authSpec{Method: "sas", SAS: "sv=fake", Endpoint: srv.URL + "/acct"}, nil); code != 200 {
		t.Fatalf("signin: %d", code)
	}
	if code := ac.call("POST", "/api/connect", connectReq{}, nil); code != 200 {
		t.Fatalf("connect: %d", code)
	}
	ac.waitScan()
	var st struct {
		ReadOnly bool `json:"readOnly"`
		Conn     struct {
			ReadOnly bool `json:"readOnly"`
		} `json:"conn"`
	}
	if ac.call("GET", "/api/state", nil, &st); !st.ReadOnly || !st.Conn.ReadOnly {
		t.Errorf("state: %+v", st)
	}
	before := f.reqs.Load()
	for _, c := range []struct {
		path string
		body any
	}{
		{"/api/jobs", jobReq{Kind: "delete", Items: []opItem{{Cont: "c", Path: "a.txt", Kind: "file", Size: 10}}}},
		{"/api/jobs", jobReq{Kind: "tier", Tier: "Cool", Items: []opItem{{Cont: "c", Path: "a.txt", Kind: "file", Size: 10}}}},
		{"/api/edit", map[string]any{"cont": "c", "path": "a.txt", "etag": "x", "text": "changed"}},
		{"/api/upload/check", map[string]any{"cont": "c", "paths": []string{"b.txt"}}},
		{"/api/upload/done", map[string]any{"batch": "b", "cont": "c"}},
		{"/api/lifecycle/apply", map[string]any{"rules": []any{}}},
		{"/api/actions/undo", map[string]string{"id": "x"}},
	} {
		var out map[string]any
		if code := ac.call("POST", c.path, c.body, &out); code != 403 || !strings.Contains(fmt.Sprint(out["error"]), "read-only") {
			t.Errorf("%s: %d %v", c.path, code, out)
		}
	}
	req, _ := http.NewRequest("POST", ac.base+"/api/upload?cont=c&batch=b&path=b.txt", strings.NewReader("new"))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := ac.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("upload: %d", resp.StatusCode)
	}
	if n := f.reqs.Load() - before; n != 0 {
		t.Errorf("%d requests reached Azure", n)
	}
	if live := blobsNamed(f, "c", true); len(live) != 1 || live["a.txt"].tier != "Hot" {
		t.Errorf("changed: %v", keysOf(live))
	}
}

func TestReadOnlyFlag(t *testing.T) {
	for _, c := range []struct {
		env  string
		args []string
		want bool
	}{
		{"", nil, false},
		{"", []string{"--read-only"}, true},
		{"1", nil, true},
		{"true", nil, true},
		{"0", nil, false},
		{"1", []string{"--read-only=false"}, false},
	} {
		t.Setenv("WASTEGATE_READ_ONLY", c.env)
		o, _, _, err := parseArgs(c.args)
		if err != nil || o.readOnly != c.want {
			t.Errorf("env %q args %v: %v %v", c.env, c.args, o.readOnly, err)
		}
	}
}
