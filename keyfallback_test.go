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

	// Every container refuses: the scan fails, with the role hint.
	f2 := newFake(map[string][]*fakeBlob{"one": {blob("a", 1, now)}, "two": {blob("b", 2, now)}})
	f2.forbidAll = true
	srv := httptest.NewServer(f2)
	t.Cleanup(srv.Close)
	ac2 := startApp(t)
	ac2.call("POST", "/api/signin", authSpec{Method: "sas", SAS: "sv=fake", Endpoint: srv.URL + "/acct"}, nil)
	ac2.call("POST", "/api/connect", connectReq{}, nil)
	var msg string
	for i := 0; i < 400 && msg == ""; i++ {
		msg, _ = ac2.state()["scanErr"].(string)
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(msg, "Storage Blob Data Reader") {
		t.Errorf("nothing readable: %q", msg)
	}
}
