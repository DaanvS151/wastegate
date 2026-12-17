package app

// Connecting to an account and scanning it, and serving the tree it built.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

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
	spec, cred, accounts, ro := a.spec, a.cred, a.accounts, a.readOnly
	a.mu.RUnlock()
	if spec.Method == "" {
		return errors.New("sign in first")
	}
	include, err := parseInclude(req.Include)
	if err != nil {
		return err
	}
	conn := &connection{Container: strings.Trim(req.Container, "/"), Prefix: strings.Trim(req.Prefix, "/"), Include: include, ReadOnly: ro}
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
	uiPage(newNonce(), true, func(b *bufio.Writer) { res.writeData(b, a.maxNodes, extra) })(w)
}
