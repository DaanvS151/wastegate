package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestShippedBinary runs the wastegate command as a user would: a process of
// its own, against the fake Blob service through a connection string. The
// binary is built here with the release flags, or is the file
// WASTEGATE_BINARY names: the release workflow tests each platform's
// download that way, on that platform, before publishing it
// (WASTEGATE_BINARY_VERSION is then the version it must report).
//
// It checks --version and --help, a JSON and an HTML report, and the app: its
// page, its token guard, a scan, and the page in a real browser.
func TestShippedBinary(t *testing.T) {
	bin, want := os.Getenv("WASTEGATE_BINARY"), os.Getenv("WASTEGATE_BINARY_VERSION")
	if bin == "" {
		if _, err := exec.LookPath("go"); err != nil {
			t.Skip("needs the go command to build the binary")
		}
		bin, want = filepath.Join(t.TempDir(), "wastegate"+map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]), "0.0.0-test"
		build := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w -X main.version="+want, "-o", bin, ".")
		build.Dir = filepath.Join("..", "..")
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
	} else if abs, err := filepath.Abs(bin); err == nil {
		bin = abs
	}
	// Its settings, saved scans and index go to folders of the test's own, on
	// every OS. Windows can hold a file there for a moment after the app
	// quits, so the folder is removed with retries rather than by t.TempDir.
	home, err := os.MkdirTemp("", "wastegate-binary-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(home) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	env := append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "APPDATA="+filepath.Join(home, "roaming"),
		"LOCALAPPDATA="+filepath.Join(home, "local"), "XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"), "TMPDIR="+home, "TEMP="+home, "TMP="+home,
		"WASTEGATE_SCANS_DIR="+filepath.Join(home, "scans"), "WASTEGATE_ACTIONS_DIR="+filepath.Join(home, "actions"))
	command := func(args ...string) *exec.Cmd {
		c := exec.Command(bin, args...)
		c.Env, c.Dir = env, home
		return c
	}

	// Version and help.
	out, err := command("--version").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "Wastegate "+want {
		t.Fatalf("--version: %q, %v; want Wastegate %s", out, err, want)
	}
	out, err = command("-h").CombinedOutput()
	if code := exitCode(err); code != 2 || !strings.Contains(string(out), "wastegate report [options] <target>") {
		t.Errorf("-h: exit %d, %q", code, out)
	}

	// The fake checks the account key's signatures. It's set before the
	// server starts: requests come from another process, where the race
	// detector can't see that the write came first.
	data := sampleData()
	f := newFake(data)
	f.key, _ = newSharedKeyPolicy("acct", azuriteKey)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	url := srv.URL + "/acct"
	conn := "DefaultEndpointsProtocol=http;AccountName=acct;AccountKey=" + azuriteKey + ";BlobEndpoint=" + url + ";"
	wantBytes, wantBlobs, _ := expectations(data, "media", "")

	// Report mode: JSON and HTML, no window.
	jsonOut, htmlOut := filepath.Join(home, "r.json"), filepath.Join(home, "r.html")
	if out, err := command("report", "--no-open", "--conn", conn, "-o", jsonOut, "media").CombinedOutput(); err != nil {
		t.Fatalf("report: %v\n%s", err, out)
	}
	var r reportData
	if raw, err := os.ReadFile(jsonOut); err != nil || json.Unmarshal(raw, &r) != nil {
		t.Fatalf("JSON report: %v", err)
	}
	if num(r.Meta["bytes"]) != wantBytes || num(r.Meta["blobs"]) != wantBlobs {
		t.Errorf("JSON report: %v bytes, %v blobs; want %d, %d", r.Meta["bytes"], r.Meta["blobs"], wantBytes, wantBlobs)
	}
	if out, err := command("report", "--no-open", "--conn", conn, "-o", htmlOut, "media").CombinedOutput(); err != nil {
		t.Fatalf("HTML report: %v\n%s", err, out)
	}
	if page, _ := os.ReadFile(htmlOut); !strings.HasPrefix(string(page), "<!DOCTYPE html>") || len(page) < 100<<10 || !strings.Contains(string(page), `"version":"`+want+`"`) {
		t.Errorf("HTML report: %d bytes, starts %q", len(page), string(page[:min(len(page), 40)]))
	}

	// The app: it prints its address and scans the container it was given.
	app := command("--no-open", "--conn", conn, "media")
	stderr, _ := app.StderrPipe()
	if err := app.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Process.Kill(); app.Wait() })
	link := make(chan string, 1)
	go func() {
		re := regexp.MustCompile(`http://127\.0\.0\.1:\d+/\?t=[0-9a-f]+`)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if m := re.FindString(sc.Text()); m != "" {
				link <- m
				break
			}
		}
		io.Copy(io.Discard, stderr)
	}()
	var addr string
	select {
	case addr = <-link:
	case <-time.After(20 * time.Second):
		t.Fatal("the app printed no address")
	}
	base := addr[:strings.Index(addr, "/?t=")]
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	get := func(c *http.Client, path string, into any) int {
		t.Helper()
		resp, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if into != nil {
			json.NewDecoder(resp.Body).Decode(into)
		}
		return resp.StatusCode
	}
	if code := get(&http.Client{Timeout: 10 * time.Second}, "/api/about", nil); code != http.StatusUnauthorized {
		t.Errorf("without the token: %d, want 401", code)
	}
	if code := get(client, strings.TrimPrefix(addr, base), nil); code != 200 {
		t.Fatalf("the page: %d", code)
	}
	var about map[string]any
	if get(client, "/api/about", &about); about["version"] != want || about["os"] != runtime.GOOS {
		t.Errorf("about: %v %v", about["version"], about["os"])
	}
	for i := 0; ; i++ {
		var st map[string]any
		get(client, "/api/state", &st)
		if scan, _ := st["scan"].(map[string]any); st["hasTree"] == true && scan["running"] == false {
			break
		}
		if e, _ := st["scanErr"].(string); e != "" || i == 400 {
			t.Fatalf("the scan didn't finish: %q", e)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var tree reportData
	if get(client, "/api/tree", &tree); num(tree.Meta["bytes"]) != wantBytes || num(tree.Meta["blobs"]) != wantBlobs {
		t.Errorf("app scan: %v bytes, %v blobs; want %d, %d", tree.Meta["bytes"], tree.Meta["blobs"], wantBytes, wantBlobs)
	}

	// The page, in a real browser.
	path := browserPath()
	if path == "" {
		if os.Getenv("WASTEGATE_REQUIRE_BROWSER") != "" {
			t.Fatal("no Chrome or Edge found, and WASTEGATE_REQUIRE_BROWSER is set")
		}
		t.Log("no Chrome or Edge: the page wasn't opened in a browser")
		return
	}
	opts := []chromedp.ExecAllocatorOption{chromedp.ExecPath(path), chromedp.Headless, chromedp.DisableGPU, chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck, chromedp.UserDataDir(t.TempDir()), chromedp.WindowSize(1440, 960)}
	if runtime.GOOS == "linux" && os.Getenv("CI") != "" {
		opts = append(opts, chromedp.NoSandbox)
	}
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancelA()
	ctx, cancelC := chromedp.NewContext(actx)
	defer cancelC()
	ctx, cancelT := context.WithTimeout(ctx, 60*time.Second)
	defer cancelT()
	if err := chromedp.Do(ctx, chromedp.Navigate(addr), chromedp.WaitVisible(chromedp.CSS("#tabs"))); err != nil {
		t.Fatalf("the page didn't open: %v", err)
	}
	text, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body.innerText`))
	if err != nil {
		t.Fatal(err)
	}
	blobs := regexp.MustCompile(`(?:^|\s)` + regexp.QuoteMeta(commaInt(wantBlobs)) + `\s+blobs`)
	if !strings.Contains(text, "media") || !blobs.MatchString(text) {
		t.Errorf("the page doesn't show the scan of media (%s blobs):\n%s", commaInt(wantBlobs), text[:min(len(text), 600)])
	}
}

// commaInt writes n as the page does: 12,345.
func commaInt(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// exitCode is a finished command's exit code: 0 on success, -1 when it didn't run.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode()
	}
	return -1
}
