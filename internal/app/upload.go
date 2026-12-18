package app

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
)

// Uploads stream from the browser through this app to Azure: one request per
// file, written as 8 MiB blocks (four in flight) and committed at the end, with
// its MD5 computed on the way. A file never replaces another by accident: the
// final commit fails if the name was taken in the meantime, unless replacing
// was chosen.

const (
	uploadBlock    = 8 << 20
	uploadParallel = 4
)

// contentTypes fixes the type of common data and document files: the system's
// own table varies by machine (Windows calls a .csv an Excel file).
var contentTypes = map[string]string{
	".csv": "text/csv", ".tsv": "text/tab-separated-values", ".txt": "text/plain", ".log": "text/plain", ".md": "text/markdown",
	".json": "application/json", ".jsonl": "application/x-ndjson", ".ndjson": "application/x-ndjson", ".geojson": "application/geo+json",
	".xml": "application/xml", ".yaml": "application/yaml", ".yml": "application/yaml", ".html": "text/html", ".htm": "text/html",
	".parquet": "application/vnd.apache.parquet", ".avro": "application/avro", ".orc": "application/octet-stream",
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".svg": "image/svg+xml",
	".zip": "application/zip", ".gz": "application/gzip", ".tar": "application/x-tar", ".7z": "application/x-7z-compressed",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation", ".pbix": "application/octet-stream",
	".mp4": "video/mp4", ".mp3": "audio/mpeg", ".sql": "application/sql",
}

// uploadContentType picks a content type by extension.
func uploadContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := contentTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

// apiUploadCheck says which of the given paths already exist.
func (a *app) apiUploadCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Cont  string   `json:"cont"`
		Paths []string `json:"paths"`
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	type hit struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	var mu sync.Mutex
	var found []hit
	var firstErr error
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, p := range req.Paths {
		wg.Add(1)
		sem <- struct{}{}
		go func(p string) {
			defer wg.Done()
			defer func() { <-sem }()
			h, err := conn.client.blobProps(r.Context(), req.Cont, p)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				var n int64
				fmt.Sscan(h.Get("Content-Length"), &n)
				found = append(found, hit{p, n})
			case statusOf(err) != 404 && firstErr == nil:
				firstErr = err
			}
		}(p)
	}
	wg.Wait()
	if firstErr != nil {
		fail(w, 502, explain(firstErr))
		return
	}
	writeJSONResp(w, map[string]any{"existing": found})
}

// apiUpload writes the request body to a blob.
func (a *app) apiUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cont, name, tier := q.Get("cont"), strings.TrimPrefix(q.Get("path"), "/"), q.Get("tier")
	if cont == "" || name == "" || strings.HasSuffix(name, "/") {
		fail(w, 400, errors.New("a container and a file name are needed"))
		return
	}
	if tier != "" && tier != "Hot" && tier != "Cool" && tier != "Cold" && tier != "Archive" {
		fail(w, 400, errors.New("unknown tier "+tier))
		return
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if err := writable(conn); err != nil {
		fail(w, 403, err)
		return
	}
	replace := q.Get("replace") == "1"
	rec := a.uploadAction(conn, q.Get("batch"), cont)
	if err := rec.ready(); err != nil { // nothing is written that couldn't be undone
		fail(w, 500, err)
		return
	}
	n, etag, sum, err := uploadStream(r.Context(), conn.client, cont, name, r.Body, r.ContentLength, tier, replace)
	if err == nil {
		rec.record(change{Cont: cont, Name: name, Size: n, ETag: etag, MD5: sum, Replaced: replace, To: tier})
	}
	if err != nil {
		var re *azcore.ResponseError
		if errors.As(err, &re) && (re.StatusCode == 409 || re.StatusCode == 412) {
			writeJSONResp(w, map[string]any{"exists": true})
			return
		}
		fail(w, 502, explain(err))
		return
	}
	writeJSONResp(w, map[string]any{"ok": true, "size": n})
}

// apiUploadDone records a finished batch in Activity and lists the folders it
// touched again, so the tree shows exact sizes.
func (a *app) apiUploadDone(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Batch   string   `json:"batch"`
		Cont    string   `json:"cont"`
		Folder  string   `json:"folder"`
		Files   int64    `json:"files"`
		Bytes   int64    `json:"bytes"`
		Failed  int64    `json:"failed"`
		Skipped int64    `json:"skipped"`
		Errors  []string `json:"errors"`
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	title := fmt.Sprintf("Uploaded %d %s to %s", req.Files, plural(req.Files, "file", "files"), strings.TrimSuffix(req.Cont+"/"+req.Folder, "/"))
	a.mu.Lock()
	rec := a.uploads[req.Batch]
	delete(a.uploads, req.Batch)
	a.mu.Unlock()
	if rec != nil {
		rec.setTitle(title)
	}
	a.jobs.startWith("upload", title, req.Files+req.Failed+req.Skipped, req.Bytes, rec, func(ctx context.Context, j *job) error {
		j.add(req.Files, req.Bytes)
		j.mu.Lock()
		j.Failed, j.Skipped = req.Failed, req.Skipped
		if len(req.Errors) > 10 {
			req.Errors = req.Errors[:10]
		}
		j.Errors = append(j.Errors, req.Errors...)
		j.mu.Unlock()
		return nil
	})
	go a.applyChange(context.Background(), treeChange{deep: []opItem{{Cont: req.Cont, Path: strings.Trim(req.Folder, "/"), Kind: "folder"}}})
	writeJSONResp(w, map[string]bool{"ok": true})
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// uploadAction is the action-log entry of an upload batch, begun by its first file.
func (a *app) uploadAction(conn *connection, batch, cont string) *actionRec {
	if batch == "" {
		batch = "-"
	}
	a.uploadMu.Lock()
	defer a.uploadMu.Unlock()
	a.mu.RLock()
	rec := a.uploads[batch]
	a.mu.RUnlock()
	if rec == nil {
		rec = a.beginAction(conn, action{Kind: "upload", Title: "Upload to " + cont})
		a.mu.Lock()
		a.uploads[batch] = rec
		a.mu.Unlock()
	}
	return rec
}

// uploadStream writes r to a block blob and returns its size, ETag and
// Content-MD5. Small bodies go in one Put Blob; bigger ones as blocks, committed
// with Put Block List.
func uploadStream(ctx context.Context, c *blobClient, cont, name string, r io.Reader, size int64, tier string, replace bool) (int64, string, string, error) {
	hdr := map[string]string{"x-ms-blob-content-type": uploadContentType(name)}
	if tier != "" {
		hdr["x-ms-access-tier"] = tier
	}
	if !replace {
		hdr["If-None-Match"] = "*"
	}
	sum := md5.New()
	first := make([]byte, uploadBlock)
	n, err := io.ReadFull(r, first)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return 0, "", "", err
	}
	first = first[:n]
	if n < uploadBlock { // the whole file fits in one request
		if size >= 0 && int64(n) != size { // a body cut short reads as a smaller file
			return int64(n), "", "", fmt.Errorf("got %d of %d bytes: the upload was cut short", n, size)
		}
		sum.Write(first)
		hdr["x-ms-blob-type"] = "BlockBlob"
		hdr["x-ms-blob-content-md5"] = base64.StdEncoding.EncodeToString(sum.Sum(nil))
		h, err := c.putBlob(ctx, cont, name, first, hdr["x-ms-blob-content-type"], hdr)
		if err != nil {
			return int64(n), "", "", err
		}
		return int64(n), h.Get("ETag"), hdr["x-ms-blob-content-md5"], nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	type block struct {
		id   string
		data []byte
	}
	work := make(chan block)
	var wg sync.WaitGroup
	for i := 0; i < uploadParallel; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range work {
				if err := c.putBlock(ctx, cont, name, b.id, b.data); err != nil {
					cancel(err)
				}
			}
		}()
	}
	var ids []string
	total := int64(0)
	buf := first
	for idx := 0; ; idx++ {
		if len(buf) > 0 {
			sum.Write(buf)
			total += int64(len(buf))
			var raw [8]byte
			binary.BigEndian.PutUint64(raw[:], uint64(idx))
			id := base64.StdEncoding.EncodeToString(raw[:]) // same length for every block, as Azure requires
			ids = append(ids, id)
			select {
			case work <- block{id, buf}:
			case <-ctx.Done():
			}
		}
		if ctx.Err() != nil || len(buf) < uploadBlock {
			break
		}
		buf = make([]byte, uploadBlock)
		m, err := io.ReadFull(r, buf)
		buf = buf[:m]
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			cancel(err)
			break
		}
		if m == 0 {
			break
		}
	}
	close(work)
	wg.Wait()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return total, "", "", cause
	}
	if size >= 0 && total != size {
		return total, "", "", fmt.Errorf("got %d of %d bytes: the upload was cut short", total, size)
	}
	hdr["x-ms-blob-content-md5"] = base64.StdEncoding.EncodeToString(sum.Sum(nil))
	h, err := c.putBlockList(ctx, cont, name, ids, hdr)
	if err != nil {
		return total, "", "", err
	}
	return total, h.Get("ETag"), hdr["x-ms-blob-content-md5"], nil
}

func (c *blobClient) putBlock(ctx context.Context, cont, name, id string, data []byte) error {
	sum := md5.Sum(data)
	u := c.urlFor(c.base, cont, name, url.Values{"comp": {"block"}, "blockid": {id}})
	req, err := runtime.NewRequest(ctx, http.MethodPut, u)
	if err != nil {
		return err
	}
	if err := req.SetBody(streaming.NopCloser(bytes.NewReader(data)), "application/octet-stream"); err != nil {
		return err
	}
	req.Raw().Header.Set("x-ms-version", apiVersion)
	req.Raw().Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:])) // Azure checks each block on arrival
	resp, err := c.pl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return runtime.NewResponseError(resp)
	}
	return nil
}

func (c *blobClient) putBlockList(ctx context.Context, cont, name string, ids []string, hdr map[string]string) (http.Header, error) {
	type blockList struct {
		XMLName xml.Name `xml:"BlockList"`
		Latest  []string `xml:"Latest"`
	}
	body, err := xml.Marshal(blockList{Latest: ids})
	if err != nil {
		return nil, err
	}
	body = append([]byte(xml.Header), body...)
	u := c.urlFor(c.base, cont, name, url.Values{"comp": {"blocklist"}})
	req, err := runtime.NewRequest(ctx, http.MethodPut, u)
	if err != nil {
		return nil, err
	}
	if err := req.SetBody(streaming.NopCloser(bytes.NewReader(body)), "application/xml"); err != nil {
		return nil, err
	}
	req.Raw().Header.Set("x-ms-version", apiVersion)
	for k, v := range hdr {
		req.Raw().Header.Set(k, v)
	}
	resp, err := c.pl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, runtime.NewResponseError(resp)
	}
	return resp.Header, nil
}
