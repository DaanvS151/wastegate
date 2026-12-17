package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
)

// Microsoft Fabric: workspaces and items from the Fabric REST API, their data
// from OneLake. OneLake speaks the Data Lake (DFS) and Blob APIs with a
// workspace as the container and an item ("Sales.Lakehouse") as the top
// folder. Its Blob listing doesn't list by folder, so scans list through DFS;
// reads (preview, Delta logs) go through the Blob endpoint as for any account.
// Shortcuts point at data stored elsewhere: they are shown, not scanned.

const fabricScope = "https://api.fabric.microsoft.com/.default"

var (
	fabricBase     = "https://api.fabric.microsoft.com/v1"
	oneLakeBlob    = "https://onelake.blob.fabric.microsoft.com/"
	oneLakeDFS     = "https://onelake.dfs.fabric.microsoft.com/"
	fabricCacheTTL = 10 * time.Minute
)

// fabricTarget is what a OneLake connection scans: a workspace, or one item in it.
type fabricTarget struct {
	WorkspaceID string           `json:"workspaceId"`
	Workspace   string           `json:"workspace"`
	ItemID      string           `json:"itemId,omitempty"`
	Item        string           `json:"item,omitempty"`
	Type        string           `json:"type,omitempty"`
	Region      string           `json:"region,omitempty"` // the capacity's, for prices
	Tenant      string           `json:"tenant,omitempty"` // the workspace's directory
	Shortcuts   []fabricShortcut `json:"shortcuts"`
}

type fabricShortcut struct {
	Path   string `json:"path"`   // container-relative folder: "Sales.Lakehouse/Tables/orders"
	Target string `json:"target"` // where its data lives, in words
}

type fabricWorkspace struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	CapacityID string `json:"capacityId,omitempty"`
	Capacity   string `json:"capacity,omitempty"`
	SKU        string `json:"sku,omitempty"`
	Region     string `json:"region,omitempty"`   // armRegionName, for prices
	Location   string `json:"location,omitempty"` // the same, as people write it
	Tenant     string `json:"tenant,omitempty"`   // its directory
}

type fabricItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
}

// oneLakeTypes are the items that keep data in OneLake, as the picker offers them.
var oneLakeTypes = map[string]bool{"Lakehouse": true, "Warehouse": true, "KQLDatabase": true, "MirroredDatabase": true,
	"MirroredAzureDatabricksCatalog": true, "SQLDatabase": true, "SnowflakeDatabase": true, "CosmosDBDatabase": true, "MirroredWarehouse": true,
	"DataAgent": true}

func newAPIClient(cred azcore.TokenCredential, scope string) *armClient {
	auth := runtime.NewBearerTokenPolicy(cred, []string{scope}, nil)
	return &armClient{pl: runtime.NewPipeline("wastegate", version, runtime.PipelineOptions{PerRetry: []policy.Policy{auth}},
		&azcore.ClientOptions{Telemetry: policy.TelemetryOptions{ApplicationID: "wastegate/" + version}, Transport: armTransport})}
}

// fabricList follows a Fabric list's continuation tokens.
func fabricList[T any](ctx context.Context, f *armClient, path string) ([]T, error) {
	var out []T
	u := fabricBase + path
	for u != "" {
		var page struct {
			Value             []T    `json:"value"`
			ContinuationToken string `json:"continuationToken"`
			ContinuationURI   string `json:"continuationUri"`
		}
		if err := f.call(ctx, http.MethodGet, u, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Value...)
		switch {
		case page.ContinuationURI != "":
			u = page.ContinuationURI
		case page.ContinuationToken != "":
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			u = fabricBase + path + sep + "continuationToken=" + url.QueryEscape(page.ContinuationToken)
		default:
			u = ""
		}
	}
	return out, nil
}

// fabricWorkspaceDetail is what one workspace's record adds to the list: the
// capacity's region even when the capacity isn't listed (trial capacities
// aren't), and the workspace's regional OneLake endpoints.
type fabricWorkspaceDetail struct {
	CapacityRegion   string `json:"capacityRegion"`
	OneLakeEndpoints struct {
		BlobEndpoint string `json:"blobEndpoint"`
		DfsEndpoint  string `json:"dfsEndpoint"`
	} `json:"oneLakeEndpoints"`
}

func fabricWorkspaceInfo(ctx context.Context, f *armClient, id string) (*fabricWorkspaceDetail, error) {
	var d fabricWorkspaceDetail
	if err := f.call(ctx, http.MethodGet, fabricBase+"/workspaces/"+url.PathEscape(id), nil, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// armRegion turns a display name ("South Africa North") into an ARM region name.
func armRegion(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }

func fabricWorkspaces(ctx context.Context, f *armClient) ([]fabricWorkspace, error) {
	type wsRaw struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
		Type        string `json:"type"`
		CapacityID  string `json:"capacityId"`
	}
	type capRaw struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
		SKU         string `json:"sku"`
		Region      string `json:"region"`
	}
	var wss []wsRaw
	var caps []capRaw
	var errW, errC error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); wss, errW = fabricList[wsRaw](ctx, f, "/workspaces") }()
	go func() { defer wg.Done(); caps, errC = fabricList[capRaw](ctx, f, "/capacities") }()
	wg.Wait()
	if errW != nil {
		return nil, errW
	}
	byID := map[string]capRaw{}
	if errC == nil {
		for _, c := range caps {
			byID[strings.ToLower(c.ID)] = c
		}
	}
	out := make([]fabricWorkspace, 0, len(wss))
	for _, w := range wss {
		fw := fabricWorkspace{ID: w.ID, Name: w.DisplayName, Type: w.Type, CapacityID: w.CapacityID}
		if c, ok := byID[strings.ToLower(w.CapacityID)]; ok {
			fw.Capacity, fw.SKU, fw.Region, fw.Location = c.DisplayName, c.SKU, armRegion(c.Region), c.Region
		}
		out = append(out, fw)
	}
	// Capacities the list didn't show (trial ones): their region from the workspace.
	sem := make(chan struct{}, 8)
	for i := range out {
		if out[i].CapacityID == "" || out[i].Region != "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(w *fabricWorkspace) {
			defer wg.Done()
			defer func() { <-sem }()
			if d, err := fabricWorkspaceInfo(ctx, f, w.ID); err == nil && d.CapacityRegion != "" {
				w.Region, w.Location = armRegion(d.CapacityRegion), d.CapacityRegion
			}
		}(&out[i])
	}
	wg.Wait()
	sortWorkspaces(out)
	return out, nil
}

// sortWorkspaces puts workspaces on a Fabric capacity first, then by name.
func sortWorkspaces(out []fabricWorkspace) {
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].CapacityID != "") != (out[j].CapacityID != "") {
			return out[i].CapacityID != ""
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
}

func fabricItems(ctx context.Context, f *armClient, ws string) ([]fabricItem, error) {
	type itemRaw struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
		Type        string `json:"type"`
		Description string `json:"description"`
	}
	raw, err := fabricList[itemRaw](ctx, f, "/workspaces/"+url.PathEscape(ws)+"/items")
	if err != nil {
		return nil, err
	}
	out := []fabricItem{}
	for _, r := range raw {
		if oneLakeTypes[r.Type] {
			out = append(out, fabricItem{r.ID, r.DisplayName, r.Type, r.Description})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// fabricShortcuts lists an item's shortcuts as folders to leave unscanned.
func fabricShortcuts(ctx context.Context, f *armClient, ws, itemID, itemFolder string) ([]fabricShortcut, error) {
	type scRaw struct {
		Name   string                     `json:"name"`
		Path   string                     `json:"path"`
		Target map[string]json.RawMessage `json:"target"`
	}
	raw, err := fabricList[scRaw](ctx, f, "/workspaces/"+url.PathEscape(ws)+"/items/"+url.PathEscape(itemID)+"/shortcuts")
	if err != nil {
		return nil, err
	}
	out := []fabricShortcut{}
	for _, s := range raw {
		p := strings.Trim(itemFolder+"/"+strings.Trim(s.Path, "/")+"/"+s.Name, "/")
		out = append(out, fabricShortcut{Path: p, Target: shortcutTarget(s.Target)})
	}
	return out, nil
}

func shortcutTarget(t map[string]json.RawMessage) string {
	for kind, raw := range t {
		if kind == "type" {
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		var parts []string
		for _, k := range []string{"location", "connectionId", "workspaceId", "itemId", "bucket", "subpath", "path"} {
			if v, ok := m[k].(string); ok && v != "" && k != "connectionId" {
				parts = append(parts, v)
			}
		}
		return kind + ": " + strings.Join(parts, " ")
	}
	return "another location"
}

// ---------- listing OneLake through DFS ----------

// listDFS lists one folder through the Data Lake API, as a Blob listing page:
// files as blobs, sub-folders as prefixes.
func (c *blobClient) listDFS(ctx context.Context, cont, prefix, marker string) (*listing.Page, error) {
	q := url.Values{"resource": {"filesystem"}, "recursive": {"false"}, "maxResults": {"5000"}}
	if dir := strings.TrimSuffix(prefix, "/"); dir != "" {
		q.Set("directory", dir)
	}
	if marker != "" {
		q.Set("continuation", marker)
	}
	u := c.urlFor(c.dfs, cont, "", q)
	actx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	resp, err := c.do(actx, http.MethodGet, u, nil)
	if err != nil {
		// Items without OneLake data (reports, semantic models, eventstreams)
		// refuse a listing of their folder: they hold nothing to count.
		if s := statusOf(err); (s == 400 || s == 403 || s == 404) && noOneLakeData(prefix) {
			return &listing.Page{}, nil
		}
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Paths []struct {
			Name          string `json:"name"`
			IsDirectory   string `json:"isDirectory"`
			ContentLength string `json:"contentLength"`
			LastModified  string `json:"lastModified"`
			CreationTime  string `json:"creationTime"`
			Owner         string `json:"owner"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		if ctx.Err() == nil && actx.Err() != nil {
			err = fmt.Errorf("listing timed out after %s: %w", listTimeout, errListTimeout)
		}
		return nil, err
	}
	p := &listing.Page{Blobs: make([]listing.Blob, 0, len(body.Paths)), NextMarker: resp.Header.Get("x-ms-continuation")}
	hot := listing.TierCode("Hot")
	for _, e := range body.Paths {
		if e.IsDirectory == "true" {
			// OneLake shows a Delta table to Iceberg engines through a metadata
			// folder it makes up on the fly: nothing is stored or billed for it.
			// A folder listing includes it (after the files, maybe on a later
			// page), without the creation time and owner every real folder has;
			// recursive and Blob listings leave it out.
			if path.Base(e.Name) == "metadata" && e.CreationTime == "" && e.Owner == "" {
				continue
			}
			p.Prefixes = append(p.Prefixes, e.Name+"/")
			continue
		}
		b := listing.Blob{Name: e.Name, Tier: hot, BlobType: 1}
		b.Size, _ = strconv.ParseInt(e.ContentLength, 10, 64)
		if t, err := http.ParseTime(e.LastModified); err == nil {
			b.Modified = t.Unix()
		}
		if ft, err := strconv.ParseInt(e.CreationTime, 10, 64); err == nil && ft > 116444736000000000 {
			b.Created = (ft - 116444736000000000) / 10000000 // Windows file time: 100 ns since 1601
		}
		p.Blobs = append(p.Blobs, b)
	}
	return p, nil
}

// noDataTypes are workspace items that keep no data in OneLake, by the type
// names the API uses and the ones OneLake's own folders use. Only these may
// refuse a listing quietly: any other refusal is reported.
var noDataTypes = map[string]bool{"Report": true, "SemanticModel": true, "PaginatedReport": true, "Dashboard": true,
	"Notebook": true, "SynapseNotebook": true, "SQLEndpoint": true, "SqlAnalyticsEndpoint": true, "Eventstream": true,
	"EventStream": true, "Eventhouse": true, "KustoEventHouse": true, "DataPipeline": true, "Environment": true,
	"SparkJobDefinition": true, "MLModel": true, "MLExperiment": true, "Dataflow": true, "Reflex": true}

// noOneLakeData says whether prefix is the folder of a workspace item that
// keeps no data in OneLake ("Sales.Report/").
func noOneLakeData(prefix string) bool {
	p := strings.TrimSuffix(prefix, "/")
	if p == "" || strings.Contains(p, "/") {
		return false
	}
	i := strings.LastIndexByte(p, '.')
	return i > 0 && noDataTypes[p[i+1:]]
}

// newOneLakeClient connects to OneLake with an Entra ID token.
func newOneLakeClient(auth policy.Policy, jobs int, blob, dfs string) *blobClient {
	c := newBlobClient("onelake", blob, "", auth, jobs)
	c.dfs = strings.TrimSuffix(dfs, "/") + "/"
	c.oneLake = true
	c.noVersions.Store(true)
	return c
}

// ---------- API ----------

type fabricCache struct {
	mu      sync.Mutex
	at      time.Time
	ws      []fabricWorkspace
	dirs    []directory // per directory: workspaces, or why they couldn't be listed
	items   map[string][]fabricItem
	err     string        // why the last listing failed
	running bool          // a listing runs: ws holds what's listed so far
	done    chan struct{} // closed when it ends
	gen     int           // bumped by a new sign-in: a listing for an earlier one doesn't publish
}

var errFabricSignIn = errors.New("Microsoft Fabric needs a Microsoft Entra ID sign-in")

// fabricClient returns the Fabric REST API in a directory ("" for the signed-in one).
func (a *app) fabricClient(tenant string) (*armClient, error) {
	if f := a.clientFor("fabric", tenant); f != nil {
		return f, nil
	}
	return nil, errFabricSignIn
}

// writeGuard refuses a change while the connection is OneLake.
func (a *app) writeGuard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		conn, ro := a.conn, a.readOnly
		a.mu.RUnlock()
		if ro {
			fail(w, 403, errReadOnlyMode)
			return
		}
		if err := readOnly(conn); err != nil {
			fail(w, 403, err)
			return
		}
		h(w, r)
	}
}

func (a *app) apiFabricWorkspaces(w http.ResponseWriter, r *http.Request) {
	if _, err := a.fabricClient(""); err != nil {
		writeJSONResp(w, map[string]any{"workspaces": []fabricWorkspace{}, "error": err.Error()})
		return
	}
	c := &a.fabricData
	c.mu.Lock()
	if !c.running && (c.ws == nil || time.Since(c.at) > fabricCacheTTL || r.URL.Query().Get("refresh") == "1") {
		c.running, c.done = true, make(chan struct{})
		go a.listFabric(c.gen, c.ws == nil, c.done)
	}
	running, done := c.running, c.done
	c.mu.Unlock()
	if running { // most listings take a moment; a slow one answers with what it has, and an event follows
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != "" && c.ws == nil {
		writeJSONResp(w, map[string]any{"workspaces": []fabricWorkspace{}, "directories": c.dirs, "error": c.err})
		return
	}
	ws := c.ws
	if ws == nil {
		ws = []fabricWorkspace{}
	}
	writeJSONResp(w, map[string]any{"workspaces": ws, "directories": c.dirs, "listing": c.running})
}

// listFabric lists Fabric workspaces in every directory. The first listing
// publishes each directory's as they arrive; a refresh keeps what it has
// until the new list is complete.
func (a *app) listFabric(gen int, first bool, done chan struct{}) {
	defer close(done)
	c := &a.fabricData
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var progress func([]fabricWorkspace, []directory)
	if first {
		progress = func(ws []fabricWorkspace, dirs []directory) {
			c.mu.Lock()
			if c.gen == gen {
				c.ws, c.dirs = ws, dirs
			}
			c.mu.Unlock()
			a.hub.send(map[string]any{"type": "fabric"})
		}
	}
	ws, dirs, err := a.fabricEverywhere(ctx, progress)
	c.mu.Lock()
	if c.gen == gen {
		c.running, c.dirs = false, dirs
		if err != nil {
			c.err = firstLine(shortErr(err))
		} else {
			if ws == nil {
				ws = []fabricWorkspace{}
			}
			c.ws, c.at, c.err, c.items = ws, time.Now(), "", map[string][]fabricItem{}
		}
	}
	c.mu.Unlock()
	a.hub.send(map[string]any{"type": "fabric"})
}

func (a *app) apiFabricItems(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("ws")
	f, err := a.fabricClient(a.fabricTenant(ws))
	if err != nil {
		fail(w, 400, err)
		return
	}
	c := &a.fabricData
	c.mu.Lock()
	items, ok := c.items[ws]
	c.mu.Unlock()
	if !ok || r.URL.Query().Get("refresh") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		if items, err = fabricItems(ctx, f, ws); err != nil {
			fail(w, 502, explain(err))
			return
		}
		c.mu.Lock()
		if c.items == nil {
			c.items = map[string][]fabricItem{}
		}
		c.items[ws] = items
		c.mu.Unlock()
	}
	writeJSONResp(w, map[string]any{"items": items})
}

// connectFabric prepares a OneLake connection: the client, the scope, and the
// shortcuts to leave out.
func (a *app) connectFabric(t *fabricTarget, conn *connection) error {
	if t.Tenant == "" {
		t.Tenant = a.fabricTenant(t.WorkspaceID)
	}
	f, err := a.fabricClient(t.Tenant)
	if err != nil {
		return err
	}
	a.mu.RLock()
	cred := a.cred
	a.mu.RUnlock()
	if t.Workspace == "" || t.WorkspaceID == "" {
		return errors.New("pick a Fabric workspace")
	}
	// The workspace's own region and endpoints: requests stay in its region.
	blob, dfs := oneLakeBlob, oneLakeDFS
	{
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if d, err := fabricWorkspaceInfo(ctx, f, t.WorkspaceID); err == nil {
			if t.Region == "" && d.CapacityRegion != "" {
				t.Region = armRegion(d.CapacityRegion)
			}
			if d.OneLakeEndpoints.BlobEndpoint != "" && d.OneLakeEndpoints.DfsEndpoint != "" && fabricBase == "https://api.fabric.microsoft.com/v1" {
				blob, dfs = strings.TrimSuffix(d.OneLakeEndpoints.BlobEndpoint, "/")+"/", d.OneLakeEndpoints.DfsEndpoint
			}
		}
		cancel()
	}
	conn.Account, conn.Endpoint, conn.Kind, conn.HNS = "onelake", blob, "OneLake", true
	conn.Container = t.Workspace
	if t.Item != "" {
		conn.Prefix = t.Item + "." + t.Type + "/"
	}
	// Shortcuts of the item scanned, or of every item in the workspace.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var items []fabricItem
	if t.ItemID != "" {
		items = []fabricItem{{ID: t.ItemID, Name: t.Item, Type: t.Type}}
	} else if items, err = fabricItems(ctx, f, t.WorkspaceID); err != nil {
		return err
	}
	t.Shortcuts = []fabricShortcut{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, it := range items {
		if it.Type != "Lakehouse" && it.Type != "KQLDatabase" && it.Type != "MirroredAzureDatabricksCatalog" {
			continue // the item types that hold shortcuts
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(it fabricItem) {
			defer wg.Done()
			defer func() { <-sem }()
			sc, err := fabricShortcuts(ctx, f, t.WorkspaceID, it.ID, it.Name+"."+it.Type)
			if err != nil {
				return // shortcuts unknown: the scan follows them like folders
			}
			mu.Lock()
			t.Shortcuts = append(t.Shortcuts, sc...)
			mu.Unlock()
		}(it)
	}
	wg.Wait()
	sort.Slice(t.Shortcuts, func(i, j int) bool { return t.Shortcuts[i].Path < t.Shortcuts[j].Path })
	conn.Fabric = t
	conn.client = newOneLakeClient(storageAuth(cred, a.foreign(t.Tenant)), a.workers, blob, dfs)
	conn.client.skip = map[string]bool{}
	for _, s := range t.Shortcuts {
		conn.client.skip[t.Workspace+"/"+s.Path+"/"] = true
	}
	return nil
}

// errOneLakeReadOnly refuses changes on OneLake: Fabric items own their data.
var errOneLakeReadOnly = errors.New("OneLake is read-only in Wastegate: change Fabric data from Fabric")

func readOnly(conn *connection) error {
	switch {
	case conn != nil && conn.ReadOnly:
		return errReadOnlyMode
	case conn != nil && conn.Fabric != nil:
		return errOneLakeReadOnly
	case conn != nil && conn.Anonymous:
		return errAnonReadOnly
	}
	return nil
}

var errReadOnlyMode = errors.New("Wastegate was started read-only (--read-only or WASTEGATE_READ_ONLY): nothing can be changed")

var errAnonReadOnly = errors.New("a public container opened anonymously is read-only: sign in to change it")
