package app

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
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

type app struct {
	token, addr string
	readOnly    bool // started read-only: nothing in Azure is changed, whatever the sign-in allows
	hub         *hub
	jobs        *jobManager
	actions     *actionLog            // every change made to Azure, kept on this PC
	uploads     map[string]*actionRec // upload batches in progress, by the batch ID the page gives
	uploadMu    sync.Mutex            // one action per upload batch
	cfg         *config
	workers     int
	topFiles    int
	maxNodes    int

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
	ReadOnly  bool             `json:"readOnly,omitempty"`  // the app was started read-only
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
func throttleCount(c *blobClient) int { _, _, n := c.lim.State(); return n }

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
		// No script runs but the page's own, which gets its nonce from a.page.
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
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
	nonce := newNonce()
	w.Header().Set("Content-Security-Policy", livePolicy(nonce))
	uiPage(nonce, false, func(b *bufio.Writer) {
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
		"readOnly": a.readOnly,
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
	limit, maxLimit, throttles := s.c.lim.State()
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

// ---------- helpers ----------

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

func contentDisposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}
