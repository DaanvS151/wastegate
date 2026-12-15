package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// A sign-in with no data role, whose role may read the account keys (Owner,
// Contributor): Wastegate reads with the key, as the portal and Storage
// Explorer do. And a scan goes on past containers that refuse access.

type bearerPolicy struct{}

func (bearerPolicy) Do(req *policy.Request) (*http.Response, error) {
	req.Raw().Header.Set("Authorization", "Bearer fake-token")
	return req.Next()
}

func keyFake(t *testing.T) (*fakeAccount, string, string) {
	t.Helper()
	key := base64.StdEncoding.EncodeToString([]byte("a test key, only for the fake"))
	kp, err := newSharedKeyPolicy("acct", key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{
		"one": {blob("a/1.bin", 100, now), blob("a/2.bin", 200, now)},
		"two": {blob("b/3.bin", 300, now)},
	})
	f.key, f.bearerNoData = kp, true
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL + "/acct/", key
}

func scanAccount(t *testing.T, c *blobClient) (*node, *scanner, error) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 1000, time.Now().Unix(), cancel)
	root := &node{name: "acct", kind: kindAccount}
	page, err := c.listContainers(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	var roots []*node
	for _, n := range page.Names {
		ch := &node{name: n, kind: kindContainer, parent: root, cont: n}
		root.dirs = append(root.dirs, ch)
		roots = append(roots, ch)
	}
	s.run(ctx, roots, 4)
	finalize(root)
	return root, s, context.Cause(ctx)
}

func TestKeyFallback(t *testing.T) {
	f, url, key := keyFake(t)
	var reads, switches atomic.Int64
	kf := &keyFallback{bearer: bearerPolicy{}, account: "acct",
		getKey:   func(context.Context) (string, error) { reads.Add(1); return key, nil },
		onSwitch: func() { switches.Add(1) }}
	c := newBlobClient("acct", url, "", kf, 4)
	root, s, err := scanAccount(t, c)
	if err != nil || root.total.count != 3 || root.total.size != 600 || s.errs.Load() != 0 {
		t.Fatalf("scan with the key: %v, %d blobs, %d bytes, %d errors", err, root.total.count, root.total.size, s.errs.Load())
	}
	if !kf.usingKey() || reads.Load() != 1 || switches.Load() != 1 {
		t.Errorf("key read %d times, switched %d times, in use %v", reads.Load(), switches.Load(), kf.usingKey())
	}
	// Once the key is in use, the sign-in isn't tried again on every request.
	before := f.bearerReqs.Load()
	if _, err := c.blobProps(context.Background(), "one", "a/1.bin"); err != nil {
		t.Fatal(err)
	}
	if f.bearerReqs.Load() != before {
		t.Error("a request went with the sign-in after the switch")
	}
	// Changes go with the key too, bodies resent intact.
	if _, err := c.putBlob(context.Background(), "two", "b/new.txt", []byte("written with the key"), "text/plain", map[string]string{"x-ms-blob-type": "BlockBlob"}); err != nil {
		t.Errorf("write with the key: %v", err)
	}
}

func TestKeyFallbackFirstWriteResendsBody(t *testing.T) {
	f, url, key := keyFake(t)
	kf := &keyFallback{bearer: bearerPolicy{}, account: "acct", getKey: func(context.Context) (string, error) { return key, nil }}
	c := newBlobClient("acct", url, "", kf, 4)
	// The very first request is a write: refused with the sign-in, sent again with the key, body and all.
	if _, err := c.putBlob(context.Background(), "two", "b/first.txt", []byte("first"), "text/plain", map[string]string{"x-ms-blob-type": "BlockBlob"}); err != nil {
		t.Fatal(err)
	}
	if b := blobsNamed(f, "two", true)["b/first.txt"]; b == nil || string(b.data) != "first" {
		t.Errorf("written: %+v", b)
	}
}

func TestKeyFallbackRefused(t *testing.T) {
	_, url, _ := keyFake(t)
	for _, c := range []struct {
		err  error
		says string
	}{
		{errKeyAccessOff, "turns key access off"},
		{errors.New("network down"), "couldn't be read to stand in: network down"},
	} {
		kf := &keyFallback{bearer: bearerPolicy{}, account: "acct", getKey: func(context.Context) (string, error) { return "", c.err }}
		client := newBlobClient("acct", url, "", kf, 4)
		_, _, err := scanAccount(t, client)
		if err == nil && kf.usingKey() {
			t.Fatal("scanned without a key")
		}
		if why := kf.why(); why == nil || !strings.Contains(keyRefusal(why), c.says) {
			t.Errorf("why: %v → %q", why, keyRefusal(why))
		}
	}
}

func TestListKeys(t *testing.T) {
	arm := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/listKeys"):
			http.Error(w, "unexpected", 400)
		case strings.Contains(r.URL.Path, "/denied/"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			w.Write([]byte(`{"error":{"code":"AuthorizationFailed","message":"no listKeys"}}`))
		default:
			w.Write([]byte(`{"keys":[{"keyName":"key1","value":"S2V5T25l","permissions":"FULL"},{"keyName":"key2","value":"S2V5VHdv","permissions":"FULL"}]}`))
		}
	}))
	defer arm.Close()
	defer func(b string, tr policy.Transporter) { armBase, armTransport = b, tr }(armBase, armTransport)
	armBase, armTransport = arm.URL, arm.Client()
	a := newARM(&fakeCred{})
	if k, err := a.listKeys(context.Background(), "/subscriptions/s/resourceGroups/g/providers/Microsoft.Storage/storageAccounts/ok"); err != nil || k != "S2V5T25l" {
		t.Errorf("key: %q %v", k, err)
	}
	_, err := a.listKeys(context.Background(), "/subscriptions/s/resourceGroups/denied/providers/Microsoft.Storage/storageAccounts/no")
	if statusOf(err) != 403 || !strings.Contains(keyRefusal(err), "your role can't read the keys") {
		t.Errorf("refused: %v → %q", err, keyRefusal(err))
	}
}

// The account turns key access off while Resource Manager still says it's on:
// the key is tried once, and the sign-in's refusal is what the scan reports.
func TestKeyFallbackKeyAccessOff(t *testing.T) {
	f, url, key := keyFake(t)
	f.keyOff = true
	kf := &keyFallback{bearer: bearerPolicy{}, account: "acct", getKey: func(context.Context) (string, error) { return key, nil }}
	c := newBlobClient("acct", url, "", kf, 4)
	_, s, err := scanAccount(t, c)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	refusal := s.refusal
	s.mu.Unlock()
	var re *azcore.ResponseError
	if !errors.As(refusal, &re) || re.ErrorCode != "AuthorizationPermissionMismatch" || s.refusedRoots.Load() != 2 {
		t.Errorf("refusal: %v, %d roots refused", refusal, s.refusedRoots.Load())
	}
	if kf.usingKey() || f.keyReqs.Load() != 1 || !strings.Contains(keyRefusal(kf.why()), "turns key access off") {
		t.Errorf("key in use %v, key requests %d, why %q", kf.usingKey(), f.keyReqs.Load(), keyRefusal(kf.why()))
	}
}

// A container that refuses access doesn't stop the scan: the others are
// scanned and the refusal is named. Only when nothing can be read does it fail.
func TestScanGoesOnPastRefusals(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{
		"open":   {blob("a/1.bin", 100, now), blob("a/2.bin", 200, now)},
		"secret": {blob("x.bin", 999, now)},
	})
	f.forbidden = "secret"
	ac := openFake(t, f)
	r, _ := ac.tree()
	if num(r.Meta["blobs"]) != 2 || num(r.Meta["bytes"]) != 300 || num(r.Meta["errors"]) != 1 {
		t.Errorf("scan: %v blobs, %v bytes, %v errors", r.Meta["blobs"], r.Meta["bytes"], r.Meta["errors"])
	}
	if s, _ := r.Meta["errorSamples"].([]any); len(s) != 1 || !strings.Contains(s[0].(string), "secret: no access: needs a Storage Blob Data role here") {
		t.Errorf("named refusal: %v", r.Meta["errorSamples"])
	}

	// Every container refuses: they're still shown, as Storage Explorer lists
	// them, each marked, and a note says why.
	f2 := newFake(map[string][]*fakeBlob{"one": {blob("a", 1, now)}, "two": {blob("b", 2, now)}})
	f2.forbidAll = true
	ac2 := openFake(t, f2)
	r2, folders := ac2.tree()
	if num(r2.Meta["errors"]) != 2 || folders["/acct/one"] == nil || folders["/acct/two"] == nil {
		t.Errorf("containers shown: %v errors, folders %v", r2.Meta["errors"], len(folders))
	}
	if note, _ := r2.Meta["accessNote"].(string); !strings.Contains(note, "Storage Blob Data Reader") {
		t.Errorf("why nothing could be read: %q", note)
	}
}

// An account that won't list its containers says how to go on: open a
// container by name, which a role on that container alone allows.
func TestListRefusedSaysWhatToDo(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{"mine": {blob("a.bin", 5, now)}})
	f.listRefused = true
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	ac := startApp(t)
	ac.call("POST", "/api/signin", authSpec{Method: "sas", SAS: "sv=fake", Endpoint: srv.URL + "/acct"}, nil)
	ac.call("POST", "/api/connect", connectReq{}, nil)
	var msg string
	for i := 0; i < 400 && msg == ""; i++ {
		msg, _ = ac.state()["scanErr"].(string)
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.HasPrefix(msg, "This sign-in can't list the account's containers") || !strings.Contains(msg, "Storage Blob Data Reader") {
		t.Errorf("message: %q", msg)
	}
	// Opening the container by name works.
	ac.call("POST", "/api/connect", connectReq{Container: "mine"}, nil)
	ac.waitScan()
	if r, _ := ac.tree(); num(r.Meta["blobs"]) != 1 {
		t.Errorf("the container by name: %v blobs", r.Meta["blobs"])
	}
}

// A public container opens without signing in, read-only; a folder's SAS URL
// opens at its folder.
func TestPublicContainerAndFolderSAS(t *testing.T) {
	now := time.Now()
	f := newFake(map[string][]*fakeBlob{"pub": {blob("docs/a.txt", 3, now), blob("docs/sub/b.txt", 4, now), blob("other/c.txt", 5, now)}})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	ac := startApp(t)
	if code := ac.call("POST", "/api/signin", authSpec{Method: "anon", URL: srv.URL + "/acct/pub"}, nil); code != 200 {
		t.Fatalf("signin: %d", code)
	}
	if code := ac.call("POST", "/api/connect", connectReq{}, nil); code != 200 {
		t.Fatalf("connect: %d", code)
	}
	ac.waitScan()
	r, _ := ac.tree()
	conn := ac.state()["conn"].(map[string]any)
	if num(r.Meta["blobs"]) != 3 || conn["anonymous"] != true || conn["container"] != "pub" {
		t.Errorf("public container: %v blobs, conn %v", r.Meta["blobs"], conn)
	}
	var out map[string]any
	if code := ac.call("POST", "/api/jobs", jobReq{Kind: "delete", Items: []opItem{{Cont: "pub", Path: "other/c.txt", Kind: "file", Size: 5}}}, &out); code != 403 {
		t.Errorf("a delete on a public container: %d %v", code, out)
	}
	if code := ac.call("POST", "/api/edit", editSave{Cont: "pub", Path: "docs/a.txt", ETag: "x", Text: "y"}, &out); code != 403 {
		t.Errorf("an edit on a public container: %d", code)
	}
	if len(blobsNamed(f, "pub", true)) != 3 {
		t.Error("something changed")
	}

	_, _, _, cont, prefix, err := parseSAS("https://acc1.blob.core.windows.net/c1/data/2024?sv=2024&sr=d&sdd=2&sig=abc", "", "")
	if err != nil || cont != "c1" || prefix != "data/2024/" {
		t.Errorf("folder SAS: %q %q %v", cont, prefix, err)
	}
	if code := ac.call("POST", "/api/signin", authSpec{Method: "sas", SAS: srv.URL + "/acct/pub/docs?sv=fake&sr=d&sdd=1"}, nil); code != 200 {
		t.Fatal(code)
	}
	ac.call("POST", "/api/connect", connectReq{}, nil)
	ac.waitScan()
	r, _ = ac.tree()
	conn = ac.state()["conn"].(map[string]any)
	if num(r.Meta["blobs"]) != 2 || conn["prefix"] != "docs/" {
		t.Errorf("folder SAS scan: %v blobs, prefix %v", r.Meta["blobs"], conn["prefix"])
	}
}
