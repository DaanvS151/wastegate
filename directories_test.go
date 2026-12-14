package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

const (
	homeTenant   = "11111111-1111-1111-1111-111111111111"
	guestTenant  = "22222222-2222-2222-2222-222222222222"
	lockedTenant = "33333333-3333-3333-3333-333333333333"
)

// dirCred hands out a token per directory, "tok-<tenant>", like a person's
// sign-in that reaches several. The locked directory wants a fresh sign-in
// until Authenticate is called for it, as a browser sign-in would.
type dirCred struct {
	mu       sync.Mutex
	unlocked bool
	auths    atomic.Int64 // Authenticate calls: browser windows
	quietAsk atomic.Int64 // token requests for the locked directory from a quiet context
	noCAE    atomic.Int64 // requests without continuous access evaluation
}

func (c *dirCred) GetToken(ctx context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if !o.EnableCAE {
		c.noCAE.Add(1)
	}
	t := o.TenantID
	if t == "" {
		t = homeTenant
	}
	c.mu.Lock()
	unlocked := c.unlocked
	c.mu.Unlock()
	if t == lockedTenant && !unlocked {
		if isQuiet(ctx) {
			c.quietAsk.Add(1)
		}
		return azcore.AccessToken{}, &azidentity.AuthenticationRequiredError{TokenRequestOptions: o}
	}
	return azcore.AccessToken{Token: "tok-" + t, ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func (c *dirCred) Authenticate(_ context.Context, o *policy.TokenRequestOptions) (azidentity.AuthenticationRecord, error) {
	c.auths.Add(1)
	time.Sleep(20 * time.Millisecond) // the person signing in
	if o.TenantID == lockedTenant {
		c.mu.Lock()
		c.unlocked = true
		c.mu.Unlock()
	}
	return azidentity.AuthenticationRecord{}, nil
}

// fakeAzure is Resource Manager and Fabric for three directories. It answers
// with what the token's directory holds. "shared" belongs to the guest
// directory and is also delegated to home (Azure Lighthouse).
type fakeAzure struct {
	calls sync.Map // "<tenant> <path>" -> *atomic.Int64
}

func (f *fakeAzure) count(tenant, path string) int64 {
	if v, ok := f.calls.Load(tenant + " " + path); ok {
		return v.(*atomic.Int64).Load()
	}
	return 0
}

func (f *fakeAzure) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tenant := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
	v, _ := f.calls.LoadOrStore(tenant+" "+r.URL.Path, &atomic.Int64{})
	v.(*atomic.Int64).Add(1)
	acct := func(name, owner string) map[string]any {
		hns := any(nil) // as Resource Graph writes it: null for Blob accounts, 1 from tobool() for Data Lake
		if strings.HasPrefix(name, "guest") {
			hns = 1
		}
		return map[string]any{"hns": hns, "id": "/subscriptions/sub-" + owner[:1] + "/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/" + name,
			"name": name, "location": "westeurope", "kind": "StorageV2", "sku": "Standard_LRS", "resourceGroup": "rg",
			"subscriptionId": "sub-" + owner[:1], "subscriptionName": "Sub " + owner[:1], "tenantId": owner}
	}
	switch {
	case r.URL.Path == "/tenants":
		json.NewEncoder(w).Encode(map[string]any{"value": []map[string]string{
			{"tenantId": guestTenant, "displayName": "Client Co", "defaultDomain": "client.example", "tenantCategory": "Home"},
			{"tenantId": homeTenant, "displayName": "Our Org", "defaultDomain": "ours.example", "tenantCategory": "Home"},
			{"tenantId": lockedTenant, "displayName": "Strict Ltd", "defaultDomain": "strict.example", "tenantCategory": "Home"},
			{"tenantId": "44444444-4444-4444-4444-444444444444", "displayName": "Managed by us", "tenantCategory": "ProjectedBy"},
		}})
	case r.URL.Path == "/providers/Microsoft.ResourceGraph/resources":
		var data []map[string]any
		switch tenant {
		case homeTenant:
			data = []map[string]any{acct("home1", homeTenant), acct("shared", guestTenant)}
		case guestTenant:
			data = []map[string]any{acct("guest1", guestTenant), acct("shared", guestTenant)}
		case lockedTenant:
			data = []map[string]any{acct("strict1", lockedTenant)}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	case r.URL.Path == "/whoami":
		w.Write([]byte(`{"tenant":"` + tenant + `"}`))
	case r.URL.Path == "/v1/workspaces":
		name := map[string]string{homeTenant: "Home WS", guestTenant: "Client WS", lockedTenant: "Strict WS"}[tenant]
		json.NewEncoder(w).Encode(map[string]any{"value": []map[string]string{{"id": "ws-" + tenant[:1], "displayName": name, "type": "Workspace", "capacityId": "cap-" + tenant[:1]}}})
	case r.URL.Path == "/v1/capacities":
		json.NewEncoder(w).Encode(map[string]any{"value": []map[string]string{{"id": "cap-" + tenant[:1], "displayName": "F2", "sku": "F2", "region": "West Europe"}}})
	default:
		http.Error(w, "unexpected "+r.URL.Path, 404)
	}
}

// dirApp is an app signed in to the home directory with cred and method.
func dirApp(t *testing.T, cred azcore.TokenCredential, method string) (*app, *fakeAzure) {
	t.Helper()
	fa := &fakeAzure{}
	srv := httptest.NewTLSServer(fa)
	t.Cleanup(srv.Close)
	oldARM, oldTr, oldFab := armBase, armTransport, fabricBase
	armBase, armTransport, fabricBase = srv.URL, srv.Client(), srv.URL+"/v1"
	t.Cleanup(func() { armBase, armTransport, fabricBase = oldARM, oldTr, oldFab })
	a := newApp(&config{}, 8, 100, 1000)
	cc := &cachedCred{TokenCredential: cred, toks: map[string]azcore.AccessToken{}}
	a.spec, a.cred, a.ident, a.arm = authSpec{Method: method}, cc, &identity{Tenant: homeTenant}, newARM(cc)
	return a, fa
}

// TestEveryDirectory lists accounts and workspaces in every directory, each
// with its own token, without ever asking for a sign-in in the background.
func TestEveryDirectory(t *testing.T) {
	cred := &dirCred{}
	a, fa := dirApp(t, cred, "cli")
	list, err := a.loadAccounts(false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, acc := range list {
		got[acc.Name] = acc.Tenant
	}
	want := map[string]string{"home1": homeTenant, "guest1": guestTenant, "shared": guestTenant}
	for _, acc := range list {
		if acc.HNS != (acc.Name == "guest1") {
			t.Errorf("%s: Data Lake %v", acc.Name, acc.HNS)
		}
	}
	if len(got) != len(want) {
		t.Errorf("accounts %v, want %v", got, want)
	}
	for n, tn := range want {
		if got[n] != tn {
			t.Errorf("%s in directory %q, want %q", n, got[n], tn)
		}
	}
	a.mu.RLock()
	dirs := append([]directory(nil), a.dirs...)
	a.mu.RUnlock()
	if len(dirs) != 3 || !dirs[0].Home || dirs[0].Name != "Our Org" {
		t.Fatalf("directories %+v: want 3, the signed-in one first, the managing one left out", dirs)
	}
	byName := map[string]directory{}
	for _, d := range dirs {
		byName[d.Name] = d
	}
	if d := byName["Our Org"]; d.State != "ok" || d.Accounts != 1 {
		t.Errorf("home: %+v", d)
	}
	if d := byName["Client Co"]; d.State != "ok" || d.Accounts != 2 {
		t.Errorf("guest: %+v", d)
	}
	if d := byName["Strict Ltd"]; d.State != "signin" || d.Hint != "az login --tenant strict.example" {
		t.Errorf("locked: %+v", d)
	}
	if cred.auths.Load() != 0 || cred.quietAsk.Load() == 0 {
		t.Errorf("background listing asked for a sign-in: %d Authenticate calls, %d quiet asks", cred.auths.Load(), cred.quietAsk.Load())
	}
	if cred.noCAE.Load() != 0 {
		t.Errorf("%d token requests without CAE: two token caches, so a second sign-in an hour later", cred.noCAE.Load())
	}
	// A second listing within 10 minutes asks nobody; 20 at once share one listing.
	graph := "/providers/Microsoft.ResourceGraph/resources"
	before := fa.count(guestTenant, graph)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); a.loadAccounts(false) }()
	}
	wg.Wait()
	if n := fa.count(guestTenant, graph); n != before {
		t.Errorf("cached listing sent %d more queries", n-before)
	}
	before = fa.count(guestTenant, graph)
	for range 5 {
		wg.Add(1)
		go func() { defer wg.Done(); a.loadAccounts(true) }()
	}
	wg.Wait()
	if n := fa.count(guestTenant, graph) - before; n < 1 || n > 5 {
		t.Errorf("5 refreshes sent %d queries to the guest directory", n)
	}

	// Calls about an account use its directory's token.
	var who struct{ Tenant string }
	if err := a.armFor(list[0].ID, "").call(context.Background(), http.MethodGet, armBase+"/whoami", nil, &who); err != nil {
		t.Fatal(err)
	}
	for _, acc := range list {
		if err := a.armFor(acc.ID, "").call(context.Background(), http.MethodGet, armBase+"/whoami", nil, &who); err != nil || who.Tenant != acc.Tenant {
			t.Errorf("%s: Resource Manager called with %q's token, want %q (%v)", acc.Name, who.Tenant, acc.Tenant, err)
		}
		if c := a.clientFor("cost", acc.Tenant); c.call(context.Background(), http.MethodGet, armBase+"/whoami", nil, &who) != nil || who.Tenant != acc.Tenant {
			t.Errorf("%s: Cost Management called with %q's token", acc.Name, who.Tenant)
		}
	}

	// Fabric: workspaces of the directories that could be read, each tagged.
	ws, fdirs, err := a.fabricEverywhere(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tags := map[string]string{}
	for _, w := range ws {
		tags[w.Name] = w.Tenant
	}
	if len(ws) != 2 || tags["Home WS"] != homeTenant || tags["Client WS"] != guestTenant {
		t.Errorf("workspaces %+v", ws)
	}
	if fa.count(lockedTenant, "/v1/workspaces") != 0 {
		t.Error("asked Fabric in a directory that wants a sign-in")
	}
	for _, d := range fdirs {
		if d.Name == "Client Co" && d.Workspaces != 1 {
			t.Errorf("guest workspaces: %+v", d)
		}
	}
	if cred.auths.Load() != 0 {
		t.Errorf("Fabric listing asked for a sign-in")
	}
	// The app's own Fabric call answers with the same.
	rec := httptest.NewRecorder()
	a.apiFabricWorkspaces(rec, httptest.NewRequest("GET", "/api/fabric/workspaces", nil))
	var fr struct {
		Workspaces  []fabricWorkspace
		Directories []directory
		Listing     bool
	}
	if json.Unmarshal(rec.Body.Bytes(), &fr); len(fr.Workspaces) != 2 || fr.Listing || len(fr.Directories) != 3 {
		t.Errorf("/api/fabric/workspaces: %s", rec.Body)
	}

	// Progress: the signed-in directory first, the others as they come.
	var steps [][]directory
	var counts []int
	a.listEverywhere(context.Background(), a.arm, a.spec, homeTenant, func(l []accountInfo, d []directory) {
		steps, counts = append(steps, d), append(counts, len(l))
	})
	if len(steps) != 3 || counts[0] != 2 || steps[0][0].State != "ok" || steps[0][1].State != "loading" || steps[0][2].State != "loading" {
		t.Fatalf("progress: %d steps, counts %v, first %+v", len(steps), counts, steps)
	}
	if last := steps[len(steps)-1]; last[1].State == "loading" || last[2].State == "loading" || counts[len(counts)-1] != 3 {
		t.Errorf("last progress step: %+v, %d accounts", last, counts[len(counts)-1])
	}
}

// TestDirectorySignin signs in to the directory that asked for it, from the
// picker: one window, then its accounts appear.
func TestDirectorySignin(t *testing.T) {
	cred := &dirCred{}
	a, _ := dirApp(t, cred, "browser")
	if _, err := a.loadAccounts(false); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/directories/signin", strings.NewReader(`{"tenant":"`+lockedTenant+`"}`))
	rec := httptest.NewRecorder()
	a.apiDirectorySignin(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.RLock()
		n := len(a.accounts)
		a.mu.RUnlock()
		if n == 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.accounts) != 4 || cred.auths.Load() != 1 {
		t.Fatalf("%d accounts, %d sign-in windows: want 4 and 1", len(a.accounts), cred.auths.Load())
	}
	for _, d := range a.dirs {
		if d.State != "ok" {
			t.Errorf("%s still %s", d.Name, d.State)
		}
	}
	// Not one of the sign-in's directories: refused.
	rec = httptest.NewRecorder()
	a.mu.RUnlock()
	a.apiDirectorySignin(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"tenant":"99999999-9999-9999-9999-999999999999"}`)))
	a.mu.RLock()
	if rec.Code != 400 {
		t.Errorf("unknown directory: %d", rec.Code)
	}
}

// TestOneWindowAtATime: requests that need the person wait for one sign-in,
// and a quiet one never opens a window.
func TestOneWindowAtATime(t *testing.T) {
	cred := &dirCred{}
	cc := &cachedCred{TokenCredential: cred, toks: map[string]azcore.AccessToken{}}
	// The app's own sign-in check asks without CAE; it must share the cache with the requests that ask with it.
	cc.GetToken(context.Background(), policy.TokenRequestOptions{Scopes: []string{storageScope}})
	if cred.noCAE.Load() != 0 {
		t.Error("a token asked for without CAE: a second sign-in an hour later")
	}
	o := policy.TokenRequestOptions{Scopes: []string{armScope}, TenantID: lockedTenant}
	if _, err := cc.GetToken(quietly(context.Background()), o); !needsPerson(err) || cred.auths.Load() != 0 {
		t.Fatalf("quiet request: %v, %d windows", err, cred.auths.Load())
	}
	var wg sync.WaitGroup
	var fails atomic.Int64
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := o
			if i%2 == 1 {
				o.Scopes = []string{storageScope}
			}
			if _, err := cc.GetToken(context.Background(), o); err != nil {
				fails.Add(1)
			}
		}()
	}
	wg.Wait()
	if fails.Load() != 0 || cred.auths.Load() != 1 {
		t.Errorf("%d failed, %d windows: want 0 and 1", fails.Load(), cred.auths.Load())
	}
}

// TestStorageFollowsChallenge opens an account in another directory without
// knowing it: storage's 401 names the directory, and from then on its token is used.
func TestStorageFollowsChallenge(t *testing.T) {
	f := newFake(sampleData())
	var wrong, right atomic.Int64
	var rejectAll atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rejectAll.Load() || r.Header.Get("Authorization") != "Bearer tok-"+guestTenant {
			wrong.Add(1)
			w.Header().Set("WWW-Authenticate", "Bearer authorization_uri=https://login.microsoftonline.com/"+guestTenant+"/oauth2/authorize resource_id=https://storage.azure.com")
			w.WriteHeader(401)
			io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><Error><Code>InvalidAuthenticationInfo</Code><Message>Issuer validation failed.</Message></Error>`)
			return
		}
		right.Add(1)
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	dt := http.DefaultTransport.(*http.Transport)
	old := dt.TLSClientConfig
	dt.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	defer func() { dt.TLSClientConfig = old }()
	cc := &cachedCred{TokenCredential: &dirCred{}, toks: map[string]azcore.AccessToken{}}
	c := newBlobClient("acct", srv.URL+"/acct/", "", storageAuth(cc, ""), 8)
	for range 3 {
		if _, err := c.accountInfo(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if wrong.Load() != 1 || right.Load() != 3 {
		t.Errorf("%d requests with the wrong directory's token (want 1), %d right (want 3)", wrong.Load(), right.Load())
	}
	// A 401 from the right directory comes back as it was, after one more try.
	wrong.Store(0)
	rejectAll.Store(true)
	c2 := newBlobClient("acct", srv.URL+"/acct/", "", storageAuth(cc, guestTenant), 8)
	if _, err := c2.accountInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "401") || wrong.Load() != 2 {
		t.Errorf("a genuine 401: %v after %d requests, want the 401 after 2", err, wrong.Load())
	}
}

func TestSignInChoice(t *testing.T) {
	for _, c := range []struct {
		spec authSpec
		want bool
	}{
		{authSpec{Method: "cli"}, true}, {authSpec{Method: "browser"}, true}, {authSpec{Method: "device"}, true},
		{authSpec{Method: "browser", Tenant: guestTenant}, false}, {authSpec{Method: "sp", Tenant: homeTenant}, false},
		{authSpec{Method: "mi"}, false}, {authSpec{Method: "key"}, false},
	} {
		if c.spec.everyDirectory() != c.want {
			t.Errorf("%+v: everyDirectory %v", c.spec, !c.want)
		}
	}
	if needsPerson(nil) || !needsPerson(&azidentity.AuthenticationRequiredError{}) ||
		!needsPerson(errorString("AADSTS50076: Due to a configuration change made by your administrator ... you must use multi-factor authentication")) ||
		needsPerson(errorString("AADSTS700016: application not found")) {
		t.Error("needsPerson")
	}
	resp := func(code int) error {
		return runtime.NewResponseError(&http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"errorCode":"Unauthorized"}`)), Request: httptest.NewRequest("GET", "https://api.fabric.microsoft.com/v1/workspaces", nil)})
	}
	if !fabricRefused(resp(401)) || !fabricRefused(resp(403)) || fabricRefused(resp(500)) || fabricRefused(errorString("x")) {
		t.Error("fabricRefused")
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }
