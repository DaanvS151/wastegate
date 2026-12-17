package app

// Sign-in and the account list: who is signed in, and every storage account and
// directory they can reach.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

func (a *app) apiSignin(w http.ResponseWriter, r *http.Request) {
	var spec authSpec
	if err := readBody(r, &spec); err != nil {
		fail(w, 400, err)
		return
	}
	if err := a.signin(spec); err != nil {
		fail(w, 400, err)
		return
	}
	writeJSONResp(w, map[string]bool{"ok": true})
}

// signin switches to a new identity. Entra ID sign-in finishes in the
// background (a browser window or device code may need the user) and reports
// through the event stream.
func (a *app) signin(spec authSpec) error {
	a.mu.Lock()
	a.spec, a.cred, a.ident, a.arm, a.authErr, a.deviceCode = spec, nil, nil, nil, "", nil
	a.accounts, a.accountsErr, a.accountsAt, a.dirs, a.listingNow = nil, "", time.Time{}, nil, false
	a.mu.Unlock()
	a.resetFabric()
	a.mu.Lock()
	if !spec.entra() {
		a.mu.Unlock()
		a.hub.send(map[string]any{"type": "auth"})
		return nil
	}
	cred, err := newCredential(spec, func(msg, u, code string) {
		a.mu.Lock()
		a.deviceCode = map[string]string{"message": msg, "url": u, "code": code}
		a.mu.Unlock()
		a.hub.send(map[string]any{"type": "auth"})
	})
	if err != nil {
		a.authErr = err.Error()
		a.mu.Unlock()
		return err
	}
	a.signingIn = true
	a.mu.Unlock()
	a.hub.send(map[string]any{"type": "auth"})

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		// Storage first: that's what scanning needs. Management (the account list) in parallel.
		var armTok azcore.AccessToken
		var armErr error
		done := make(chan struct{})
		go func() {
			armTok, armErr = cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armScope}})
			close(done)
		}()
		tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{storageScope}})
		<-done
		a.mu.Lock()
		if a.spec != spec { // signed in differently meanwhile
			a.mu.Unlock()
			return
		}
		a.signingIn, a.deviceCode = false, nil
		if err != nil && armErr != nil {
			a.authErr = signinHint(spec, err)
		} else {
			a.cred = cred
			t := tok.Token
			if err != nil {
				t = armTok.Token
			}
			id := tokenIdentity(t)
			a.ident = &id
			if armErr == nil {
				a.arm = newARM(cred)
			}
		}
		haveARM := a.arm != nil
		a.mu.Unlock()
		a.hub.send(map[string]any{"type": "auth"})
		if haveARM {
			a.loadAccounts(false)
		}
	}()
	return nil
}

func signinHint(spec authSpec, err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "\n"); i > 0 && spec.Method != "cli" {
		msg = msg[:i]
	}
	switch spec.Method {
	case "cli":
		if strings.Contains(msg, "az login") || strings.Contains(msg, "not found") || strings.Contains(msg, "executable") {
			return "The Azure CLI isn't signed in or isn't installed. Run 'az login', then try again."
		}
	case "powershell":
		return "Azure PowerShell isn't signed in. Run Connect-AzAccount, then try again. (" + firstLine(msg) + ")"
	case "azd":
		return "The Azure Developer CLI isn't signed in. Run 'azd auth login', then try again."
	case "mi":
		return "No managed identity is available here: that only works on an Azure VM, App Service or similar."
	}
	return firstLine(msg)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i > 0 {
		return s[:i]
	}
	return s
}

func (a *app) apiSignout(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.spec, a.cred, a.ident, a.arm, a.authErr, a.deviceCode = authSpec{}, nil, nil, nil, "", nil
	a.accounts, a.accountsErr, a.dirs, a.listingNow = nil, "", nil, false
	a.mu.Unlock()
	a.resetFabric()
	a.hub.send(map[string]any{"type": "auth"})
	writeJSONResp(w, map[string]bool{"ok": true})
}

// ---------- accounts ----------

// loadAccounts lists storage accounts in every directory of the sign-in, kept
// 10 minutes. Callers asking while a listing runs share it.
func (a *app) loadAccounts(refresh bool) ([]accountInfo, error) {
	asked := time.Now()
	a.listing.Lock()
	defer a.listing.Unlock()
	a.mu.RLock()
	arm, spec, ident, list, at := a.arm, a.spec, a.ident, a.accounts, a.accountsAt
	a.mu.RUnlock()
	if arm == nil {
		return nil, errors.New("sign in with Microsoft Entra ID to list storage accounts")
	}
	if list != nil && (at.After(asked) || !refresh && time.Since(at) < 10*time.Minute) {
		return list, nil
	}
	home := ""
	if ident != nil {
		home = ident.Tenant
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	a.mu.Lock()
	a.listingNow = a.arm == arm
	a.mu.Unlock()
	// The first listing shows each directory's accounts as they arrive; a
	// refresh keeps the list it has until the new one is complete.
	var progress func([]accountInfo, []directory)
	if list == nil {
		progress = func(l []accountInfo, d []directory) {
			a.mu.Lock()
			if a.arm == arm {
				a.accounts, a.dirs, a.accountsErr = l, d, ""
			}
			a.mu.Unlock()
			a.hub.send(map[string]any{"type": "accounts"})
		}
	}
	list, dirs, err := a.listEverywhere(ctx, arm, spec, home, progress)
	a.mu.Lock()
	if a.arm != arm { // signed in differently meanwhile
		a.mu.Unlock()
		return nil, errors.New("signed in again: list the accounts again")
	}
	a.dirs, a.listingNow = dirs, false
	if err != nil {
		a.accountsErr = shortErr(err)
	} else {
		a.accounts, a.accountsAt, a.accountsErr = list, time.Now(), ""
	}
	a.mu.Unlock()
	a.hub.send(map[string]any{"type": "accounts"})
	return list, err
}

// apiAccounts returns the storage accounts. While a listing runs it answers at
// once with what's listed so far ("listing": true); an event says when there's more.
func (a *app) apiAccounts(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	running, list := a.listingNow, a.accounts
	a.mu.RUnlock()
	var err error
	if !running {
		list, err = a.loadAccounts(r.URL.Query().Get("refresh") == "1")
	}
	a.mu.RLock()
	dirs := append([]directory{}, a.dirs...)
	running = a.listingNow
	a.mu.RUnlock()
	if err != nil && list == nil {
		writeJSONResp(w, map[string]any{"accounts": []accountInfo{}, "directories": dirs, "error": firstLine(shortErr(err))})
		return
	}
	writeJSONResp(w, map[string]any{"accounts": list, "directories": dirs, "listing": running})
}

// armOf returns Resource Manager for the connection's account, in its directory.
func (a *app) armOf(conn *connection) *armClient {
	if conn == nil || conn.Info == nil {
		return nil
	}
	return a.armFor(conn.Info.ID, conn.Info.Tenant)
}

// monitorCache returns the app's cache of Azure Monitor answers, made on first use.
func (a *app) monitorCache() *azureCache {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.monitor == nil {
		path := "" // kept on disk only when scans are
		if a.cfg.settings().keepScans() {
			path = filepath.Join(scansDir(), "monitor.json")
		}
		a.monitor = newAzureCache(path)
	}
	return a.monitor
}

func (a *app) apiCapacity(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	arm := a.armFor(id, "")
	if arm == nil || id == "" {
		fail(w, 400, errors.New("not signed in"))
		return
	}
	// The request is shared by everyone asking at once, so it isn't tied to this caller.
	data, err := a.monitorCache().get("capacity|"+id, monitorTTL, r.URL.Query().Get("fresh") != "", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return arm.capacity(ctx, id)
	})
	if err != nil {
		writeJSONResp(w, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// apiSince counts current blobs created and modified at or after ?t= (Unix
// seconds): what changed after another measurement, such as Azure Monitor's.
func (a *app) apiSince(w http.ResponseWriter, r *http.Request) {
	t, _ := strconv.ParseInt(r.URL.Query().Get("t"), 10, 64)
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res == nil {
		fail(w, 404, errors.New("no scan yet"))
		return
	}
	created, modified, ok := changesSince(a.res.root, a.res.idx, t)
	writeJSONResp(w, map[string]any{"ok": ok, "created": created, "modified": modified, "t": t})
}

// openSaved shows the latest saved scan of the connection's scope, if any:
// no listing, no API calls.
func (a *app) openSaved(conn *connection) bool {
	list := savedFor(scopeOf(conn))
	if len(list) == 0 {
		return false
	}
	res, err := loadSaved(list[0].Scope, list[0].Stamp, true)
	if err != nil {
		return false
	}
	a.mu.Lock()
	if a.run != nil {
		a.run.cancel(context.Canceled)
		a.run = nil
	}
	if a.res != nil {
		a.res.idx.close()
	}
	a.rev++
	res.rev = a.rev
	a.res, a.scanErr = res, ""
	a.mu.Unlock()
	a.hub.send(map[string]any{"type": "scan", "phase": "done"})
	return true
}

// apiSaved lists saved scans: of the current scope, or ?account= the latest
// whole-account scan of each account.
func (a *app) apiSaved(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("accounts") != "" {
		out := map[string]savedMeta{}
		root := scansDir()
		ents, _ := os.ReadDir(root)
		for _, e := range ents {
			if list := savedIn(filepath.Join(root, e.Name())); len(list) > 0 && !strings.Contains(list[0].Scope, "/") {
				out[list[0].Account] = list[0]
			}
		}
		writeJSONResp(w, out)
		return
	}
	a.mu.RLock()
	scope := ""
	if a.res != nil {
		scope = a.res.scope
	}
	a.mu.RUnlock()
	writeJSONResp(w, map[string]any{"scans": savedFor(scope), "dir": scansDir()})
}

func (a *app) apiSavedForget(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope string `json:"scope"`
	}
	readBody(r, &req)
	if err := forgetSaved(req.Scope); err != nil {
		fail(w, 500, err)
		return
	}
	writeJSONResp(w, map[string]bool{"ok": true})
}

// apiCosts returns an account's billed cost from Azure Cost Management.
func (a *app) apiCosts(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	a.mu.Lock()
	if a.costs == nil {
		path := "" // figures are kept on disk only when scans are
		if a.cfg.settings().keepScans() {
			path = filepath.Join(scansDir(), "costs.json")
		}
		a.costs = newCostService(path)
	}
	svc, arm := a.costs, a.arm
	a.mu.Unlock()
	var client *armClient
	dir := ""
	if arm != nil && id != "" {
		dir = a.foreign(a.tenantOf(id))
		client = a.clientFor("cost", dir)
	}
	if arm == nil || client == nil || id == "" {
		writeJSONResp(w, costReport{Error: "Billed costs need a Microsoft Entra ID sign-in."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	writeJSONResp(w, svc.get(ctx, client, id, dir, time.Now()))
}
