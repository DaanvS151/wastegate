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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Interface tests: a headless Chrome or Edge drives the real page against the
// fake Blob service and checks what reaches Azure, not just what the page says.
// The tier bug of 0.5.0–0.5.6 lived in the page, where no other test looked.
// Skipped when neither browser is installed; WASTEGATE_BROWSER picks one.

func browserPath() string {
	cands := []string{os.Getenv("WASTEGATE_BROWSER"),
		os.Getenv("ProgramFiles") + `\Google\Chrome\Application\chrome.exe`,
		os.Getenv("ProgramFiles(x86)") + `\Google\Chrome\Application\chrome.exe`,
		os.Getenv("LocalAppData") + `\Google\Chrome\Application\chrome.exe`,
		os.Getenv("ProgramFiles(x86)") + `\Microsoft\Edge\Application\msedge.exe`,
		os.Getenv("ProgramFiles") + `\Microsoft\Edge\Application\msedge.exe`,
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser"}
	for _, p := range cands {
		if p != "" && fileExists(p) {
			return p
		}
	}
	return ""
}

type ui struct {
	t   *testing.T
	ctx context.Context
	ac  *appClient
	mu  sync.Mutex
	js  []string // errors the page threw or logged
}

func startUI(t *testing.T, f *fakeAccount) *ui {
	t.Helper()
	path := browserPath()
	if path == "" {
		if os.Getenv("WASTEGATE_REQUIRE_BROWSER") != "" { // releases: the page must be tested, not skipped
			t.Fatal("no Chrome or Edge found, and WASTEGATE_REQUIRE_BROWSER is set")
		}
		t.Skip("no Chrome or Edge to drive the page")
	}
	ac := openFake(t, f)
	opts := []chromedp.ExecAllocatorOption{chromedp.ExecPath(path), chromedp.Headless, chromedp.DisableGPU,
		chromedp.NoFirstRun, chromedp.NoDefaultBrowserCheck, chromedp.UserDataDir(t.TempDir()), chromedp.WindowSize(1440, 960)}
	if runtime.GOOS == "linux" && os.Getenv("CI") != "" { // hosted Linux runners don't allow Chrome's sandbox
		opts = append(opts, chromedp.NoSandbox)
	}
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelC := chromedp.NewContext(actx)
	ctx, cancelT := context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(func() { cancelT(); cancelC(); cancelA() })
	u := &ui{t: t, ctx: ctx, ac: ac}
	if err := chromedp.Do(ctx); err != nil { // start the browser
		t.Fatal(err)
	}
	go func() {
		for m, err := range chromedp.Console(ctx) {
			if err != nil {
				return
			}
			if m.Type == chromedp.ConsoleError || m.Type == chromedp.ConsoleException {
				u.mu.Lock()
				u.js = append(u.js, m.Text)
				u.mu.Unlock()
			}
		}
	}()
	// A native alert or confirm stops the page until someone answers it, and
	// every later step would wait out the test's time. Dismiss it at once and
	// report it, so the test fails with what the page asked.
	go func() {
		for ev, err := range chromedp.Events(ctx, page.JavascriptDialogOpening) {
			if err != nil {
				return
			}
			u.mu.Lock()
			u.js = append(u.js, fmt.Sprintf("the page asked (%s): %s", ev.Type, ev.Message))
			u.mu.Unlock()
			chromedp.Call(ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: false})
		}
	}()
	u.do(chromedp.Navigate(ac.base+"/?t="+ac.a.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	t.Cleanup(func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if len(u.js) > 0 {
			t.Errorf("the page reported errors: %q", u.js)
		}
	})
	return u
}

func (u *ui) do(steps ...chromedp.Action[chromedp.Void]) {
	u.t.Helper()
	if err := chromedp.Do(u.ctx, steps...); err != nil {
		u.t.Fatal(err)
	}
}

// click waits for an element and clicks it. A page that re-renders between
// the two (data arriving, say) replaces the node: then it finds it again.
func (u *ui) click(sel string) {
	u.t.Helper()
	for i := 0; ; i++ {
		err := chromedp.Do(u.ctx, chromedp.WaitVisible(chromedp.CSS(sel)), chromedp.Click(chromedp.CSS(sel)))
		if err == nil {
			return
		}
		if i < 5 && strings.Contains(err.Error(), "Could not find node") {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		u.t.Fatal(err)
	}
}

// press clicks an element directly, for buttons a toast may sit over.
func (u *ui) press(sel string) {
	u.t.Helper()
	u.do(chromedp.WaitVisible(chromedp.CSS(sel)))
	u.eval(fmt.Sprintf(`document.querySelector(%q).click(); true`, sel))
}

// until waits for a script to say true, for up to ten seconds.
func (u *ui) until(js string) {
	u.t.Helper()
	for i := 0; i < 400; i++ {
		if ok, _ := u.eval(js).(bool); ok {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	u.t.Fatalf("timed out waiting for %s", js)
}

// closeTop closes the dialog in front with its close button, found at the
// moment of the click: a dialog the page redraws (the preview after an edit)
// gets a new button, and one found before would never become visible. It
// waits until the dialog is gone.
func (u *ui) closeTop() {
	u.t.Helper()
	count := `document.querySelectorAll("#layer > .backdrop").length`
	before, _ := u.eval(count).(float64)
	for i := 0; ; i++ {
		clicked := u.eval(`(() => { const b = document.querySelector("` + topDialog + ` [data-x]"); if (!b || !b.getClientRects().length) return false; b.click(); return true; })()`)
		if clicked == true {
			break
		}
		if i == 400 {
			u.t.Fatal("no dialog to close")
		}
		time.Sleep(25 * time.Millisecond)
	}
	for i := 0; ; i++ {
		if n, _ := u.eval(count).(float64); n < before {
			return
		}
		if i == 400 {
			u.t.Fatal("the dialog didn't close")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// clickText clicks the visible button whose text contains text, inside the
// element of class within.
func (u *ui) clickText(within, text string) {
	u.t.Helper()
	x := chromedp.Search(fmt.Sprintf(`//*[contains(concat(" ", @class, " "), " %s ")]//button[contains(normalize-space(.), %q)]`, within, text))
	u.do(chromedp.WaitVisible(x), chromedp.Click(x))
}

// choose sets a select's value as a person would, firing change.
func (u *ui) choose(sel, value string) {
	u.t.Helper()
	u.do(chromedp.WaitVisible(chromedp.CSS(sel)))
	u.eval(fmt.Sprintf(`(() => { const s = document.querySelector(%q); s.value = %q; s.dispatchEvent(new Event("change", { bubbles: true })); return true; })()`, sel, value))
}

func (u *ui) eval(js string) any {
	u.t.Helper()
	v, err := chromedp.Run(u.ctx, chromedp.Evaluate[any](js))
	if err != nil {
		u.t.Fatal(err)
	}
	return v
}

// text waits for an element and reads its text, finding it at the moment of
// reading: a node the page has just redrawn would read as empty.
func (u *ui) text(sel string) string {
	u.t.Helper()
	u.do(chromedp.WaitVisible(chromedp.CSS(sel)))
	js := fmt.Sprintf(`(() => { const e = document.querySelector(%q); return e && e.getClientRects().length ? e.innerText : null })()`, sel)
	for i := 0; ; i++ {
		if s, ok := u.eval(js).(string); ok {
			return s
		}
		if i == 400 {
			u.t.Fatalf("%s isn't shown", sel)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// lastJob waits for the newest job to finish and returns it.
func (u *ui) lastJob(kind string, after int) map[string]any {
	u.t.Helper()
	for i := 0; i < 800; i++ {
		jobs := u.ac.state()["jobs"].([]any)
		if len(jobs) > after {
			j := jobs[0].(map[string]any)
			if j["kind"] == kind && j["status"] != "running" {
				return j
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	u.t.Fatalf("no finished %s job", kind)
	return nil
}

func (u *ui) jobCount() int { return len(u.ac.state()["jobs"].([]any)) }

func tierData(now time.Time) map[string][]*fakeBlob {
	now = now.Add(-time.Minute) // recent, but before the scan: deletes leave what changed after it
	old := now.AddDate(0, 0, -200)
	mk := func(n, tier string, mod time.Time) *fakeBlob {
		return &fakeBlob{name: n, size: 4 << 20, tier: tier, btype: "BlockBlob", mod: mod, created: mod}
	}
	return map[string][]*fakeBlob{"c": {
		mk("old/a.bin", "Hot", old), mk("old/b.bin", "Hot", old), mk("old/c.bin", "Hot", old),
		mk("old/new1.bin", "Hot", now), mk("old/new2.bin", "Hot", now),
		mk("old/cool1.bin", "Cool", old), mk("old/cool2.bin", "Cool", old),
		mk("old/arch.bin", "Archive", old),
		mk("fresh/x.bin", "Hot", now),
	}}
}

func tiersOf(f *fakeAccount) map[string]string {
	out := map[string]string{}
	for n, b := range blobsNamed(f, "c", true) {
		out[n] = b.tier
	}
	return out
}

// The Cool-down card's "Change tier" moves only what the card counted: Hot
// blobs unchanged for the chosen time. Nothing else in the folder moves.
func TestUICoolDownChangeTier(t *testing.T) {
	f := newFake(tierData(time.Now()))
	u := startUI(t, f)
	u.click(`[data-tab="insights"]`)
	u.choose("#coolTh", "2") // 90+ days
	u.choose("#coolTo", "3") // Cold
	if lead := u.text("#card-cool .lead"); !strings.HasPrefix(lead, "12.0 MiB") {
		t.Errorf("the card counts the three old Hot blobs: %q", lead)
	}
	n := u.jobCount()
	u.click(`#card-cool [data-cpt="0"]`)
	if body := u.text(".dialog"); !strings.Contains(body, "12.0 MiB") {
		t.Errorf("the dialog states what the card counted: %q", body)
	}
	u.clickText("dialog", "Move to Cold")
	j := u.lastJob("tier", n)
	got := tiersOf(f)
	want := map[string]string{"old/a.bin": "Cold", "old/b.bin": "Cold", "old/c.bin": "Cold", "old/new1.bin": "Hot", "old/new2.bin": "Hot",
		"old/cool1.bin": "Cool", "old/cool2.bin": "Cool", "old/arch.bin": "Archive", "fresh/x.bin": "Hot"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s", k, got[k], v)
		}
	}
	if num(j["done"])-num(j["skipped"]) != 3 || num(j["skipped"]) != 5 {
		t.Errorf("job: %v", j)
	}
}

// The general dialog keeps cooler blobs where they are and leaves Archive alone
// unless asked; undo in History puts every blob back.
func TestUITierDialogAndUndo(t *testing.T) {
	f := newFake(tierData(time.Now()))
	u := startUI(t, f)
	u.click(`[data-tab="insights"]`)
	u.click(`#card-cool [data-cp="0"] .tx`) // opens the folder in the explorer
	u.click(`[data-act="tier"]`)
	u.do(chromedp.WaitVisible(chromedp.CSS(".dialog #dKeep")))
	keep := u.eval(`document.querySelector(".dialog #dKeep").checked`)
	reh := u.eval(`!!document.querySelector(".dialog #dReh") && document.querySelector(".dialog #dReh").checked`)
	if keep != true || reh != false {
		t.Errorf("defaults: keep cooler %v, rehydrate %v", keep, reh)
	}
	u.click(`.dialog input[name="tier"][value="Cool"]`)
	n := u.jobCount()
	u.clickText("dialog", "Change tier")
	u.lastJob("tier", n)
	got := tiersOf(f)
	for k, v := range map[string]string{"old/a.bin": "Cool", "old/new1.bin": "Cool", "old/cool1.bin": "Cool", "old/arch.bin": "Archive"} {
		if got[k] != v {
			t.Errorf("after the change, %s: %s, want %s", k, got[k], v)
		}
	}

	u.click(`[data-tab="activity"]`)
	u.click(`#hist [data-undo]`)
	n = u.jobCount()
	u.clickText("dialog", "Undo")
	u.lastJob("undo", n)
	got = tiersOf(f)
	for k, v := range map[string]string{"old/a.bin": "Hot", "old/new1.bin": "Hot", "old/cool1.bin": "Cool", "old/arch.bin": "Archive"} {
		if got[k] != v {
			t.Errorf("after undo, %s: %s, want %s", k, got[k], v)
		}
	}
	u.do(chromedp.WaitVisible(chromedp.CSS(`#hist .hrow.undone`)))
}

// Deleting a folder asks for its name, deletes every blob in it, and History
// brings it all back from soft delete.
func TestUIDeleteAndRestore(t *testing.T) {
	f := newFake(tierData(time.Now()))
	f.softDelete = true
	u := startUI(t, f)
	u.click(`[data-tab="insights"]`)
	u.click(`#card-cool [data-cp="0"] .tx`)
	u.click(`[data-act="delete"]`)
	u.do(chromedp.WaitVisible(chromedp.CSS(".dialog #dConfirm")))
	if u.eval(`document.querySelector("#dGo").disabled`) != true {
		t.Error("Delete is enabled before the name is typed")
	}
	if !strings.Contains(u.text(".dialog"), "Undo it from Activity") {
		t.Error("the dialog doesn't say it can be undone")
	}
	n := u.jobCount()
	u.do(chromedp.SendKeys(chromedp.CSS(".dialog #dConfirm"), "old"), chromedp.Click(chromedp.CSS("#dGo")))
	u.lastJob("delete", n)
	if live := blobsNamed(f, "c", true); len(live) != 1 {
		t.Fatalf("after delete: %d blobs left, want 1", len(live))
	}
	u.click(`[data-tab="activity"]`)
	u.click(`#hist .hrow .hmain`) // details first
	if body := u.text(".dialog"); !strings.Contains(body, "c/old/a.bin") || !strings.Contains(body, "soft delete 7 days") {
		t.Errorf("details: %q", body)
	}
	n = u.jobCount()
	u.clickText("dialog", "Undo…")
	u.clickText("dialog", "Undo")
	u.lastJob("undo", n)
	if live := blobsNamed(f, "c", true); len(live) != 9 {
		t.Errorf("after restore: %d blobs, want 9", len(live))
	}
}

// About shows the version, the licence and every library Wastegate is built with.
func TestUIAbout(t *testing.T) {
	f := newFake(tierData(time.Now()))
	u := startUI(t, f)
	u.click("#whoBtn")
	u.clickText("menu", "About Wastegate")
	body := u.text(".dialog")
	for _, want := range []string{"Wastegate " + version, appAuthor, "MIT", "Third-party software (12)"} {
		if !strings.Contains(body, want) {
			t.Errorf("About lacks %q: %q", want, body)
		}
	}
}

// What changed, as the card shows it: a scan, the account changed, a second
// scan, and every figure and list on the card checked, down to a folder link.
func TestUIWhatChanged(t *testing.T) {
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	old := time.Now().AddDate(0, -1, 0)
	mk := func(n string, size int64, mod time.Time) *fakeBlob {
		return &fakeBlob{name: n, size: size, tier: "Hot", btype: "BlockBlob", mod: mod, created: mod}
	}
	f := newFake(map[string][]*fakeBlob{"c": {mk("data/a.bin", 1<<20, old), mk("data/b.bin", 2<<20, old), mk("logs/old.log", 512<<10, old)}})
	u := startUI(t, f)
	for i := 0; i < 400; i++ { // the first scan is saved in the background
		var tr struct {
			Meta map[string]any `json:"meta"`
		}
		u.ac.call("GET", "/api/tree", nil, &tr)
		if s, _ := tr.Meta["saved"].(string); s != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	now := time.Now()
	f.mu.Lock()
	cooled := mk("data/b.bin", 2<<20, old) // only its tier changes
	cooled.tier = "Cool"
	f.conts["c"] = []*fakeBlob{mk("data/a.bin", 3<<20, now), cooled,
		mk("new/day=1/x.parquet", 4<<20, now), mk("new/day=2/y.parquet", 4<<20, now)}
	f.mu.Unlock()
	time.Sleep(1100 * time.Millisecond) // a second scan starts at a later second
	if code := u.ac.call("POST", "/api/connect", connectReq{}, nil); code != 200 {
		t.Fatalf("rescan: %d", code)
	}
	u.ac.waitScan()
	u.do(chromedp.Navigate(u.ac.base+"/?t="+u.ac.a.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	u.click(`[data-tab="insights"]`)
	u.do(chromedp.WaitVisible(chromedp.CSS("#card-changes .cfacts")))
	card := u.text("#card-changes")
	for _, want := range []string{"+9.50 MiB and +1 blobs", "Added\n2\n8.00 MiB", "Deleted\n1\n512 KiB", "Modified\n1\n+2.00 MiB net",
		"Changed tier\n1\n2.00 MiB", "Hot → Cool 2.00 MiB (1 blob)",
		"new/day=1", "new/day=2", "+4.00 MiB", "data", "+2.00 MiB", "logs", "−512 KiB"} {
		if !strings.Contains(card, want) {
			t.Errorf("the card lacks %q:\n%s", want, card)
		}
	}
	grew := u.eval(`[...document.querySelectorAll('#card-changes [data-cf^="g"] .tx')].map(e => e.textContent).sort().join(" | ")`)
	if grew != "c/data | c/new/day=1 | c/new/day=2" {
		t.Errorf("grew most: %v", grew)
	}
	if shrank := u.eval(`[...document.querySelectorAll('#card-changes [data-cf^="s"] .tx')].map(e => e.textContent).join(" | ")`); shrank != "c/logs" {
		t.Errorf("shrank most: %v", shrank)
	}
	u.click(`#card-changes details.sec > summary`)
	blobs := u.text("#card-changes details.sec")
	for _, want := range []string{"c/new/day=1/x.parquet", "c/logs/old.log", "c/data/a.bin", "1.00 MiB → 3.00 MiB"} {
		if !strings.Contains(blobs, want) {
			t.Errorf("largest blobs lack %q:\n%s", want, blobs)
		}
	}
	// A folder in the list opens it in the explorer.
	u.eval(`[...document.querySelectorAll('#card-changes [data-cf^="g"]')].find(e => e.textContent.includes("c/data")).click()`)
	u.do(chromedp.WaitVisible(chromedp.CSS(`#tabs [data-tab="explorer"].on`)))
	u.until(`document.querySelector("#tree .row.sel .tx")?.textContent === "data"`)
	if sel := u.text("#tree .row.sel .tx"); sel != "data" {
		t.Errorf("selected in the explorer: %q", sel)
	}
}

// topDialog is the dialog in front: dialogs open on top of each other.
// (Toasts live in the same layer, so it's the last backdrop, not the last child.)
const topDialog = "#layer > :nth-last-child(1 of .backdrop) .dialog"

// openPreview finds a file through search and opens its preview, as a
// double-click in the Files list does.
func (u *ui) openPreview(name string) {
	u.t.Helper()
	u.eval(fmt.Sprintf(`(() => { const q = document.querySelector("#gq"); q.value = %q; q.dispatchEvent(new Event("input", { bubbles: true })); return true; })()`, name))
	row := fmt.Sprintf(`//div[@id="frows"]//div[contains(@class,"row")][.//*[contains(text(), %q)]]`, name)
	u.do(chromedp.WaitVisible(chromedp.Search(row)))
	// The first click redraws the list, so the second goes to the row as redrawn.
	u.eval(fmt.Sprintf(`(() => { const find = () => [...document.querySelectorAll("#frows .row")].find(e => e.textContent.includes(%q)); find().click(); find().click(); return true; })()`, name))
	u.do(chromedp.WaitVisible(chromedp.CSS("#pvEdit")))
}

// The editor: a text file saved with a snapshot kept first and undone from
// History; invalid JSON can't be saved; a CSV cell edit changes that value and
// nothing else in the file.
func TestUIEditor(t *testing.T) {
	now := time.Now().AddDate(0, 0, -3)
	mk := func(n, ctype, text string) *fakeBlob {
		return &fakeBlob{name: n, size: int64(len(text)), data: []byte(text), tier: "Hot", btype: "BlockBlob", ctype: ctype, mod: now, created: now}
	}
	f := newFake(map[string][]*fakeBlob{"c": {
		mk("notes/readme.txt", "text/plain", "line one\nline two\n"),
		mk("cfg/app.json", "application/json", "{\"a\": 1}\n"),
		mk("data/table.csv", "text/csv", "id,name\n1,alpha\n2,beta\n"),
	}})
	u := startUI(t, f)
	// No versioning or soft delete: the dialog offers to keep a snapshot first.
	for i := 0; i < 200; i++ {
		u.ac.a.mu.RLock()
		ready := u.ac.a.conn.Svc != nil
		u.ac.a.mu.RUnlock()
		if ready {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	u.ac.a.mu.Lock()
	u.ac.a.conn.Svc = &blobServiceInfo{Source: "arm"}
	u.ac.a.mu.Unlock()
	u.do(chromedp.Navigate(u.ac.base+"/?t="+u.ac.a.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	text := func(name string) string { return string(blobsNamed(f, "c", true)[name].data) }

	// A text file.
	u.openPreview("readme.txt")
	u.click("#pvEdit")
	u.do(chromedp.WaitVisible(chromedp.CSS("#edText")))
	u.eval(`(() => { const t = document.querySelector("#edText"); t.value = "line one\nline TWO\n"; t.dispatchEvent(new Event("input", { bubbles: true })); return true; })()`)
	u.click("#edSave:not([disabled])")
	u.do(chromedp.WaitVisible(chromedp.CSS(topDialog + " #dSnap")))
	if body := u.text(topDialog); !strings.Contains(body, "line TWO") || !strings.Contains(body, "Keep a snapshot") {
		t.Errorf("review: %q", body)
	}
	if u.eval(`document.querySelector("#dSnap").checked`) != true {
		t.Error("keeping a snapshot isn't the default")
	}
	n := u.jobCount()
	u.click(topDialog + " footer .primary")
	u.lastJob("edit", n)
	u.until(`!document.querySelector("#edText")`) // the page has the answer and shows the file again
	if got := text("notes/readme.txt"); got != "line one\nline TWO\n" || blobsNamed(f, "c", true)["notes/readme.txt"].snapshots != 1 {
		t.Fatalf("saved: %q, snapshots %d", got, blobsNamed(f, "c", true)["notes/readme.txt"].snapshots)
	}
	u.closeTop() // the preview
	u.click(`[data-tab="activity"]`)
	u.click(`#hist [data-undo]`)
	n = u.jobCount()
	u.clickText("dialog", "Undo")
	u.lastJob("undo", n)
	if got := text("notes/readme.txt"); got != "line one\nline two\n" {
		t.Errorf("after undo: %q", got)
	}

	// JSON that doesn't parse can't be saved.
	u.click(`[data-tab="files"]`)
	u.openPreview("app.json")
	u.click("#pvEdit")
	u.do(chromedp.WaitVisible(chromedp.CSS("#edText")))
	u.eval(`(() => { const t = document.querySelector("#edText"); t.value = "{\"a\": 1,}\n"; t.dispatchEvent(new Event("input", { bubbles: true })); return true; })()`)
	if msg := u.text("#edErr"); !strings.Contains(msg, "Not valid JSON") || u.eval(`document.querySelector("#edSave").disabled`) != true {
		t.Errorf("invalid JSON: %q", msg)
	}
	u.eval(`document.querySelector("#edText").value = "{\"a\": 1}\n"; document.querySelector("#edText").dispatchEvent(new Event("input", { bubbles: true })); true`)
	u.click("#edCancel")
	u.closeTop() // the preview

	// A CSV cell: only that value changes.
	u.openPreview("table.csv")
	u.click("#pvEdit")
	u.do(chromedp.WaitVisible(chromedp.CSS(`.ec[data-r="2"][data-c="1"]`)))
	// A double-click on the cell; each click redraws the grid, so find it again.
	u.eval(`(() => { for (let i = 0; i < 2; i++) document.querySelector('.ec[data-r="2"][data-c="1"]').dispatchEvent(new MouseEvent("mousedown", { bubbles: true })); return true; })()`)
	u.do(chromedp.WaitVisible(chromedp.CSS("#edInput")))
	u.eval(`(() => { const i = document.querySelector("#edInput"); i.value = "gamma"; i.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); return true; })()`)
	if c := u.text("#edCount"); c != "1 cell changed" {
		t.Errorf("count: %q", c)
	}
	u.click("#edSave:not([disabled])")
	u.do(chromedp.WaitVisible(chromedp.CSS(topDialog + " #dSnap")))
	n = u.jobCount()
	u.click(topDialog + " footer .primary")
	u.lastJob("edit", n)
	if got := text("data/table.csv"); got != "id,name\n1,alpha\n2,gamma\n" {
		t.Errorf("csv after save: %q", got)
	}
}

// fakePolicyARM stands in for Resource Manager's management-policy endpoint.
type fakePolicyARM struct {
	mu      sync.Mutex
	policy  json.RawMessage // nil: the account has none
	puts    []json.RawMessage
	deletes int
}

func (p *fakePolicyARM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !strings.HasSuffix(r.URL.Path, "/managementPolicies/default") {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"NotFound","message":"not in this fake"}}`))
		return
	}
	switch r.Method {
	case http.MethodGet:
		if p.policy == nil {
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"code":"ManagementPolicyNotFound","message":"none"}}`))
			return
		}
		fmt.Fprintf(w, `{"properties":{"policy":%s}}`, p.policy)
	case http.MethodPut:
		var body struct {
			Properties struct {
				Policy json.RawMessage `json:"policy"`
			} `json:"properties"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		p.policy = body.Properties.Policy
		p.puts = append(p.puts, p.policy)
		fmt.Fprintf(w, `{"properties":{"policy":%s}}`, p.policy)
	case http.MethodDelete:
		p.policy = nil
		p.deletes++
	}
}

func (p *fakePolicyARM) rules() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var pol struct {
		Rules []map[string]any `json:"rules"`
	}
	json.Unmarshal(p.policy, &pol)
	return pol.Rules
}

// The lifecycle builder writes exactly the rule built; a rule that deletes
// current blobs needs the account's name typed; History puts the policy back
// step by step, down to none.
func TestUILifecycleBuilder(t *testing.T) {
	old := time.Now().AddDate(0, 0, -200)
	f := newFake(map[string][]*fakeBlob{
		"logs":    {blob("app/x.log", 4<<20, old), blob("app/y.log", 1<<20, time.Now())},
		"backups": {blob("db/2024.bak", 8<<20, old)},
	})
	arm := &fakePolicyARM{}
	armSrv := httptest.NewTLSServer(arm)
	t.Cleanup(armSrv.Close)
	defer func(b string, tr policy.Transporter) { armBase, armTransport = b, tr }(armBase, armTransport)
	armBase, armTransport = armSrv.URL, armSrv.Client()
	u := startUI(t, f)
	// As if signed in with Entra ID to an account Resource Manager knows.
	a := u.ac.a
	a.mu.Lock()
	a.cred, a.arm = &fakeCred{}, newARM(&fakeCred{})
	a.conn.Info = &accountInfo{ID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.Storage/storageAccounts/acct", Name: "acct"}
	a.conn.Svc = &blobServiceInfo{Source: "arm"}
	a.mu.Unlock()
	u.do(chromedp.Navigate(u.ac.base+"/?t="+a.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	u.click(`[data-tab="insights"]`)
	u.do(chromedp.WaitVisible(chromedp.Search(`//*[@id="card-lifecycle"]//p[contains(., "No lifecycle rules")]`)))

	build := func(name, prefix, action string, days int) {
		u.click(`#card-lifecycle [data-lc=""]`)
		u.do(chromedp.WaitVisible(chromedp.CSS(`[data-name="0"]`)))
		u.eval(fmt.Sprintf(`(() => {
			const set = (sel, v) => { const e = document.querySelector(sel); e.value = v; e.dispatchEvent(new Event("input", { bubbles: true })); };
			set('[data-name="0"]', %q); set('[data-pre="0"]', %q);
			const on = document.querySelector('[data-on="0:%s"]'); on.checked = true; on.dispatchEvent(new Event("change", { bubbles: true }));
			set('[data-d="0:%s"]', "%d"); return true; })()`, name, prefix, action, action, days))
		u.eval(`document.querySelector("#lcApply").click(); true`) // the last apply's toast can sit over the button
	}

	// A rule that only cools data: applied as built.
	build("coolLogs", "logs/", "cool", 90)
	u.do(chromedp.WaitVisible(chromedp.Search(`//*[contains(@class,"dialog")]//button[contains(., "Apply rules")]`)))
	if u.eval(`!!document.querySelector("#dConfirm")`) == true {
		t.Error("a rule that deletes nothing asked for the name")
	}
	u.clickText("dialog", "Apply rules")
	for i := 0; i < 200 && len(arm.rules()) == 0; i++ {
		time.Sleep(25 * time.Millisecond)
	}
	rules := arm.rules()
	if len(rules) != 1 {
		t.Fatalf("policy: %v", rules)
	}
	got, _ := json.Marshal(rules[0])
	for _, want := range []string{`"name":"coolLogs"`, `"prefixMatch":["logs/"]`, `"blobTypes":["blockBlob"]`, `"tierToCool":{"daysAfterModificationGreaterThan":90}`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("rule lacks %s: %s", want, got)
		}
	}
	u.eval(`document.querySelector("` + topDialog + ` [data-x]").click(); true`)

	// A rule that deletes current blobs: the account's name must be typed.
	build("expireBackups", "backups/", "delete", 365)
	u.do(chromedp.WaitVisible(chromedp.CSS(topDialog + " #dConfirm")))
	u.do(chromedp.SendKeys(chromedp.CSS(topDialog+" #dConfirm"), "wrong"))
	u.clickText("dialog", "Apply rules")
	time.Sleep(300 * time.Millisecond)
	if n := len(arm.rules()); n != 1 {
		t.Fatalf("applied with the wrong name: %d rules", n)
	}
	u.eval(`document.querySelector("#lcApply").click(); true`)
	u.do(chromedp.WaitVisible(chromedp.CSS(topDialog + " #dConfirm")))
	u.do(chromedp.SendKeys(chromedp.CSS(topDialog+" #dConfirm"), "acct"))
	u.clickText("dialog", "Apply rules")
	for i := 0; i < 200 && len(arm.rules()) < 2; i++ {
		time.Sleep(25 * time.Millisecond)
	}
	if rules = arm.rules(); len(rules) != 2 || rules[0]["name"] != "coolLogs" || rules[1]["name"] != "expireBackups" {
		t.Fatalf("both rules, the first kept: %v", rules)
	}
	u.eval(`document.querySelector("` + topDialog + ` [data-x]").click(); true`)

	// Undo, newest first: the policy goes back to one rule, then to none.
	u.click(`[data-tab="activity"]`)
	for i, want := range []int{1, 0} {
		// History updates when the apply's job has ended: wait until the newest
		// rule's action is the one on top, or the undo would be of the other.
		u.until(fmt.Sprintf(`(() => { const b = document.querySelector("#hist .hrow:not(.undone) [data-undo]"); return !!b && b.closest(".hrow").textContent.includes(%q); })()`,
			[]string{"expireBackups", "coolLogs"}[i]))
		u.press(`#hist .hrow:not(.undone) [data-undo]`)
		n := u.jobCount()
		u.clickText("dialog", "Undo")
		u.lastJob("undo", n)
		if got := len(arm.rules()); got != want {
			t.Errorf("after undo: %d rules, want %d", got, want)
		}
		// The list marks the action undone a moment after its undo ends.
		for j := 0; j < 200; j++ {
			if n, _ := u.eval(`document.querySelectorAll("#hist .hrow.undone").length`).(float64); int(n) >= i+1 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if arm.deletes != 1 {
		t.Errorf("the account had no policy before: undo should remove it, %d deletes", arm.deletes)
	}
}

// Started read-only, the page says so and offers no way to change anything.
func TestUIReadOnly(t *testing.T) {
	f := newFake(tierData(time.Now()))
	u := startUI(t, f)
	u.ac.a.mu.Lock()
	u.ac.a.readOnly = true
	u.ac.a.mu.Unlock()
	if code := u.ac.call("POST", "/api/connect", connectReq{}, nil); code != 200 {
		t.Fatalf("connect: %d", code)
	}
	u.ac.waitScan()
	u.do(chromedp.Navigate(u.ac.base+"/?t="+u.ac.a.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	if ro := u.text("header.top .ro"); ro != "Read-only" {
		t.Errorf("badge: %q", ro)
	}
	u.click(`[data-tab="insights"]`)
	u.click(`#card-cool [data-cp="0"] .tx`)
	u.do(chromedp.WaitVisible(chromedp.CSS(`[data-act="download"]`)))
	if n := u.eval(`String(document.querySelectorAll('[data-act="delete"], [data-act="tier"], [data-act="upload"], [data-cpt], #sbTier').length)`); n != "0" {
		t.Errorf("%s ways to change something are offered", n)
	}
	u.click(`[data-tab="activity"]`)
	if n := u.eval(`String(document.querySelectorAll('[data-undo]').length)`); n != "0" {
		t.Errorf("%s undo buttons", n)
	}
}

// The page runs under a strict policy: only its own scripts, by nonce. Nothing
// it does breaks it, in the app or in a saved report opened from disk.
func TestUIContentPolicy(t *testing.T) {
	f := newFake(tierData(time.Now()))
	u := startUI(t, f)
	// Recorded by a script the browser adds itself, which no policy blocks.
	if _, err := chromedp.Call(u.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `window.__csp = []; document.addEventListener("securitypolicyviolation", e => window.__csp.push(e.violatedDirective + " " + e.blockedURI))`,
	}); err != nil {
		t.Fatal(err)
	}
	violations := func(where string) {
		t.Helper()
		if v := u.eval(`JSON.stringify(window.__csp)`); v != "[]" {
			t.Errorf("%s: policy violations %v", where, v)
		}
	}
	u.do(chromedp.Navigate(u.ac.base+"/?t="+u.ac.a.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	for _, tab := range []string{"files", "types", "insights", "activity", "explorer"} {
		u.click(`[data-tab="` + tab + `"]`)
	}
	violations("app")

	var report []byte
	if code := u.ac.call("GET", "/api/report", nil, &report); code != 200 || !bytes.Contains(report, []byte(`http-equiv="Content-Security-Policy"`)) {
		t.Fatalf("report: %d", code)
	}
	p := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(p, report, 0o600); err != nil {
		t.Fatal(err)
	}
	fileURL := filepath.ToSlash(p) // C:/… on Windows, /tmp/… elsewhere
	if !strings.HasPrefix(fileURL, "/") {
		fileURL = "/" + fileURL
	}
	u.do(chromedp.Navigate("file://"+fileURL), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	u.click(`[data-tab="insights"]`)
	violations("report")
}
