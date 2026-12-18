package app

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
)

// Editing small text files in place. Blob storage can't change part of a
// blob: a save writes the whole blob again. So only small UTF-8 text files are
// editable; a save goes through only if the blob is unchanged since it was
// opened (ETag); every property, metadata item, index tag and the access tier
// are carried over; and on Data Lake accounts the file's owner, group and ACL
// are compared after the save and restored if Azure reset them.

const editMax = 25 << 20

var editExts = map[string]bool{
	"csv": true, "tsv": true, "psv": true, "tab": true, "txt": true, "json": true, "jsonl": true, "ndjson": true, "geojson": true,
	"yaml": true, "yml": true, "xml": true, "md": true, "markdown": true, "ini": true, "conf": true, "cfg": true, "sql": true,
	"toml": true, "properties": true, "env": true, "log": true,
}

// editableReason says why a blob can't be edited here, or "" if it can.
// tableMetadata says whether a blob is part of a table's own metadata: a Delta
// transaction log, or the Iceberg metadata Fabric and UniForm keep beside it.
// Editing one by hand can corrupt the table.
func tableMetadata(name string) bool {
	base := name[strings.LastIndexByte(name, '/')+1:]
	return strings.Contains("/"+name, "/_delta_log/") || base == "version-hint.text" || strings.HasSuffix(base, ".metadata.json")
}

func editableReason(name string, size int64, h http.Header) string {
	ext := extOf(name)
	switch {
	case tableMetadata(name):
		return "This is table metadata (a Delta log or Iceberg metadata): editing it by hand can corrupt the table."
	case h.Get("x-ms-blob-type") != "BlockBlob":
		return "Only block blobs can be edited; this is a " + strings.TrimSuffix(h.Get("x-ms-blob-type"), "Blob") + " blob."
	case h.Get("x-ms-access-tier") == "Archive":
		return "This blob is in the Archive tier: rehydrate it first."
	case ext == "gz":
		return "Compressed files can't be edited here."
	case !editExts[ext]:
		return "Only text files can be edited here (CSV, JSON, text, config and similar)."
	case size > editMax:
		return fmt.Sprintf("Only files up to %s can be edited here: every save writes the whole file again.", humanBytes(editMax))
	case h.Get("x-ms-lease-state") == "leased":
		return "Another process holds a lease on this blob, so it can't be written."
	case h.Get("x-ms-legal-hold") == "true" || h.Get("x-ms-immutability-policy-until-date") != "":
		return "This blob is under an immutability policy or legal hold."
	}
	return ""
}

type editDoc struct {
	Text     string `json:"text"`
	ETag     string `json:"etag"`
	BOM      bool   `json:"bom"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	Reason   string `json:"reason,omitempty"` // not editable, and why
}

func (a *app) apiEditOpen(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cont, name := q.Get("cont"), q.Get("path")
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	c := conn.client
	h, err := c.blobProps(r.Context(), cont, name)
	if err != nil {
		fail(w, 502, explain(err))
		return
	}
	doc := &editDoc{ETag: h.Get("ETag"), Modified: h.Get("Last-Modified")}
	fmt.Sscan(h.Get("Content-Length"), &doc.Size)
	if doc.Reason = editableReason(name, doc.Size, h); doc.Reason != "" {
		writeJSONResp(w, doc)
		return
	}
	data, _, rh, err := c.rangeRead(r.Context(), cont, name, 0, -1)
	if err != nil {
		fail(w, 502, explain(err))
		return
	}
	if rh.Get("ETag") != doc.ETag { // changed between the two requests
		doc.ETag = rh.Get("ETag")
	}
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		doc.BOM, data = true, data[3:]
	}
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		doc.Reason = "UTF-16 files can't be edited here yet."
	case !utf8.Valid(data):
		doc.Reason = "This file isn't valid UTF-8 text, so editing could damage it."
	case bytes.IndexByte(data, 0) >= 0:
		doc.Reason = "This file contains binary data."
	default:
		doc.Text = string(data)
	}
	writeJSONResp(w, doc)
}

type editSave struct {
	Cont     string `json:"cont"`
	Path     string `json:"path"`
	ETag     string `json:"etag"`
	Text     string `json:"text"`
	BOM      bool   `json:"bom"`
	Snapshot bool   `json:"snapshot"` // keep the current content as a snapshot first
}

type editResult struct {
	ETag     string `json:"etag"`
	Size     int64  `json:"size"`
	Snapshot string `json:"snapshot,omitempty"`
	Version  string `json:"-"` // with versioning on: the version the overwritten content stays as
	Conflict bool   `json:"conflict,omitempty"`
	Modified string `json:"modified,omitempty"`
	ACL      string `json:"acl,omitempty"` // Data Lake: "kept", "restored", or what went wrong
}

func (a *app) apiEditSave(w http.ResponseWriter, r *http.Request) {
	var req editSave
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if err := writable(conn); err != nil {
		fail(w, 403, err)
		return
	}
	// The record first: a save that couldn't be written down isn't made.
	rec := a.beginAction(conn, action{Kind: "edit", Title: "Edit " + path.Base(req.Path),
		Items: []opItem{{Cont: req.Cont, Path: req.Path, Kind: "file", Size: int64(len(req.Text))}}})
	if err := rec.ready(); err != nil {
		rec.abandon(err.Error())
		fail(w, 500, err)
		return
	}
	res, err := saveText(r.Context(), conn.client, conn.HNS, req)
	if err != nil {
		rec.abandon("Not saved: " + explain(err).Error())
		fail(w, 502, explain(err))
		return
	}
	if res.Conflict {
		rec.abandon("Not saved: the file changed after it was opened.")
	} else {
		size := res.Size
		soft := !conn.HNS && conn.Svc != nil && conn.Svc.SoftDelete && res.Version == "" && res.Snapshot == ""
		rec.setKept(res.Version != "" || res.Snapshot != "" || soft)
		rec.record(change{Cont: req.Cont, Name: req.Path, Size: size, ETag: res.ETag, Version: res.Version, Snapshot: res.Snapshot, SoftKept: soft})
		a.jobs.startWith("edit", "Saved "+path.Base(req.Path), 1, size, rec, func(ctx context.Context, j *job) error {
			j.add(1, size)
			if res.ACL != "" && res.ACL != "kept" && res.ACL != "restored" {
				j.Message = res.ACL
			}
			return nil
		})
		dir := path.Dir(req.Path)
		if dir == "." {
			dir = ""
		}
		go a.applyChange(context.Background(), treeChange{shallow: []opItem{{Cont: req.Cont, Path: dir, Kind: "folder"}}})
	}
	writeJSONResp(w, res)
}

// saveText writes a text blob again, keeping everything about it but its content.
func saveText(ctx context.Context, c *blobClient, hns bool, req editSave) (*editResult, error) {
	if tableMetadata(req.Path) { // refused before anything else, whatever the request says
		return nil, errors.New(editableReason(req.Path, 0, nil))
	}
	h, err := c.blobProps(ctx, req.Cont, req.Path)
	if err != nil {
		return nil, err
	}
	if h.Get("ETag") != req.ETag {
		return &editResult{Conflict: true, Modified: h.Get("Last-Modified")}, nil
	}
	var size int64
	fmt.Sscan(h.Get("Content-Length"), &size)
	body := []byte(req.Text)
	if req.BOM {
		body = append([]byte{0xEF, 0xBB, 0xBF}, body...)
	}
	if reason := editableReason(req.Path, int64(len(body)), h); reason != "" {
		return nil, errors.New(reason)
	}
	// Index tags would be lost by a plain write: read them to write them again.
	// Data Lake accounts don't have them.
	var tags [][2]string
	if !hns {
		if tags, err = c.blobTags(ctx, req.Cont, req.Path); err != nil && statusOf(err) != 404 {
			return nil, fmt.Errorf("couldn't read the blob's index tags, so saving would lose them: %w", err)
		}
	}
	var acl http.Header
	if hns {
		if acl, err = c.rawACL(ctx, req.Cont, req.Path); err != nil {
			return nil, fmt.Errorf("couldn't read the file's access control, so it couldn't be kept: %w", err)
		}
	}
	res := &editResult{Size: int64(len(body)), Version: h.Get("x-ms-version-id")}
	if req.Snapshot && hns {
		return nil, errors.New("Data Lake accounts can't keep snapshots, so nothing was saved")
	}
	if req.Snapshot {
		if res.Snapshot, err = c.snapshotBlob(ctx, req.Cont, req.Path, req.ETag); err != nil {
			return nil, fmt.Errorf("couldn't keep a snapshot first, so nothing was saved: %w", err)
		}
	}
	sum := md5.Sum(body)
	hdr := map[string]string{
		"x-ms-blob-type": "BlockBlob", "If-Match": req.ETag,
		"x-ms-blob-content-md5": base64.StdEncoding.EncodeToString(sum[:]),
	}
	for from, to := range map[string]string{
		"Content-Type": "x-ms-blob-content-type", "Content-Encoding": "x-ms-blob-content-encoding",
		"Content-Language": "x-ms-blob-content-language", "Content-Disposition": "x-ms-blob-content-disposition",
		"Cache-Control": "x-ms-blob-cache-control",
	} {
		if v := h.Get(from); v != "" {
			hdr[to] = v
		}
	}
	for k, v := range h {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-ms-meta-") && len(v) > 0 {
			hdr[lk] = v[0]
		}
	}
	if len(tags) > 0 {
		q := url.Values{}
		for _, t := range tags {
			q.Set(t[0], t[1])
		}
		hdr["x-ms-tags"] = q.Encode()
	}
	if t := h.Get("x-ms-access-tier"); h.Get("x-ms-access-tier-inferred") != "true" && (t == "Hot" || t == "Cool" || t == "Cold") {
		hdr["x-ms-access-tier"] = t // an explicit tier stays; an inferred one keeps following the account default
	}
	resp, err := c.putBlob(ctx, req.Cont, req.Path, body, h.Get("Content-Type"), hdr)
	if err != nil {
		var re *azcore.ResponseError
		if errors.As(err, &re) && re.StatusCode == 412 {
			return &editResult{Conflict: true}, nil
		}
		return nil, err
	}
	res.ETag = resp.Get("ETag")
	if hns {
		res.ACL = c.keepACL(ctx, req.Cont, req.Path, acl)
	}
	return res, nil
}

// putBlob writes a whole block blob in one request.
func (c *blobClient) putBlob(ctx context.Context, cont, name string, body []byte, ctype string, hdr map[string]string) (http.Header, error) {
	req, err := runtime.NewRequest(ctx, http.MethodPut, c.urlFor(c.base, cont, name, nil))
	if err != nil {
		return nil, err
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if err := req.SetBody(streaming.NopCloser(bytes.NewReader(body)), ctype); err != nil {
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

// snapshotBlob makes a read-only snapshot of a blob as it is, if it still has etag.
func (c *blobClient) snapshotBlob(ctx context.Context, cont, name, etag string) (string, error) {
	resp, err := c.do(ctx, http.MethodPut, c.urlFor(c.base, cont, name, url.Values{"comp": {"snapshot"}}), map[string]string{"If-Match": etag})
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return resp.Header.Get("x-ms-snapshot"), nil
}

// rawACL reads a Data Lake path's owner, group, permissions and ACL with object
// IDs (not names), as setAccessControl needs them.
func (c *blobClient) rawACL(ctx context.Context, cont, p string) (http.Header, error) {
	if c.dfs == "" {
		return nil, errors.New("no Data Lake endpoint")
	}
	resp, err := c.do(ctx, http.MethodHead, c.urlFor(c.dfs, cont, p, url.Values{"action": {"getAccessControl"}}), nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp.Header, nil
}

var aclHeaders = []string{"x-ms-owner", "x-ms-group", "x-ms-acl"}

func sameACL(a, b http.Header) bool {
	for _, k := range aclHeaders {
		if a.Get(k) != b.Get(k) {
			return false
		}
	}
	return true
}

// keepACL checks a Data Lake file's access control after a save and puts the
// old one back if it changed. It returns "kept", "restored", or what failed.
func (c *blobClient) keepACL(ctx context.Context, cont, p string, before http.Header) string {
	after, err := c.rawACL(ctx, cont, p)
	if err != nil {
		return "Saved, but the file's access control couldn't be checked: " + shortErr(err)
	}
	if sameACL(before, after) {
		return "kept"
	}
	hdr := map[string]string{}
	for _, k := range aclHeaders {
		if v := before.Get(k); v != "" {
			hdr[k] = v
		}
	}
	resp, err := c.do(ctx, http.MethodPatch, c.urlFor(c.dfs, cont, p, url.Values{"action": {"setAccessControl"}}), hdr)
	if err != nil {
		return fmt.Sprintf("Saved, but Azure reset the file's access control (owner %s → %s) and it couldn't be restored: %s", before.Get("x-ms-owner"), after.Get("x-ms-owner"), shortErr(err))
	}
	resp.Body.Close()
	if again, err := c.rawACL(ctx, cont, p); err == nil && sameACL(before, again) {
		return "restored"
	}
	return "Saved, but the file's access control may differ from before: check it in the Azure portal."
}

// humanBytes formats a size like the app does (binary units).
func humanBytes(n int64) string {
	f, units := float64(n), []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.0f %s", f, units[i])
}
