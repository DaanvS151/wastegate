package app

// Directories. A Microsoft Entra ID token is for one directory (tenant) at a
// time, and people often belong to several: their own, and their clients' as
// guests. After a sign-in Wastegate asks Azure which directories the identity
// belongs to and lists storage accounts and Fabric workspaces in each, with a
// token from that directory. Every later call about an account or a workspace,
// to Resource Manager, Monitor, Cost Management, Fabric or the data itself,
// uses a token from its directory.
//
// Listing never opens a sign-in window: a directory that wants the person
// (its own multifactor rule, say) is reported, with a way to sign in to it.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

// directory is one Microsoft Entra ID directory of the signed-in identity.
type directory struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Domain     string `json:"domain,omitempty"`
	Home       bool   `json:"home,omitempty"`  // the one the sign-in landed in
	State      string `json:"state"`           // ok, signin (it wants the person), signing, error
	Error      string `json:"error,omitempty"` // what went wrong, in a line
	Hint       string `json:"hint,omitempty"`  // a command to run, when Wastegate can't sign in itself
	Accounts   int    `json:"accounts"`
	Workspaces int    `json:"workspaces"`
}

// everyDirectory says whether a sign-in reaches every directory of its
// identity: a person's sign-in without a tenant ID. A tenant ID means that
// directory alone; service principals and managed identities live in one.
func (s authSpec) everyDirectory() bool {
	if s.Tenant != "" {
		return false
	}
	switch s.Method {
	case "cli", "powershell", "azd", "browser", "device", "default":
		return true
	}
	return false
}

// listTenants returns the directories the identity belongs to: its own and the
// ones it's a guest in. Directories that only manage one of those (Azure
// Lighthouse) are left out: what they reach shows up through the others.
func (a *armClient) listTenants(ctx context.Context) ([]directory, error) {
	var out []directory
	u := armBase + "/tenants?api-version=2022-12-01"
	for u != "" {
		var r struct {
			Value []struct {
				ID       string `json:"tenantId"`
				Name     string `json:"displayName"`
				Domain   string `json:"defaultDomain"`
				Category string `json:"tenantCategory"`
			} `json:"value"`
			Next string `json:"nextLink"`
		}
		if err := a.call(ctx, http.MethodGet, u, nil, &r); err != nil {
			return nil, err
		}
		for _, t := range r.Value {
			if t.ID == "" || (t.Category != "" && t.Category != "Home") {
				continue
			}
			d := directory{ID: t.ID, Name: t.Name, Domain: t.Domain}
			if d.Name == "" {
				d.Name = t.Domain
			}
			if d.Name == "" {
				d.Name = t.ID
			}
			out = append(out, d)
		}
		var err error
		if u, err = nextARM(r.Next); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ---------- tokens per directory ----------

type quietKey struct{}

// quietly marks token requests that must not ask the person to sign in.
func quietly(ctx context.Context) context.Context { return context.WithValue(ctx, quietKey{}, true) }

func isQuiet(ctx context.Context) bool { q, _ := ctx.Value(quietKey{}).(bool); return q }

// personRe matches token errors that a sign-in fixes: multifactor and
// re-authentication demands, consent, and the tools' own "sign in again".
var personRe = regexp.MustCompile(`AADSTS(50076|50079|50072|50074|50078|50158|50173|50132|50133|16000|65001)\b|interaction_required|az login|Connect-AzAccount|azd auth login`)

// needsPerson says whether a token request failed because the person has to sign in.
func needsPerson(err error) bool {
	if err == nil {
		return false
	}
	var e *azidentity.AuthenticationRequiredError
	return errors.As(err, &e) || personRe.MatchString(err.Error())
}

// inTenant asks for tokens from one directory. A storage challenge can name
// that directory when it wasn't known.
type inTenant struct {
	azcore.TokenCredential
	mu     sync.Mutex
	tenant string
}

func (c *inTenant) GetToken(ctx context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if o.TenantID == "" {
		c.mu.Lock()
		o.TenantID = c.tenant
		c.mu.Unlock()
	}
	return c.TokenCredential.GetToken(ctx, o)
}

// use switches to directory t, saying whether that's a change.
func (c *inTenant) use(t string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := !strings.EqualFold(c.tenant, t)
	c.tenant = t
	return changed
}

// challengeRe finds the directory a 401 names: storage writes
// authorization_uri=https://login.microsoftonline.com/<tenant>/oauth2/authorize.
var challengeRe = regexp.MustCompile(`authorization_uri="?https://[^/\s"]+/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)

// storageAuth signs storage requests with a token from the account's
// directory ("" for the signed-in one). When that isn't known, such as for an
// account opened by name, storage's 401 names the directory, and the request
// goes again with a token from there; later ones use it from the start.
func storageAuth(cred azcore.TokenCredential, tenant string) policy.Policy {
	tc := &inTenant{TokenCredential: cred, tenant: tenant}
	return runtime.NewBearerTokenPolicy(tc, []string{storageScope}, &policy.BearerTokenOptions{
		AuthorizationHandler: policy.AuthorizationHandler{
			OnChallenge: func(_ *policy.Request, res *http.Response, authorize func(policy.TokenRequestOptions) error) error {
				o := policy.TokenRequestOptions{Scopes: []string{storageScope}}
				if m := challengeRe.FindStringSubmatch(res.Header.Get("WWW-Authenticate")); m != nil && tc.use(m[1]) {
					o.TenantID = m[1]
				}
				// The same directory: sent once more and the 401 comes back as it is.
				return authorize(o)
			},
		},
	})
}

// foreign returns tenant, or "" when it's the signed-in directory: requests
// there ask for tokens as they always have.
func (a *app) foreign(tenant string) string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.ident != nil && strings.EqualFold(tenant, a.ident.Tenant) {
		return ""
	}
	return tenant
}

// clientFor returns a client for one Azure API in a directory: kind is "arm",
// "cost" (Resource Manager without retries) or "fabric"; tenant "" is the
// signed-in directory. Nil when not signed in with Entra ID.
func (a *app) clientFor(kind, tenant string) *armClient {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cred == nil {
		return nil
	}
	if a.ident != nil && strings.EqualFold(tenant, a.ident.Tenant) {
		tenant = ""
	}
	if kind == "arm" && tenant == "" && a.arm != nil {
		return a.arm
	}
	if a.clientsCred != a.cred {
		a.clients, a.clientsCred = map[string]*armClient{}, a.cred
	}
	key := kind + "|" + strings.ToLower(tenant)
	if c := a.clients[key]; c != nil {
		return c
	}
	cred := a.cred
	if tenant != "" {
		cred = &inTenant{TokenCredential: a.cred, tenant: tenant}
	}
	var c *armClient
	switch kind {
	case "cost":
		c = newCostClient(cred)
	case "fabric":
		c = newAPIClient(cred, fabricScope)
	default:
		c = newARM(cred)
	}
	a.clients[key] = c
	return c
}

// armFor returns Resource Manager for an account, in the account's directory;
// nil without a management sign-in. tenant is the account's, when known.
func (a *app) armFor(id, tenant string) *armClient {
	a.mu.RLock()
	arm := a.arm
	a.mu.RUnlock()
	if arm == nil {
		return nil
	}
	if tenant == "" {
		tenant = a.tenantOf(id)
	}
	return a.clientFor("arm", tenant)
}

// tenantOf finds an account's directory in the account list.
func (a *app) tenantOf(id string) string {
	if id == "" {
		return ""
	}
	find := func(list []accountInfo) string {
		for _, acc := range list {
			if strings.EqualFold(acc.ID, id) {
				return acc.Tenant
			}
		}
		return ""
	}
	a.mu.RLock()
	list := a.accounts
	a.mu.RUnlock()
	if list == nil {
		list, _ = a.loadAccounts(false)
	}
	return find(list)
}

// directories returns the sign-in's directories, listing accounts first if
// that hasn't happened; nil when the sign-in reaches one.
func (a *app) directories() []directory {
	a.mu.RLock()
	arm, listed, dirs := a.arm, !a.listingNow && (a.accounts != nil || a.dirs != nil), append([]directory(nil), a.dirs...)
	a.mu.RUnlock()
	if arm != nil && !listed {
		a.loadAccounts(false) // waits for a listing in progress
		a.mu.RLock()
		dirs = append([]directory(nil), a.dirs...)
		a.mu.RUnlock()
	}
	return dirs
}

// listEverywhere lists storage accounts in every directory the sign-in
// reaches, a few directories at a time. dirs is nil when that's one directory.
// Only the signed-in directory failing, with nothing found elsewhere, is an
// error. progress, when set, gets what's listed so far after each directory:
// directories still being listed say "loading". It's called one report at a
// time, in order, so a later report never lands before an earlier one.
func (a *app) listEverywhere(ctx context.Context, arm *armClient, spec authSpec, home string, progress func([]accountInfo, []directory)) ([]accountInfo, []directory, error) {
	var dirs []directory
	if spec.everyDirectory() {
		if d, err := arm.listTenants(ctx); err == nil && len(d) > 1 {
			dirs = d
		}
	}
	if dirs == nil {
		list, err := arm.listAccounts(ctx)
		return list, nil, err
	}
	for i := range dirs {
		dirs[i].Home = strings.EqualFold(dirs[i].ID, home)
	}
	sort.SliceStable(dirs, func(i, j int) bool {
		if dirs[i].Home != dirs[j].Home {
			return dirs[i].Home
		}
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})
	var mu sync.Mutex
	found := make([][]accountInfo, len(dirs))
	errs := make([]error, len(dirs))
	done := make([]bool, len(dirs))
	list1 := func(i int) {
		c := arm
		if !dirs[i].Home {
			c = a.clientFor("arm", dirs[i].ID)
		}
		var l []accountInfo
		err := errors.New("signed out")
		if c != nil {
			l, err = c.listAccounts(quietly(ctx))
		}
		mu.Lock()
		found[i], errs[i], done[i] = l, err, true
		mu.Unlock()
	}
	// merge combines what's listed; call it holding mu.
	merge := func() ([]accountInfo, []directory, error) {
		out := append([]directory(nil), dirs...)
		var list []accountInfo
		at := map[string]int{}
		var homeErr error
		for i := range out {
			d := &out[i]
			switch {
			case !done[i]:
				d.State = "loading"
				continue
			case errs[i] != nil:
				d.State, d.Error, d.Hint = directoryProblem(spec, *d, errs[i])
				if d.Home {
					homeErr = errs[i]
				}
				continue
			}
			d.State = "ok"
			for _, acc := range found[i] {
				acc.Tenant = d.ID
				k := strings.ToLower(acc.ID)
				if j, ok := at[k]; ok {
					// Also reached through another directory (delegated): keep the one it belongs to.
					if strings.EqualFold(acc.owner, d.ID) {
						list[j] = acc
					}
					continue
				}
				at[k] = len(list)
				list = append(list, acc)
			}
		}
		for _, acc := range list {
			for i := range out {
				if strings.EqualFold(out[i].ID, acc.Tenant) {
					out[i].Accounts++
				}
			}
		}
		sort.SliceStable(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
		if homeErr != nil && len(list) == 0 {
			return nil, out, homeErr
		}
		return list, out, nil
	}
	var tellMu sync.Mutex
	tell := func() {
		if progress == nil {
			return
		}
		tellMu.Lock()
		defer tellMu.Unlock()
		mu.Lock()
		l, d, err := merge()
		mu.Unlock()
		if err == nil {
			progress(l, d)
		}
	}
	// The signed-in directory first: its token is at hand, and it's most of what people use.
	rest := 0
	if dirs[0].Home {
		list1(0)
		tell()
		rest = 1
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i := rest; i < len(dirs); i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			list1(i)
			tell()
		}(i)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	return merge()
}

// directoryProblem says why a directory couldn't be read, and what fixes it.
func directoryProblem(spec authSpec, d directory, err error) (state, msg, hint string) {
	if !needsPerson(err) {
		return "error", firstLine(shortErr(err)), ""
	}
	msg = "This directory asks you to sign in to it."
	who := d.Domain
	if who == "" {
		who = d.ID
	}
	switch spec.Method {
	case "browser", "device":
		return "signin", msg, ""
	case "cli":
		return "signin", msg, "az login --tenant " + who
	case "powershell":
		return "signin", msg, "Connect-AzAccount -Tenant " + d.ID
	case "azd":
		return "signin", msg, "azd auth login --tenant-id " + d.ID
	}
	return "signin", msg + " " + firstLine(shortErr(err)), ""
}

// setDirectory changes a directory's state in the list the picker shows.
func (a *app) setDirectory(id, state, msg string) {
	a.mu.Lock()
	for i := range a.dirs {
		if strings.EqualFold(a.dirs[i].ID, id) {
			a.dirs[i].State, a.dirs[i].Error = state, msg
		}
	}
	a.mu.Unlock()
	a.hub.send(map[string]any{"type": "accounts"})
}

// apiDirectorySignin signs in to one more directory: a browser window or a
// device code, as the sign-in itself used. Then everything is listed again.
func (a *app) apiDirectorySignin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tenant string `json:"tenant"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, err)
		return
	}
	a.mu.RLock()
	cred, spec := a.cred, a.spec
	known := false
	for _, d := range a.dirs {
		known = known || strings.EqualFold(d.ID, req.Tenant)
	}
	a.mu.RUnlock()
	if cred == nil || !known {
		fail(w, 400, errors.New("that isn't one of your directories"))
		return
	}
	if spec.Method != "browser" && spec.Method != "device" {
		fail(w, 400, errors.New("sign in to this directory with the command shown, then refresh"))
		return
	}
	a.setDirectory(req.Tenant, "signing", "")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armScope}, TenantID: req.Tenant})
		a.mu.Lock()
		same := a.cred == cred
		a.deviceCode = nil
		a.mu.Unlock()
		a.hub.send(map[string]any{"type": "auth"})
		if !same {
			return
		}
		if err != nil {
			a.setDirectory(req.Tenant, "signin", "Didn't sign in: "+firstLine(shortErr(err)))
			return
		}
		a.resetFabric()
		a.loadAccounts(true)
	}()
	writeJSONResp(w, map[string]bool{"ok": true})
}

// ---------- Fabric in every directory ----------

// resetFabric forgets the workspaces listed, after a sign-in changes what's reachable.
func (a *app) resetFabric() {
	c := &a.fabricData
	c.mu.Lock()
	c.ws, c.dirs, c.items, c.at, c.err, c.running = nil, nil, nil, time.Time{}, "", false
	c.gen++
	c.mu.Unlock()
}

// fabricTenant finds a listed workspace's directory.
func (a *app) fabricTenant(ws string) string {
	c := &a.fabricData
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.ws {
		if strings.EqualFold(w.ID, ws) {
			return w.Tenant
		}
	}
	return ""
}

// noFabricRe matches a directory without Fabric (or Power BI) at all.
var noFabricRe = regexp.MustCompile(`AADSTS(500011|650057)\b`)

// fabricRefused says whether Fabric turned a valid sign-in away: a guest
// without Fabric access in that directory gets 401 Unauthorized.
func fabricRefused(err error) bool {
	var re *azcore.ResponseError
	return errors.As(err, &re) && (re.StatusCode == http.StatusUnauthorized || re.StatusCode == http.StatusForbidden)
}

// fabricEverywhere lists Fabric workspaces in every directory whose storage
// accounts could be listed, or are being listed. dirs is nil when the sign-in
// reaches one directory. progress, when set, gets what's listed so far after
// each directory.
func (a *app) fabricEverywhere(ctx context.Context, progress func([]fabricWorkspace, []directory)) ([]fabricWorkspace, []directory, error) {
	dirs := a.directories()
	if len(dirs) < 2 {
		f, err := a.fabricClient("")
		if err != nil {
			return nil, nil, err
		}
		ws, err := fabricWorkspaces(ctx, f)
		return ws, nil, err
	}
	a.mu.RLock()
	spec := a.spec
	a.mu.RUnlock()
	try := make([]bool, len(dirs))
	for i := range dirs {
		// A directory that wants a sign-in, or failed, would fail Fabric the same way.
		try[i] = dirs[i].State == "ok" || dirs[i].State == "loading"
		dirs[i].State, dirs[i].Accounts = "loading", 0
	}
	var mu sync.Mutex
	found := make([][]fabricWorkspace, len(dirs))
	errs := make([]error, len(dirs))
	done := make([]bool, len(dirs))
	// merge combines what's listed; call it holding mu.
	merge := func() ([]fabricWorkspace, []directory, error) {
		out := append([]directory(nil), dirs...)
		var ws []fabricWorkspace
		var homeErr error
		for i := range out {
			d := &out[i]
			switch {
			case !try[i]:
				st := a.directoryState(d.ID)
				d.State, d.Error, d.Hint = st.State, st.Error, st.Hint
				continue
			case !done[i]:
				continue
			case errs[i] != nil && fabricRefused(errs[i]) && !d.Home:
				d.State, d.Error = "ok", "Fabric doesn't let you in here."
				continue
			case errs[i] != nil && !noFabricRe.MatchString(errs[i].Error()):
				d.State, d.Error, d.Hint = directoryProblem(spec, *d, errs[i])
				if d.Home {
					homeErr = errs[i]
				}
				continue
			}
			d.State = "ok"
			for _, w := range found[i] {
				w.Tenant = d.ID
				ws = append(ws, w)
			}
			d.Workspaces = len(found[i])
		}
		if homeErr != nil && len(ws) == 0 {
			return nil, out, homeErr
		}
		sortWorkspaces(ws)
		return ws, out, nil
	}
	list1 := func(i int) {
		f, err := a.fabricClient(dirs[i].ID)
		var ws []fabricWorkspace
		if err == nil {
			ws, err = fabricWorkspaces(quietly(ctx), f)
		}
		mu.Lock()
		found[i], errs[i], done[i] = ws, err, true
		mu.Unlock()
		if progress != nil {
			mu.Lock()
			w, d, err := merge()
			mu.Unlock()
			if err == nil {
				progress(w, d)
			}
		}
	}
	rest := 0
	if dirs[0].Home && try[0] {
		list1(0)
		rest = 1
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i := rest; i < len(dirs); i++ {
		if !try[i] {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			list1(i)
		}(i)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	return merge()
}

// directoryState is a directory as the storage listing left it.
func (a *app) directoryState(id string) directory {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, d := range a.dirs {
		if strings.EqualFold(d.ID, id) {
			return d
		}
	}
	return directory{State: "error", Error: "not listed"}
}
