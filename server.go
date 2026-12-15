package main

// The local app: an HTTP server on 127.0.0.1 that serves the UI and runs every
// Azure call on the user's behalf. Only the browser window opened with the
// per-launch token can use it.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type app struct {
	token, addr string
	hub         *hub
	jobs        *jobManager
	actions     *actionLog            // every change made to Azure, kept on this PC
	uploads     map[string]*actionRec // upload batches in progress, by the batch ID the page gives
	uploadMu    sync.Mutex            // one action per upload batch
	cfg         *config
	workers     int
	topFiles    int
	maxNodes    int
	exitOnClose bool

	mu          sync.RWMutex
	spec        authSpec
	cred        azcore.TokenCredential
	ident       *identity
	arm         *armClient
	costs       *costService           // billed costs: kept on disk, asked for sparingly
	monitor     *azureCache            // Azure Monitor capacity and its history, kept on disk
	clients     map[string]*armClient  // Azure API clients per kind and directory (clientFor)
	clientsCred azcore.TokenCredential // the credential clients were made with
	dirs        []directory            // the sign-in's directories; nil when it reaches one
	listing     sync.Mutex             // one account listing at a time
	listingNow  bool                   // a listing is running: what's listed so far is in accounts and dirs
	fabricData  fabricCache
	authErr     string
	signingIn   bool
	deviceCode  map[string]string
	accounts    []accountInfo
	accountsAt  time.Time
	accountsErr string
	conn        *connection
	res         *result
	rev         int // bumped on every new or changed tree, across scans and accounts
	run         *scanRun
	scanErr     string
	zips        map[string][]opItem
	downloads   map[string]bool // folders the user downloaded into, which "Show in folder" may open
}

type connection struct {
	Account   string           `json:"account"`
	Endpoint  string           `json:"endpoint"`
	Info      *accountInfo     `json:"info,omitempty"`
	Svc       *blobServiceInfo `json:"svc,omitempty"`
	SKU       string           `json:"sku,omitempty"`
	Kind      string           `json:"kind,omitempty"`
	HNS       bool             `json:"hns"`
	Container string           `json:"container"`
	Prefix    string           `json:"prefix"`
	Include   string           `json:"include"`
	Fabric    *fabricTarget    `json:"fabric,omitempty"`    // a OneLake workspace or item
	KeyAuth   bool             `json:"keyAuth,omitempty"`   // data requests go with the account key (see keyFallback)
	Anonymous bool             `json:"anonymous,omitempty"` // a public container, read without signing in
	client    *blobClient
	fallback  *keyFallback // nil unless signed in with Entra ID to an account Resource Manager knows
}

type scanRun struct {
	s        *scanner
	cancel   context.CancelCauseFunc
	started  time.Time
	estimate int64 // blob count from Azure Monitor, 0 if unknown
}

func newApp(cfg *config, workers, topFiles, maxNodes int) *app {
	b := make([]byte, 24)
	rand.Read(b)
	a := &app{
		token: hex.EncodeToString(b), hub: newHub(), cfg: cfg,
		workers: workers, topFiles: topFiles, maxNodes: maxNodes,
		zips: map[string][]opItem{}, downloads: map[string]bool{},
	}
	a.jobs = &jobManager{hub: a.hub}
	a.actions = newActionLog(actionsDir())
	a.uploads = map[string]*actionRec{}
	return a
}

// ---------- HTTP plumbing ----------

// shutdown deletes the scan's index file before the process ends.
func throttleCount(c *blobClient) int { _, _, n := c.lim.state(); return n }

// hiddenMeasured says whether a scan listed what listings hide by default.
// Versions count only where the account can list them (see blobClient.noVersions).
func hiddenMeasured(include string) bool {
	return strings.Contains(include, "snapshots") && strings.Contains(include, "deleted")
}

func (a *app) shutdown() {
	a.mu.Lock()
	if a.res != nil {
		a.res.idx.close()
		a.res.idx = nil
	}
	a.mu.Unlock()
}

func (a *app) cookieName() string { return "wg_" + strings.ReplaceAll(a.addr, ":", "_") }

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.page)
	mux.HandleFunc("GET /api/state", a.apiState)
	mux.HandleFunc("GET /api/about", a.apiAbout)
	mux.HandleFunc("GET /api/actions", a.apiActions)
	mux.HandleFunc("GET /api/actions/changes", a.apiActionChanges)
	mux.HandleFunc("GET /api/actions/result", a.apiActionResult)
	mux.HandleFunc("POST /api/actions/undo", a.writeGuard(a.apiActionUndo))
	mux.HandleFunc("GET /api/events", a.hub.serve)
	mux.HandleFunc("POST /api/signin", a.apiSignin)
	mux.HandleFunc("POST /api/signout", a.apiSignout)
	mux.HandleFunc("GET /api/accounts", a.apiAccounts)
	mux.HandleFunc("POST /api/directories/signin", a.apiDirectorySignin)
	mux.HandleFunc("GET /api/capacity", a.apiCapacity)
	mux.HandleFunc("GET /api/estate/account", a.apiEstateAccount)
	mux.HandleFunc("GET /api/costs", a.apiCosts)
	mux.HandleFunc("GET /api/since", a.apiSince)
	mux.HandleFunc("GET /api/diagnostics", a.apiDiagnostics)
	mux.HandleFunc("GET /api/saved", a.apiSaved)
	mux.HandleFunc("GET /api/compare", a.apiCompare)
	mux.HandleFunc("GET /api/capacity/history", a.apiCapacityHistory)
	mux.HandleFunc("GET /api/traffic", a.apiTraffic)
	mux.HandleFunc("GET /api/reads", a.apiReads)
	mux.HandleFunc("GET /api/lifecycle", a.apiLifecycle)
	mux.HandleFunc("POST /api/lifecycle/simulate", a.apiLifecycleSimulate)
	mux.HandleFunc("POST /api/lifecycle/apply", a.writeGuard(a.apiLifecycleApply))
	mux.HandleFunc("GET /api/fabric/workspaces", a.apiFabricWorkspaces)
	mux.HandleFunc("GET /api/fabric/items", a.apiFabricItems)
	mux.HandleFunc("GET /api/delta/log", a.apiDeltaLog)
	mux.HandleFunc("GET /api/compress", a.apiCompress)
	mux.HandleFunc("GET /api/drift", a.apiDrift)
	mux.HandleFunc("POST /api/saved/forget", a.apiSavedForget)
	mux.HandleFunc("GET /api/preview", a.apiPreview)
	mux.HandleFunc("GET /api/raw", a.apiRaw)
	mux.HandleFunc("GET /api/edit", a.apiEditOpen)
	mux.HandleFunc("POST /api/edit", a.writeGuard(a.apiEditSave))
	mux.HandleFunc("POST /api/upload/check", a.writeGuard(a.apiUploadCheck))
	mux.HandleFunc("POST /api/upload/done", a.writeGuard(a.apiUploadDone))
	mux.HandleFunc("POST /api/upload", a.writeGuard(a.apiUpload))
	mux.HandleFunc("POST /api/connect", a.apiConnect)
	mux.HandleFunc("POST /api/scan", a.apiScan)
	mux.HandleFunc("POST /api/scan/cancel", a.apiScanCancel)
	mux.HandleFunc("GET /api/tree", a.apiTree)
	mux.HandleFunc("POST /api/search", a.apiSearch)
	mux.HandleFunc("GET /api/props", a.apiProps)
	mux.HandleFunc("POST /api/jobs", a.apiJobStart)
	mux.HandleFunc("POST /api/jobs/cancel", a.apiJobCancel)
	mux.HandleFunc("POST /api/jobs/clear", a.apiJobClear)
	mux.HandleFunc("POST /api/zip", a.apiZip)
	mux.HandleFunc("GET /api/download", a.apiDownload)
	mux.HandleFunc("GET /api/export", a.apiExport)
	mux.HandleFunc("GET /api/report", a.apiReport)
	mux.HandleFunc("GET /api/prices", a.apiPrices)
	mux.HandleFunc("POST /api/settings", a.apiSettings)
	mux.HandleFunc("POST /api/open", a.apiOpen)
	return a.guard(mux)
}

// guard admits only same-origin requests from the browser that holds the token cookie.
func (a *app) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := net.SplitHostPort(a.addr)
		if r.Host != a.addr && r.Host != "localhost:"+port {
			http.Error(w, "unexpected host", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		if t := r.URL.Query().Get("t"); r.URL.Path == "/" && t != "" {
			if subtle.ConstantTimeCompare([]byte(t), []byte(a.token)) == 1 {
				http.SetCookie(w, &http.Cookie{Name: a.cookieName(), Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		c, err := r.Cookie(a.cookieName())
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(a.token)) != 1 {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><title>Wastegate</title><body style="font:15px system-ui;padding:40px">Open Wastegate from its window, or with the link it printed.</body>`)
			return
		}
		if r.Method != http.MethodGet {
			if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
				http.Error(w, "cross-origin request", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSONResp(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": explain(err).Error()})
}

func readBody(r *http.Request, into any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(into)
}

func (a *app) page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	uiPage(func(b *bufio.Writer) {
		writeJSON(b, map[string]any{"live": true, "version": version, "about": aboutBasics()})
	})(w)
}

// ---------- events ----------

type hub struct {
	mu      sync.Mutex
	subs    map[chan []byte]bool
	onEmpty func()
}

func newHub() *hub { return &hub{subs: map[chan []byte]bool{}} }

func (h *hub) send(v any) {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs {
		select {
		case c <- b:
		default: // a slow page catches up from /api/state
		}
	}
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	c := make(chan []byte, 256)
	h.mu.Lock()
	h.subs[c] = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, c)
		empty := len(h.subs) == 0
		h.mu.Unlock()
		if empty && h.onEmpty != nil {
			h.onEmpty()
		}
	}()
	fmt.Fprint(w, ": hello\n\n")
	fl.Flush()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case b := <-c:
			fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

// ---------- state ----------

func (a *app) apiState(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	st := map[string]any{
		"version": version,
		"auth": map[string]any{
			"method": a.spec.Method, "methodName": methodNames[a.spec.Method], "entra": a.cred != nil,
			"identity": a.ident, "signingIn": a.signingIn, "error": a.authErr, "deviceCode": a.deviceCode,
			"account": a.spec.Account,
		},
		"conn":     a.conn,
		"scan":     a.scanState(),
		"scanErr":  a.scanErr,
		"hasTree":  a.res != nil,
		"rev":      a.revLocked(),
		"jobs":     a.jobs.list(),
		"settings": a.cfg.settings(),
		"recent":   a.cfg.recent(),
		"tools":    detectTools(),
	}
	writeJSONResp(w, st)
}

func (a *app) revLocked() int {
	if a.res == nil {
		return 0
	}
	return a.res.rev
}

func (a *app) scanState() map[string]any {
	if a.run == nil {
		return map[string]any{"running": false}
	}
	s := a.run.s
	el := time.Since(a.run.started).Seconds()
	limit, maxLimit, throttles := s.c.lim.state()
	return map[string]any{
		"running": true, "blobs": s.blobs.Load(), "bytes": s.bytes.Load(), "folders": s.dirs.Load(),
		"requests": s.reqs.Load(), "errors": s.errs.Load(), "seconds": el, "estimate": a.run.estimate,
		"parallel": limit, "maxParallel": maxLimit, "throttles": throttles,
	}
}

var toolCache struct {
	once  sync.Once
	tools map[string]bool
}

// detectTools reports which developer sign-in tools are installed.
func detectTools() map[string]bool {
	toolCache.once.Do(func() {
		t := map[string]bool{}
		for name, bins := range map[string][]string{"cli": {"az"}, "powershell": {"pwsh", "powershell"}, "azd": {"azd"}} {
			for _, b := range bins {
				if _, err := lookPath(b); err == nil {
					t[name] = true
				}
			}
		}
		toolCache.tools = t
	})
	return toolCache.tools
}

// ---------- sign-in ----------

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

// ---------- connect and scan ----------

type connectReq struct {
	Account   string        `json:"account"`
	ID        string        `json:"id"`
	Container string        `json:"container"`
	Prefix    string        `json:"prefix"`
	Include   string        `json:"include"`
	Saved     bool          `json:"saved"` // open the latest saved scan of this scope if there is one
	Fabric    *fabricTarget `json:"fabric,omitempty"`
}

// scopeOf names a connection's scope as scans record it.
func scopeOf(conn *connection) string {
	s := conn.Account
	if conn.Container != "" {
		s += "/" + conn.Container
	}
	if conn.Prefix != "" {
		s += "/" + strings.TrimSuffix(conn.Prefix, "/")
	}
	return s
}

func (a *app) apiConnect(w http.ResponseWriter, r *http.Request) {
	var req connectReq
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if err := a.connect(req); err != nil {
		fail(w, 400, err)
		return
	}
	writeJSONResp(w, map[string]bool{"ok": true})
}

// connect points the app at a storage account and starts scanning it.
func (a *app) connect(req connectReq) error {
	a.mu.RLock()
	spec, cred, accounts := a.spec, a.cred, a.accounts
	a.mu.RUnlock()
	if spec.Method == "" {
		return errors.New("sign in first")
	}
	include, err := parseInclude(req.Include)
	if err != nil {
		return err
	}
	conn := &connection{Container: strings.Trim(req.Container, "/"), Prefix: strings.Trim(req.Prefix, "/"), Include: include}
	if conn.Prefix != "" {
		conn.Prefix += "/"
	}
	if req.Fabric != nil {
		if err := a.connectFabric(req.Fabric, conn); err != nil {
			return err
		}
		return a.useConnection(req, spec, conn)
	}
	var auth policy.Policy
	sas := ""
	switch spec.Method {
	case "conn":
		t, key, s, err := parseConnString(spec.Conn)
		if err != nil {
			return err
		}
		conn.Account, conn.Endpoint, sas = t.account, t.serviceURL, s
		if key != "" {
			if auth, err = newSharedKeyPolicy(t.account, key); err != nil {
				return err
			}
		}
	case "sas":
		acct, base, s, cont, prefix, err := parseSAS(spec.SAS, firstNonEmpty(req.Account, spec.Account), spec.Endpoint)
		if err != nil {
			return err
		}
		conn.Account, conn.Endpoint, sas = acct, base, s
		if conn.Container == "" {
			conn.Container, conn.Prefix = cont, firstNonEmpty(conn.Prefix, prefix) // a folder's SAS opens at its folder
		}
	case "anon":
		t, err := parseTarget(strings.TrimSpace(spec.URL))
		if err != nil || t.container == "" {
			return errors.New("enter the public container's address, e.g. https://account.blob.core.windows.net/container")
		}
		conn.Account, conn.Endpoint, conn.Anonymous = t.account, t.serviceURL, true
		if conn.Container == "" {
			conn.Container, conn.Prefix = t.container, firstNonEmpty(conn.Prefix, t.prefix)
		}
	case "key":
		acct := firstNonEmpty(req.Account, spec.Account)
		if acct == "" {
			return errors.New("enter the storage account name")
		}
		conn.Account = acct
		conn.Endpoint = firstNonEmpty(spec.Endpoint, "https://"+acct+".blob.core.windows.net/")
		if auth, err = newSharedKeyPolicy(acct, spec.Key); err != nil {
			return err
		}
	default:
		if cred == nil {
			return errors.New("still signing in")
		}
		name := strings.ToLower(strings.TrimSpace(req.Account))
		lookup := func(list []accountInfo) {
			for i := range list {
				if (req.ID != "" && list[i].ID == req.ID) || (req.ID == "" && list[i].Name == name) {
					conn.Info = &list[i]
					name = list[i].Name
					return
				}
			}
		}
		lookup(accounts)
		if conn.Info == nil { // e.g. opened by name before the picker listed accounts
			if list, _ := a.loadAccounts(false); list != nil {
				lookup(list)
			}
		}
		if !accountRe.MatchString(name) {
			return fmt.Errorf("%q is not a storage account name", req.Account)
		}
		conn.Account = name
		conn.Endpoint = "https://" + name + ".blob.core.windows.net/"
		tenant := ""
		if conn.Info != nil {
			if conn.Info.BlobEndpoint != "" {
				conn.Endpoint = conn.Info.BlobEndpoint
			}
			tenant = a.foreign(conn.Info.Tenant)
		}
		auth = storageAuth(cred, tenant)
		if info := conn.Info; info != nil {
			// Whether the account takes its key is the account's answer, not the
			// account list's: Resource Graph can lag a change by minutes.
			kf := &keyFallback{bearer: auth, account: name, getKey: func(ctx context.Context) (string, error) {
				arm := a.armFor(info.ID, info.Tenant)
				if arm == nil {
					return "", errors.New("no Resource Manager access to this account")
				}
				return arm.listKeys(ctx, info.ID)
			}}
			kf.onSwitch = func() {
				a.mu.Lock()
				conn.KeyAuth = true
				a.mu.Unlock()
				a.hub.send(map[string]any{"type": "conn"})
			}
			conn.fallback, auth = kf, kf
		}
	}
	if conn.Info != nil {
		conn.SKU, conn.Kind, conn.HNS = conn.Info.SKU, conn.Info.Kind, conn.Info.HNS
	}
	conn.client = newBlobClient(conn.Account, conn.Endpoint, sas, auth, a.workers)
	return a.useConnection(req, spec, conn)
}

// useConnection makes conn the current connection and scans it, or opens its
// latest saved scan.
func (a *app) useConnection(req connectReq, spec authSpec, conn *connection) error {
	a.mu.Lock()
	if a.run != nil {
		a.run.cancel(context.Canceled)
	}
	a.conn, a.res, a.scanErr = conn, nil, ""
	a.mu.Unlock()
	a.cfg.remember(spec, conn)
	go a.loadAccountDetails(conn)
	if req.Saved && a.openSaved(conn) {
		return nil
	}
	a.startScan(conn)
	return nil
}

// loadAccountDetails fills in what listing can't tell: SKU, kind and namespace
// from the data plane, data protection settings from Resource Manager.
func (a *app) loadAccountDetails(conn *connection) {
	if conn.Fabric != nil { // OneLake has no account settings to read
		a.hub.send(map[string]any{"type": "conn"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if h, err := conn.client.accountInfo(ctx); err == nil {
		a.mu.Lock()
		if conn.SKU == "" {
			conn.SKU = h.Get("x-ms-sku-name")
		}
		if conn.Kind == "" {
			conn.Kind = h.Get("x-ms-account-kind")
		}
		if h.Get("x-ms-is-hns-enabled") == "true" {
			conn.HNS = true
		}
		a.mu.Unlock()
	}
	if arm := a.armOf(conn); arm != nil {
		if svc, err := arm.blobService(ctx, conn.Info.ID); err == nil {
			a.mu.Lock()
			conn.Svc = svc
			a.mu.Unlock()
		}
	}
	if conn.Svc == nil { // no Resource Manager: the blob service still reports soft delete
		if sp, err := conn.client.serviceProps(ctx); err == nil {
			a.mu.Lock()
			conn.Svc = &blobServiceInfo{Source: "data", SoftDelete: sp.DeleteRetention.Enabled, SoftDeleteDays: sp.DeleteRetention.Days, LifecycleRules: -1}
			a.mu.Unlock()
		}
	}
	a.hub.send(map[string]any{"type": "conn"})
}

func (a *app) apiScan(w http.ResponseWriter, r *http.Request) {
	var req connectReq
	readBody(r, &req)
	a.mu.Lock()
	conn := a.conn
	if conn == nil {
		a.mu.Unlock()
		fail(w, 400, errors.New("connect to an account first"))
		return
	}
	if req.Container != "" || req.Prefix != "" || req.Include != "" {
		inc, err := parseInclude(req.Include)
		if err != nil {
			a.mu.Unlock()
			fail(w, 400, err)
			return
		}
		c := *conn
		c.Container, c.Prefix, c.Include = strings.Trim(req.Container, "/"), strings.Trim(req.Prefix, "/"), inc
		if c.Prefix != "" {
			c.Prefix += "/"
		}
		conn = &c
		a.conn = conn
	}
	a.mu.Unlock()
	a.startScan(conn)
	writeJSONResp(w, map[string]bool{"ok": true})
}

func (a *app) apiScanCancel(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	run := a.run
	a.mu.RUnlock()
	if run != nil {
		run.cancel(context.Canceled)
	}
	writeJSONResp(w, map[string]bool{"ok": true})
}

func (a *app) startScan(conn *connection) {
	ctx, cancel := context.WithCancelCause(context.Background())
	started := time.Now()
	s := newScanner(conn.client, conn.Include, a.topFiles, started.Unix(), cancel)
	if ix, err := newBlobIndex(); err == nil {
		s.idx = ix
	} // without one, search still works on the blobs each folder keeps by name
	run := &scanRun{s: s, cancel: cancel, started: started}
	a.mu.Lock()
	if a.run != nil {
		a.run.cancel(context.Canceled)
	}
	a.run, a.scanErr = run, ""
	a.mu.Unlock()
	a.hub.send(map[string]any{"type": "scan", "phase": "start"})

	if conn.Info != nil && conn.Container == "" { // a total for the progress bar, from the size kept for the account list
		go func() {
			arm := a.armOf(conn)
			if arm == nil {
				return
			}
			data, err := a.monitorCache().get("capacity|"+conn.Info.ID, monitorTTL, false, func() (any, error) {
				c, cc := context.WithTimeout(context.Background(), 20*time.Second)
				defer cc()
				return arm.capacity(c, conn.Info.ID)
			})
			var m monitorCapacity
			if err == nil && json.Unmarshal(data, &m) == nil && m.Blobs > 0 {
				a.mu.Lock()
				run.estimate = m.Blobs
				a.mu.Unlock()
			}
		}()
	}
	stop := make(chan struct{})
	go func() { // progress
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				a.mu.RLock()
				st := a.scanState()
				a.mu.RUnlock()
				st["type"] = "scan"
				st["phase"] = "progress"
				a.hub.send(st)
			}
		}
	}()
	go func() {
		defer close(stop)
		res, err := a.scanAll(ctx, conn, s)
		a.mu.Lock()
		if a.run != run { // replaced by a newer scan
			a.mu.Unlock()
			s.idx.close()
			return
		}
		a.run = nil
		kind := ""
		if err != nil {
			a.scanErr = explain(err).Error()
			if errors.Is(err, errListRefused) {
				kind = "list-refused"
				a.scanErr = "This sign-in can't list the account's containers, but may still read one it was given access to: open it by name. " + a.scanErr
			}
			if statusOf(err) == 403 {
				if why := conn.fallback.why(); why != nil {
					a.scanErr = strings.TrimSuffix(a.scanErr, ".") + ". " + keyRefusal(why)
				}
			}
			s.idx.close()
		} else {
			res.seconds = time.Since(started).Seconds()
			res.started = started
			res.idx = s.idx
			a.rev++
			res.rev = a.rev
			if a.res != nil {
				a.res.idx.close() // nothing reads the old tree once it is replaced
			}
			a.res = res
			if a.cfg.settings().keepScans() && !res.partial && res.accessNote == "" {
				go func() { // in the background: the results show at once
					a.mu.RLock()
					var err error = errNoScan
					if a.res == res {
						err = saveScan(res)
					}
					a.mu.RUnlock()
					if err != nil {
						return
					}
					a.mu.Lock()
					res.savedStamp = res.started.UTC().Format("20060102T150405")
					a.mu.Unlock()
					a.hub.send(map[string]any{"type": "saved"})
				}()
			}
		}
		scanErr := a.scanErr
		a.mu.Unlock()
		a.hub.send(map[string]any{"type": "scan", "phase": "done", "error": scanErr, "kind": kind})
	}()
}

// scanAll runs a whole scan of the connection's scope.
func (a *app) scanAll(ctx context.Context, conn *connection, s *scanner) (*result, error) {
	var root *node
	var roots []*node
	switch {
	case conn.Container == "":
		root = &node{name: conn.Account, kind: kindAccount}
		for marker := ""; ; {
			page, err := conn.client.listContainers(ctx, marker)
			if err != nil {
				if statusOf(err) == 403 {
					return nil, fmt.Errorf("%w: %w", errListRefused, err)
				}
				return nil, err
			}
			s.reqs.Add(1)
			for _, name := range page.Names {
				child := &node{name: name, kind: kindContainer, parent: root, cont: name}
				root.dirs = append(root.dirs, child)
				roots = append(roots, child)
			}
			if marker = page.NextMarker; marker == "" {
				break
			}
		}
	case conn.Prefix == "":
		root = &node{name: conn.Container, kind: kindContainer, cont: conn.Container}
		roots = []*node{root}
	default:
		root = &node{name: strings.TrimSuffix(conn.Prefix, "/"), kind: kindFolder, cont: conn.Container, prefix: conn.Prefix}
		roots = []*node{root}
	}
	if len(roots) > 0 {
		s.run(ctx, roots, a.workers)
	}
	// Nothing could be read: the containers are still listed, each marked, with
	// why in a note.
	accessNote := ""
	if n := int64(len(roots)); n > 0 && s.refusedRoots.Load() == n {
		s.mu.Lock()
		accessNote = explain(s.refusal).Error()
		s.mu.Unlock()
		if why := conn.fallback.why(); why != nil {
			accessNote = strings.TrimSuffix(accessNote, ".") + ". " + keyRefusal(why)
		}
	}
	partial := false
	if cause := context.Cause(ctx); cause != nil {
		if !errors.Is(cause, context.Canceled) {
			return nil, cause
		}
		partial = true
	}
	finalize(root)
	scope := scopeOf(conn)
	a.mu.RLock()
	authName := methodNames[a.spec.Method]
	a.mu.RUnlock()
	s.mu.Lock()
	errMsgs := append([]string(nil), s.errMsgs...)
	s.mu.Unlock()
	dups, dupTot := s.duplicates()
	return &result{
		root: root, account: conn.Account, scope: scope, auth: authName,
		reqs: s.reqs.Load(), errs: s.errs.Load(), errMsgs: errMsgs, partial: partial,
		include: conn.Include, topFiles: a.topFiles, hns: conn.HNS, dups: dups, dupTotals: dupTot,
		moved: sinceCount{s.moved.Load(), s.movedBytes.Load()}, noVersions: conn.client.noVersions.Load(), throttles: throttleCount(conn.client),
		dirEntries: s.dirEntries.Load(), accessNote: accessNote, access: s.accessSeen.Load(),
	}, nil
}

// ---------- reading the tree ----------

func (a *app) apiTree(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res == nil {
		fail(w, 404, errors.New("no scan yet"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	bw := bufio.NewWriterSize(w, 1<<20)
	a.res.writeData(bw, a.maxNodes, a.extraLocked())
	bw.Flush()
}

func (a *app) extraLocked() map[string]any {
	extra := map[string]any{}
	if a.conn != nil {
		extra["conn"] = a.conn
	}
	return extra
}

func (a *app) apiSearch(w http.ResponseWriter, r *http.Request) {
	var q searchQuery
	if err := readBody(r, &q); err != nil {
		fail(w, 400, err)
		return
	}
	if _, ok, err := regexOf(q.Q); ok && err != nil {
		fail(w, 400, fmt.Errorf("not a valid regular expression (%v)", strings.TrimPrefix(err.Error(), "error parsing regexp: ")))
		return
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res == nil {
		fail(w, 404, errors.New("no scan yet"))
		return
	}
	writeJSONResp(w, search(a.res.root, q, a.res.idx))
}

func (a *app) apiReport(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res == nil {
		fail(w, 404, errors.New("no scan yet"))
		return
	}
	name := "wastegate-" + sanitize(a.res.scope) + "-" + a.res.started.Format("20060102-1504") + ".html"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition(name))
	res, extra := a.res, a.extraLocked()
	// Data health and the Delta inventory come from the listing alone: a report keeps them.
	if res.diag != nil && res.diagRev == res.rev {
		extra["diag"] = res.diag
	} else {
		extra["diag"] = computeDiagnostics(res.root, res.idx, res.started)
	}
	uiPage(func(b *bufio.Writer) { res.writeData(b, a.maxNodes, extra) })(w)
}

// ---------- settings and helpers ----------

func (a *app) apiSettings(w http.ResponseWriter, r *http.Request) {
	var s settings
	if err := readBody(r, &s); err != nil {
		fail(w, 400, err)
		return
	}
	a.cfg.setSettings(s)
	writeJSONResp(w, a.cfg.settings())
}

func (a *app) apiPrices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	st := a.cfg.settings()
	currency := firstNonEmpty(q.Get("currency"), st.Currency, "USD")
	region := q.Get("region")
	if region == "" && conn.Info != nil {
		region = conn.Info.Location
	}
	if region == "" && conn.Fabric != nil {
		region = conn.Fabric.Region
	}
	if region == "" {
		region = st.Region
	}
	if region == "" {
		writeJSONResp(w, map[string]any{"needRegion": true, "regions": azureRegions})
		return
	}
	sku := firstNonEmpty(conn.SKU, "Standard_LRS")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	pt, err := fetchPrices(ctx, region, conn.Kind, sku, conn.HNS, currency)
	if err != nil {
		writeJSONResp(w, map[string]any{"error": err.Error(), "regions": azureRegions, "region": region})
		return
	}
	writeJSONResp(w, map[string]any{"prices": pt, "regions": azureRegions, "region": region})
}

func (a *app) apiOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	a.mu.RLock()
	ok := a.downloads[filepath.Clean(req.Path)]
	a.mu.RUnlock()
	if !ok {
		fail(w, 403, errors.New("only download folders can be opened"))
		return
	}
	openFile(req.Path)
	writeJSONResp(w, map[string]bool{"ok": true})
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseSAS accepts a SAS token, or a full SAS URL to an account or container.
// parseSAS reads a SAS URL or token: the account, its endpoint, the token, and
// the container and folder a SAS URL points at (a folder's SAS opens there).
func parseSAS(s, account, endpoint string) (acct, base, sas, cont, prefix string, err error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		u, perr := url.Parse(s)
		if perr != nil {
			return "", "", "", "", "", perr
		}
		t, perr := parseTarget(u.Scheme + "://" + u.Host + u.Path)
		if perr != nil {
			return "", "", "", "", "", perr
		}
		return t.account, t.serviceURL, u.RawQuery, t.container, t.prefix, nil
	}
	if account == "" && endpoint == "" {
		return "", "", "", "", "", errors.New("enter the storage account name for this SAS token")
	}
	if endpoint != "" {
		t, perr := parseTarget(endpoint)
		if perr != nil {
			return "", "", "", "", "", perr
		}
		return t.account, t.serviceURL, strings.TrimPrefix(s, "?"), t.container, t.prefix, nil
	}
	return account, "https://" + account + ".blob.core.windows.net/", strings.TrimPrefix(s, "?"), "", "", nil
}

func contentDisposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}

var azureRegions = []string{
	"australiaeast", "australiasoutheast", "brazilsouth", "canadacentral", "canadaeast", "centralindia",
	"centralus", "eastasia", "eastus", "eastus2", "francecentral", "germanywestcentral", "italynorth",
	"japaneast", "japanwest", "koreacentral", "mexicocentral", "northcentralus", "northeurope", "norwayeast",
	"polandcentral", "qatarcentral", "southafricanorth", "southafricawest", "southcentralus", "southeastasia",
	"spaincentral", "swedencentral", "switzerlandnorth", "uaenorth", "uksouth", "ukwest", "westcentralus",
	"westeurope", "westus", "westus2", "westus3",
}

// ---------- config ----------

type settings struct {
	Currency  string `json:"currency"`
	Region    string `json:"region"`
	KeepScans *bool  `json:"keepScans,omitempty"` // save each complete scan on this PC (default on)
}

func (s settings) keepScans() bool { return s.KeepScans == nil || *s.KeepScans }

type recentConn struct {
	Method    string        `json:"method"`
	Account   string        `json:"account"`
	ID        string        `json:"id,omitempty"`
	Container string        `json:"container,omitempty"`
	Prefix    string        `json:"prefix,omitempty"`
	Tenant    string        `json:"tenant,omitempty"`
	ClientID  string        `json:"clientId,omitempty"`
	Used      time.Time     `json:"used"`
	Fabric    *fabricTarget `json:"fabric,omitempty"` // names and IDs only
}

// config keeps settings and recent connections, never secrets.
type config struct {
	path string
	mu   sync.Mutex
	data struct {
		Settings settings     `json:"settings"`
		Recent   []recentConn `json:"recent"`
	}
}

// loadConfig reads settings from wastegate.json next to the exe when that file
// exists (portable use, e.g. from a USB stick), otherwise from the user's
// config folder.
func loadConfig() *config {
	c := &config{}
	if exe, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(exe), "wastegate.json"); fileExists(p) {
			c.path = p
		}
	}
	if c.path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return c
		}
		c.path = filepath.Join(dir, "Wastegate", "config.json")
		if old := filepath.Join(dir, "blobtree", "config.json"); !fileExists(c.path) && fileExists(old) {
			c.path = old // read the pre-rename settings; save() writes the new place
			defer func() { c.path = filepath.Join(dir, "Wastegate", "config.json") }()
		}
	}
	if b, err := os.ReadFile(c.path); err == nil {
		json.Unmarshal(b, &c.data)
	}
	return c
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (c *config) save() {
	if c.path == "" {
		return
	}
	os.MkdirAll(filepath.Dir(c.path), 0o700)
	b, _ := json.MarshalIndent(c.data, "", "  ")
	os.WriteFile(c.path, b, 0o600)
}

func (c *config) settings() settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Settings
}

func (c *config) setSettings(s settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data.Settings = s
	c.save()
}

func (c *config) recent() []recentConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]recentConn(nil), c.data.Recent...)
}

func (c *config) remember(spec authSpec, conn *connection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rc := recentConn{Method: spec.Method, Account: conn.Account, Container: conn.Container, Prefix: strings.TrimSuffix(conn.Prefix, "/"),
		Tenant: spec.Tenant, ClientID: spec.ClientID, Used: time.Now()}
	if f := conn.Fabric; f != nil {
		rc.Fabric = &fabricTarget{WorkspaceID: f.WorkspaceID, Workspace: f.Workspace, ItemID: f.ItemID, Item: f.Item, Type: f.Type, Region: f.Region}
	}
	if conn.Info != nil {
		rc.ID = conn.Info.ID
	}
	list := []recentConn{rc}
	for _, r := range c.data.Recent {
		if r.Account == rc.Account && r.Container == rc.Container && r.Prefix == rc.Prefix && r.Method == rc.Method {
			continue
		}
		list = append(list, r)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Used.After(list[j].Used) })
	if len(list) > 12 {
		list = list[:12]
	}
	c.data.Recent = list
	c.save()
}
