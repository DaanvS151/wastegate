package app

// A thin Blob Storage client with only the calls wastegate needs. It rides on
// azcore's pipeline for retries, throttling back-off and Entra ID tokens.

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/DaanvS151/wastegate/internal/limiter"
)

const apiVersion = "2023-11-03"

type blobClient struct {
	pl      runtime.Pipeline
	account string
	base    string // blob service URL, ends in "/"
	dfs     string // Data Lake (dfs) service URL, "" when unknown
	sas     string // SAS query string without "?"
	readers sync.Pool

	// noVersions is set when the account refuses to list versions (Data Lake
	// accounts do): listings then go on without them.
	noVersions atomic.Bool
	lim        *limiter.Limiter // listings in flight, adapted to how busy Azure says it is

	oneLake bool            // Microsoft Fabric OneLake: folders list through DFS
	skip    map[string]bool // container/prefix/ of folders not to list (OneLake shortcuts)

	// skew is Azure's clock minus this PC's, in milliseconds, from responses'
	// Date. Date is in whole seconds and stamped before the response arrives,
	// so each reading errs early; the latest of them is kept (until the PC's
	// clock jumps), and times converted with it are never later than Azure's.
	skew      atomic.Int64
	clockSeen atomic.Bool
}

// noteClock takes a reading of Azure's clock from a response's Date.
func (c *blobClient) noteClock(date string) {
	t, err := http.ParseTime(date)
	if err != nil {
		return
	}
	s := time.Until(t).Milliseconds()
	if old := c.skew.Load(); !c.clockSeen.Load() || s > old || s < old-5000 {
		c.skew.Store(s)
		c.clockSeen.Store(true)
	}
}

// dateSink, carried in a request's context, keeps the earliest Date Azure
// answered with: when a listing began, on Azure's own clock. Converting this
// PC's clock instead can be a second off (Date has whole seconds), enough to
// make a blob written just before the listing look newer than it.
type dateSink struct {
	mu    sync.Mutex
	first time.Time
}

type dateSinkKey struct{}

func (s *dateSink) note(date string) {
	t, err := http.ParseTime(date)
	if err != nil {
		return
	}
	s.mu.Lock()
	if s.first.IsZero() || t.Before(s.first) {
		s.first = t
	}
	s.mu.Unlock()
}

func (s *dateSink) earliest() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.first
}

// azureTime converts a time on this PC's clock to Azure's.
func (c *blobClient) azureTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Add(time.Duration(c.skew.Load()) * time.Millisecond)
}

// retryDelay is the first wait before a request is tried again; walkRetry is
// the unit of the longer waits before a folder's page is listed again. Tests
// shorten both.
var (
	retryDelay = 500 * time.Millisecond
	walkRetry  = time.Second
)

// withoutVersions drops "versions" from an include list.
func withoutVersions(include string) string {
	var keep []string
	for _, p := range strings.Split(include, ",") {
		if p != "" && p != "versions" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, ",")
}

// transient says whether a listing error is worth trying again: network
// failures, throttling and server errors, not refusals.
func transient(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, listing.ErrTokenTooLong) {
		return false
	}
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		return re.StatusCode == 408 || re.StatusCode == 429 || re.StatusCode >= 500
	}
	return true
}

func newBlobClient(account, base, sas string, auth policy.Policy, jobs int) *blobClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = jobs * 2
	tr.MaxIdleConnsPerHost = jobs * 2
	tr.ResponseHeaderTimeout = 2 * time.Minute
	lim := limiter.New(jobs)
	perRetry := []policy.Policy{lim.Policy()}
	if auth != nil {
		perRetry = append(perRetry, auth)
	}
	opts := &azcore.ClientOptions{
		Transport: &http.Client{Transport: tr},
		Retry: policy.RetryOptions{
			MaxRetries: 6, TryTimeout: 5 * time.Minute,
			RetryDelay: retryDelay, MaxRetryDelay: 30 * time.Second,
		},
		Telemetry: policy.TelemetryOptions{ApplicationID: "wastegate/" + version},
	}
	c := &blobClient{
		pl:      runtime.NewPipeline("wastegate", version, runtime.PipelineOptions{PerRetry: perRetry}, opts),
		account: account,
		base:    strings.TrimSuffix(base, "/") + "/",
		sas:     strings.TrimPrefix(sas, "?"),
		lim:     lim,
	}
	if u, err := url.Parse(c.base); err == nil && strings.Contains(u.Host, ".blob.") {
		c.dfs = u.Scheme + "://" + strings.Replace(u.Host, ".blob.", ".dfs.", 1) + "/"
	}
	c.readers.New = func() any { return bufio.NewReaderSize(nil, 64<<10) }
	return c
}

// escapeName escapes a blob name for a URL path, keeping its slashes.
func escapeName(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func (c *blobClient) urlFor(base, cont, name string, q url.Values) string {
	u := base + url.PathEscape(cont)
	if name != "" {
		u += "/" + escapeName(name)
	}
	qs := q.Encode()
	if c.sas != "" {
		if qs != "" {
			qs += "&"
		}
		qs += c.sas
	}
	if qs != "" {
		u += "?" + qs
	}
	return u
}

// BlobURL is the blob's address without any SAS token.
func (c *blobClient) BlobURL(cont, name string) string {
	u := c.base + url.PathEscape(cont)
	if name != "" {
		u += "/" + escapeName(name)
	}
	return u
}

// do sends a request and returns the response for a 2xx status, otherwise an
// *azcore.ResponseError. The caller closes the body.
func (c *blobClient) do(ctx context.Context, method, u string, hdr map[string]string) (*http.Response, error) {
	req, err := runtime.NewRequest(ctx, method, u)
	if err != nil {
		return nil, err
	}
	req.Raw().Header.Set("x-ms-version", apiVersion)
	for k, v := range hdr {
		req.Raw().Header.Set(k, v)
	}
	runtime.SkipBodyDownload(req)
	resp, err := c.pl.Do(req)
	if err != nil {
		return nil, err
	}
	c.noteClock(resp.Header.Get("Date"))
	if s, _ := ctx.Value(dateSinkKey{}).(*dateSink); s != nil {
		s.note(resp.Header.Get("Date"))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		return nil, runtime.NewResponseError(resp)
	}
	return resp, nil
}

func (c *blobClient) getXML(ctx context.Context, u string, into any) error {
	resp, err := c.do(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return xml.NewDecoder(resp.Body).Decode(into)
}

func statusOf(err error) int {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		return re.StatusCode
	}
	return 0
}

// ---------- listing ----------

type containerPage struct {
	Names      []string `xml:"Containers>Container>Name"`
	NextMarker string   `xml:"NextMarker"`
}

func (c *blobClient) listContainers(ctx context.Context, marker string) (*containerPage, error) {
	q := url.Values{"comp": {"list"}}
	if marker != "" {
		q.Set("marker", marker)
	}
	var p containerPage
	u := c.base + "?" + q.Encode()
	if c.sas != "" {
		u += "&" + c.sas
	}
	return &p, c.getXML(ctx, u, &p)
}

// listBlobs returns one page of blobs under prefix: with delim, only the blobs
// directly in that folder plus its sub-folders. A connection that breaks while
// the body streams in is retried here; the pipeline retries everything else.
func (c *blobClient) listBlobs(ctx context.Context, cont, prefix, marker, include string, delim bool) (*listing.Page, error) {
	if c.oneLake {
		if !delim {
			return &listing.Page{}, nil // no versions or snapshots in OneLake
		}
		return c.listDFS(ctx, cont, prefix, marker)
	}
	q := url.Values{"restype": {"container"}, "comp": {"list"}, "maxresults": {"5000"}}
	if delim {
		q.Set("delimiter", "/")
	}
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	if marker != "" {
		q.Set("marker", marker)
	}
	if c.noVersions.Load() {
		include = withoutVersions(include)
	}
	if include != "" {
		q.Set("include", include)
	}
	u := c.urlFor(c.base, cont, "", q)
	var err error
	for try := 0; try < 3; try++ {
		var p *listing.Page
		if p, err = c.listPage(ctx, u); err == nil { // err is the loop's: the last one is returned
			return p, nil
		}
		var re *azcore.ResponseError
		if errors.As(err, &re) {
			if re.StatusCode == 400 && strings.Contains(include, "versions") {
				c.noVersions.Store(true) // e.g. a Data Lake account: list the rest
				return c.listBlobs(ctx, cont, prefix, marker, include, delim)
			}
			return nil, err
		}
		if ctx.Err() != nil || errors.Is(err, listing.ErrTokenTooLong) {
			return nil, err
		}
	}
	return nil, err
}

// listTimeout bounds one attempt at a list page, request and body: a page
// normally comes in a second, and a connection that goes silent must not hold
// a folder for the pipeline's minutes-long limit meant for big downloads.
var listTimeout = 90 * time.Second

func (c *blobClient) listPage(ctx context.Context, u string) (*listing.Page, error) {
	actx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	resp, err := c.do(actx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	br := c.readers.Get().(*bufio.Reader)
	br.Reset(resp.Body)
	p := &listing.Page{Blobs: make([]listing.Blob, 0, 64)}
	err = listing.Parse(br, p)
	br.Reset(nil)
	c.readers.Put(br)
	if err != nil && ctx.Err() == nil && actx.Err() != nil {
		err = fmt.Errorf("listing timed out after %s: %w", listTimeout, errListTimeout)
	}
	return p, err
}

var errListTimeout = errors.New("list page timed out")

type walkTask struct {
	cont, prefix string
	v            any
	root         bool
}

type walkFns struct {
	child func(parent *walkTask, prefix string) *walkTask // nil: same v as the parent
	page  func(t *walkTask, p *listing.Page)
	fail  func(t *walkTask, err error)
}

// walk lists every folder under the roots, up to workers listings at a time.
// fns.page runs concurrently, but never twice at once for the same task.
func (c *blobClient) walk(ctx context.Context, include string, workers int, roots []*walkTask, fns walkFns, reqs *atomic.Int64) {
	q := newWorkQueue()
	for _, r := range roots {
		q.push(r)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := q.pop(); t != nil; t = q.pop() {
				if ctx.Err() == nil {
					c.walkOne(ctx, include, t, q, fns, reqs)
				}
				q.done()
			}
		}()
	}
	wg.Wait()
}

// listLimited lists one page, holding a slot of the adaptive limiter while it does.
func (c *blobClient) listLimited(ctx context.Context, cont, prefix, marker, include string) (*listing.Page, error) {
	if !c.lim.Acquire(ctx) {
		return nil, context.Cause(ctx)
	}
	defer c.lim.Release()
	return c.listBlobs(ctx, cont, prefix, marker, include, true)
}

func (c *blobClient) walkOne(ctx context.Context, include string, t *walkTask, q *workQueue, fns walkFns, reqs *atomic.Int64) {
	// Listed with deleted items, a Data Lake folder that was deleted and made
	// again under the same name comes back twice: the live folder and the
	// soft-deleted one. Only the live one can be listed, so walk each name once.
	seen := map[string]bool{}
	for marker := ""; ; {
		page, err := c.listLimited(ctx, t.cont, t.prefix, marker, include)
		// A long scan meets dropped connections and throttling: wait and list
		// the same page again rather than leave the folder half-counted.
		for try := 1; err != nil && try <= 5 && transient(err) && ctx.Err() == nil; try++ {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(try*try) * walkRetry):
			}
			page, err = c.listLimited(ctx, t.cont, t.prefix, marker, include)
		}
		if err != nil {
			if ctx.Err() == nil && fns.fail != nil {
				fns.fail(t, err)
			}
			return
		}
		if reqs != nil {
			reqs.Add(1)
		}
		for _, p := range page.Prefixes {
			if p == t.prefix || seen[p] { // a blob named exactly like the folder ("a/" under "a/"), or named twice
				continue
			}
			seen[p] = true
			if c.skip[t.cont+"/"+p] { // a shortcut: shown as a folder, its target not listed
				if fns.child != nil {
					fns.child(t, p)
				}
				continue
			}
			var child *walkTask
			if fns.child != nil {
				child = fns.child(t, p)
			} else {
				child = &walkTask{cont: t.cont, prefix: p, v: t.v}
			}
			if child != nil {
				q.push(child)
			}
		}
		if fns.page != nil {
			fns.page(t, page)
		}
		if page.NextMarker == "" {
			return
		}
		marker = page.NextMarker
	}
}

// workQueue is an unbounded FIFO. pending counts queued plus running tasks; when
// it reaches zero no task can add more work, so every waiting worker is released.
type workQueue struct {
	mu      sync.Mutex
	cond    *sync.Cond
	items   []*walkTask
	head    int
	pending int
}

func newWorkQueue() *workQueue {
	q := &workQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *workQueue) push(t *walkTask) {
	q.mu.Lock()
	q.items = append(q.items, t)
	q.pending++
	q.mu.Unlock()
	q.cond.Signal()
}

func (q *workQueue) pop() *walkTask {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.head == len(q.items) {
		if q.pending == 0 {
			return nil
		}
		q.cond.Wait()
	}
	t := q.items[q.head]
	q.items[q.head] = nil
	q.head++
	if q.head >= 4096 && q.head*2 >= len(q.items) {
		q.items = append([]*walkTask(nil), q.items[q.head:]...)
		q.head = 0
	}
	return t
}

func (q *workQueue) done() {
	q.mu.Lock()
	q.pending--
	if q.pending == 0 {
		q.cond.Broadcast()
	}
	q.mu.Unlock()
}

// ---------- details ----------

func (c *blobClient) blobProps(ctx context.Context, cont, name string) (http.Header, error) {
	resp, err := c.do(ctx, http.MethodHead, c.urlFor(c.base, cont, name, nil), nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp.Header, nil
}

func (c *blobClient) blobTags(ctx context.Context, cont, name string) ([][2]string, error) {
	var t struct {
		Tags []struct {
			Key   string `xml:"Key"`
			Value string `xml:"Value"`
		} `xml:"TagSet>Tag"`
	}
	if err := c.getXML(ctx, c.urlFor(c.base, cont, name, url.Values{"comp": {"tags"}}), &t); err != nil {
		return nil, err
	}
	out := make([][2]string, len(t.Tags))
	for i, kv := range t.Tags {
		out[i] = [2]string{kv.Key, kv.Value}
	}
	return out, nil
}

func (c *blobClient) blockList(ctx context.Context, cont, name string) (count int, min, max int64, err error) {
	var bl struct {
		Sizes []int64 `xml:"CommittedBlocks>Block>Size"`
	}
	err = c.getXML(ctx, c.urlFor(c.base, cont, name, url.Values{"comp": {"blocklist"}, "blocklisttype": {"committed"}}), &bl)
	if err != nil {
		return 0, 0, 0, err
	}
	for i, s := range bl.Sizes {
		if i == 0 || s < min {
			min = s
		}
		if s > max {
			max = s
		}
	}
	return len(bl.Sizes), min, max, nil
}

// versions lists the versions, snapshots and soft-deleted copies of one blob.
func (c *blobClient) versions(ctx context.Context, cont, name string) ([]listing.Blob, error) {
	var out []listing.Blob
	for marker := ""; ; {
		p, err := c.listBlobs(ctx, cont, name, marker, "versions,snapshots,deleted", false)
		if err != nil {
			return nil, err
		}
		for _, b := range p.Blobs {
			if b.Name == name {
				out = append(out, b)
			}
		}
		if p.NextMarker == "" || len(out) > 500 {
			return out, nil
		}
		marker = p.NextMarker
	}
}

func (c *blobClient) containerProps(ctx context.Context, cont string) (http.Header, error) {
	resp, err := c.do(ctx, http.MethodGet, c.urlFor(c.base, cont, "", url.Values{"restype": {"container"}}), nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp.Header, nil
}

func (c *blobClient) accountInfo(ctx context.Context) (http.Header, error) {
	u := c.base + "?restype=account&comp=properties"
	if c.sas != "" {
		u += "&" + c.sas
	}
	resp, err := c.do(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp.Header, nil
}

type serviceProps struct {
	DeleteRetention struct {
		Enabled bool `xml:"Enabled"`
		Days    int  `xml:"Days"`
	} `xml:"DeleteRetentionPolicy"`
	StaticWebsite struct {
		Enabled bool `xml:"Enabled"`
	} `xml:"StaticWebsite"`
	DefaultVersion string `xml:"DefaultServiceVersion"`
}

func (c *blobClient) serviceProps(ctx context.Context) (*serviceProps, error) {
	u := c.base + "?restype=service&comp=properties"
	if c.sas != "" {
		u += "&" + c.sas
	}
	var p serviceProps
	return &p, c.getXML(ctx, u, &p)
}

// accessControl reads owner, group and ACL of a path in a hierarchical-namespace account.
func (c *blobClient) accessControl(ctx context.Context, cont, path string) (http.Header, error) {
	if c.dfs == "" {
		return nil, errors.New("no Data Lake endpoint")
	}
	resp, err := c.do(ctx, http.MethodHead, c.urlFor(c.dfs, cont, path, url.Values{"action": {"getAccessControl"}, "upn": {"true"}}), nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp.Header, nil
}

// ---------- changes ----------

// deleteBlobID deletes a blob with its snapshots; with ifMatch, only while its
// ETag is that. gone says it was there to delete; deletionID is what a Data Lake
// account with soft delete answers, to restore it by (empty elsewhere).
//
// With since, the blob is deleted only if it hasn't changed after that time
// (the scan the delete was reviewed on): Azure answers 412 otherwise.
func (c *blobClient) deleteBlobID(ctx context.Context, cont, name, ifMatch string, since time.Time) (deletionID string, gone bool, err error) {
	hdr := map[string]string{"x-ms-delete-snapshots": "include"}
	if ifMatch != "" {
		hdr["If-Match"] = ifMatch
	}
	if !since.IsZero() {
		hdr["If-Unmodified-Since"] = since.UTC().Format(http.TimeFormat)
	}
	resp, err := c.do(ctx, http.MethodDelete, c.urlFor(c.base, cont, name, nil), hdr)
	switch s := statusOf(err); {
	case s == 404:
		return "", false, nil // already gone
	case s == 400 || s == 409: // e.g. snapshots unsupported here: retry plainly
		delete(hdr, "x-ms-delete-snapshots")
		resp, err = c.do(ctx, http.MethodDelete, c.urlFor(c.base, cont, name, nil), hdr)
		if statusOf(err) == 404 {
			return "", false, nil
		}
	}
	if err != nil {
		return "", false, err
	}
	resp.Body.Close()
	return resp.Header.Get("x-ms-deletion-id"), true, nil
}

// deleteDir removes a directory and everything in it, in a hierarchical-namespace
// account, and returns the deletion ID to restore it by when soft delete is on.
func (c *blobClient) deleteDir(ctx context.Context, cont, path string) (string, error) {
	if c.dfs == "" {
		return "", errors.New("no Data Lake endpoint")
	}
	id := ""
	for cont2 := ""; ; {
		q := url.Values{"recursive": {"true"}}
		if cont2 != "" {
			q.Set("continuation", cont2)
		}
		resp, err := c.do(ctx, http.MethodDelete, c.urlFor(c.dfs, cont, path, q), nil)
		if statusOf(err) == 404 {
			return id, nil
		}
		if err != nil {
			return id, err
		}
		resp.Body.Close()
		if d := resp.Header.Get("x-ms-deletion-id"); d != "" {
			id = d
		}
		if cont2 = resp.Header.Get("x-ms-continuation"); cont2 == "" {
			return id, nil
		}
	}
}

// deleteEmptyDir removes a Data Lake directory only if it is empty: Azure refuses
// a non-recursive delete of one that isn't (gone false, no error).
func (c *blobClient) deleteEmptyDir(ctx context.Context, cont, path string) (deletionID string, gone bool, err error) {
	if c.dfs == "" {
		return "", false, errors.New("no Data Lake endpoint")
	}
	resp, err := c.do(ctx, http.MethodDelete, c.urlFor(c.dfs, cont, path, url.Values{"recursive": {"false"}}), nil)
	switch statusOf(err) {
	case 0:
		resp.Body.Close()
		return resp.Header.Get("x-ms-deletion-id"), true, nil
	case 404, 409:
		return "", false, nil
	}
	return "", false, err
}

func (c *blobClient) deleteContainer(ctx context.Context, cont string) error {
	resp, err := c.do(ctx, http.MethodDelete, c.urlFor(c.base, cont, "", url.Values{"restype": {"container"}}), nil)
	if statusOf(err) == 404 {
		return nil
	}
	if err == nil {
		resp.Body.Close()
	}
	return err
}

// ---------- restoring ----------

// undeleteBlob restores a soft-deleted blob and its soft-deleted snapshots. With
// versioning on, Azure answers OK but brings no blob back: see restoreVersion.
func (c *blobClient) undeleteBlob(ctx context.Context, cont, name string) error {
	return c.put(ctx, c.urlFor(c.base, cont, name, url.Values{"comp": {"undelete"}}), nil)
}

// undeletePath restores a soft-deleted Data Lake file or folder (with all it
// held) by the deletion ID its delete answered.
func (c *blobClient) undeletePath(ctx context.Context, cont, name, deletionID string) error {
	return c.put(ctx, c.urlFor(c.base, cont, name, url.Values{"comp": {"undelete"}}),
		map[string]string{"x-ms-undelete-source": escapeName(name) + "?deletionid=" + url.QueryEscape(deletionID)})
}

type deletedPath struct {
	Name       string `xml:"Name"`
	DeletionID string `xml:"DeletionId"`
	Deleted    string `xml:"Properties>DeletedTime"`
}

// deletedPaths lists the soft-deleted paths of a Data Lake container under prefix.
func (c *blobClient) deletedPaths(ctx context.Context, cont, prefix string) ([]deletedPath, error) {
	var out []deletedPath
	for marker := ""; ; {
		q := url.Values{"restype": {"container"}, "comp": {"list"}, "showonly": {"deleted"}, "prefix": {prefix}}
		if marker != "" {
			q.Set("marker", marker)
		}
		var p struct {
			Paths []deletedPath `xml:"Blobs>Blob"`
			Next  string        `xml:"NextMarker"`
		}
		if err := c.getXML(ctx, c.urlFor(c.base, cont, "", q), &p); err != nil {
			return nil, err
		}
		out = append(out, p.Paths...)
		if marker = p.Next; marker == "" || len(out) > 10000 {
			return out, nil
		}
	}
}

// restoreVersion makes a previous version the blob again: how a deleted blob
// comes back when versioning is on.
func (c *blobClient) restoreVersion(ctx context.Context, cont, name, versionID string) error {
	return c.put(ctx, c.urlFor(c.base, cont, name, nil), map[string]string{
		"x-ms-copy-source": c.urlFor(c.base, cont, name, url.Values{"versionid": {versionID}})})
}

// deletedContainer returns the version of the newest soft-deleted container of
// that name, or "" when there is none.
func (c *blobClient) deletedContainer(ctx context.Context, name string) (string, error) {
	q := url.Values{"comp": {"list"}, "include": {"deleted"}, "prefix": {name}}
	u := c.base + "?" + q.Encode()
	if c.sas != "" {
		u += "&" + c.sas
	}
	var p struct {
		Containers []struct {
			Name    string `xml:"Name"`
			Deleted bool   `xml:"Deleted"`
			Version string `xml:"Version"`
			When    string `xml:"Properties>DeletedTime"`
		} `xml:"Containers>Container"`
	}
	if err := c.getXML(ctx, u, &p); err != nil {
		return "", err
	}
	best, when := "", time.Time{}
	for _, ct := range p.Containers {
		if ct.Name != name || !ct.Deleted {
			continue
		}
		t, _ := http.ParseTime(ct.When)
		if best == "" || t.After(when) {
			best, when = ct.Version, t
		}
	}
	return best, nil
}

// restoreContainer brings a soft-deleted container back under its own name.
// Azure refuses for about half a minute after the delete, so it tries again for
// up to two minutes.
func (c *blobClient) restoreContainer(ctx context.Context, name, version string) error {
	u := c.urlFor(c.base, name, "", url.Values{"restype": {"container"}, "comp": {"undelete"}})
	hdr := map[string]string{"x-ms-deleted-container-name": name, "x-ms-deleted-container-version": version}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		err := c.put(ctx, u, hdr)
		var re *azcore.ResponseError
		if err == nil || !errors.As(err, &re) || re.ErrorCode != "ContainerBeingDeleted" || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// readAt reads a whole snapshot or version of a blob (q: snapshot= or versionid=).
func (c *blobClient) readAt(ctx context.Context, cont, name string, q url.Values, limit int64) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, c.urlFor(c.base, cont, name, q), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("larger than %s", humanBytes(limit))
	}
	return b, err
}

func (c *blobClient) put(ctx context.Context, u string, hdr map[string]string) error {
	resp, err := c.do(ctx, http.MethodPut, u, hdr)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (c *blobClient) setTier(ctx context.Context, cont, name, tier, priority string) error {
	h := map[string]string{"x-ms-access-tier": tier}
	if priority != "" {
		h["x-ms-rehydrate-priority"] = priority
	}
	resp, err := c.do(ctx, http.MethodPut, c.urlFor(c.base, cont, name, url.Values{"comp": {"tier"}}), h)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// openBlob streams a blob. The reader resumes with a range request when the
// connection breaks, up to three times, and only from the same blob: if it
// changed in between, the read fails rather than join two versions.
func (c *blobClient) openBlob(ctx context.Context, cont, name string) (*blobReader, error) {
	r := &blobReader{c: c, ctx: ctx, cont: cont, name: name, size: -1}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

type blobReader struct {
	c          *blobClient
	ctx        context.Context
	cont, name string
	size, off  int64
	modified   time.Time
	etag       string // the blob as first opened: a resumed read continues only this one
	body       io.ReadCloser
	tries      int
}

// errBlobChanged: the blob changed while it was read, so the rest of it would
// come from another version.
var errBlobChanged = errors.New("the blob changed while it was being read; read it again")

func (r *blobReader) open() error {
	var h map[string]string
	if r.off > 0 {
		h = map[string]string{"x-ms-range": "bytes=" + strconv.FormatInt(r.off, 10) + "-", "If-Match": r.etag}
	}
	resp, err := r.c.do(r.ctx, http.MethodGet, r.c.urlFor(r.c.base, r.cont, r.name, nil), h)
	if err != nil {
		if r.off > 0 && statusOf(err) == http.StatusPreconditionFailed {
			return errBlobChanged
		}
		return err
	}
	if r.off > 0 && resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return fmt.Errorf("the read couldn't resume where it broke off (HTTP %d)", resp.StatusCode)
	}
	if r.size < 0 {
		r.size, r.etag = resp.ContentLength, resp.Header.Get("ETag")
		if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
			r.modified = t
		}
	}
	r.body = resp.Body
	return nil
}

func (r *blobReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.off += int64(n)
	// Resumed only with the blob's ETag, which keeps the rest to the same version.
	if err != nil && err != io.EOF && r.off < r.size && r.etag != "" && r.tries < 3 && r.ctx.Err() == nil {
		r.body.Close()
		r.tries++
		if oerr := r.open(); oerr != nil {
			if errors.Is(oerr, errBlobChanged) {
				return n, oerr
			}
			return n, err
		}
		if n > 0 {
			return n, nil
		}
		return r.Read(p)
	}
	return n, err
}

func (r *blobReader) Close() error { return r.body.Close() }

// ---------- shared key ----------

// sharedKeyPolicy signs each try with the account key (Shared Key authorization).
type sharedKeyPolicy struct {
	account string
	key     []byte
}

func newSharedKeyPolicy(account, key string) (*sharedKeyPolicy, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil {
		return nil, fmt.Errorf("account key is not valid base64: %w", err)
	}
	return &sharedKeyPolicy{account: account, key: k}, nil
}

func (p *sharedKeyPolicy) Do(req *policy.Request) (*http.Response, error) {
	raw := req.Raw()
	raw.Header.Set("x-ms-date", time.Now().UTC().Format(http.TimeFormat))
	raw.Header.Set("Authorization", "SharedKey "+p.account+":"+p.sign(raw))
	return req.Next()
}

func (p *sharedKeyPolicy) sign(r *http.Request) string {
	h := r.Header
	contentLength := h.Get("Content-Length")
	if contentLength == "0" {
		contentLength = ""
	}
	var sb strings.Builder
	sb.WriteString(r.Method + "\n")
	for _, v := range []string{
		h.Get("Content-Encoding"), h.Get("Content-Language"), contentLength, h.Get("Content-MD5"),
		h.Get("Content-Type"), "", // Date: x-ms-date is used instead
		h.Get("If-Modified-Since"), h.Get("If-Match"), h.Get("If-None-Match"), h.Get("If-Unmodified-Since"), h.Get("Range"),
	} {
		sb.WriteString(v + "\n")
	}
	var ms []string
	for k := range h {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-ms-") {
			ms = append(ms, lk)
		}
	}
	slices.Sort(ms)
	for _, k := range ms {
		sb.WriteString(k + ":" + strings.TrimSpace(h.Get(k)) + "\n")
	}
	sb.WriteString("/" + p.account + r.URL.EscapedPath())
	if r.URL.EscapedPath() == "" {
		sb.WriteString("/")
	}
	q := r.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	for _, k := range keys {
		vals := slices.Clone(q[k])
		slices.Sort(vals)
		sb.WriteString("\n" + strings.ToLower(k) + ":" + strings.Join(vals, ","))
	}
	mac := hmac.New(sha256.New, p.key)
	mac.Write([]byte(sb.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
