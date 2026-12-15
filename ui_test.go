package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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
		t.Skip("no Chrome or Edge to drive the page")
	}
	ac := openFake(t, f)
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), chromedp.ExecPath(path), chromedp.Headless, chromedp.DisableGPU,
		chromedp.NoFirstRun, chromedp.NoDefaultBrowserCheck, chromedp.UserDataDir(t.TempDir()), chromedp.WindowSize(1440, 960))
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

func (u *ui) click(sel string) {
	u.t.Helper()
	u.do(chromedp.WaitVisible(chromedp.CSS(sel)), chromedp.Click(chromedp.CSS(sel)))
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

func (u *ui) text(sel string) string {
	u.t.Helper()
	u.do(chromedp.WaitVisible(chromedp.CSS(sel)))
	s, err := chromedp.Run(u.ctx, chromedp.Text(chromedp.CSS(sel)))
	if err != nil {
		u.t.Fatal(err)
	}
	return s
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
	f.conts["c"] = []*fakeBlob{mk("data/a.bin", 3<<20, now), mk("data/b.bin", 2<<20, old),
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
	if sel := u.text("#tree .row.sel .tx"); sel != "data" {
		t.Errorf("selected in the explorer: %q", sel)
	}
}
