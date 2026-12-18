package app

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	azruntime "github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

// ============================================================ fake Blob service

type fakeBlob struct {
	name, tier, btype, ctype string
	size                     int64
	mod, created             time.Time
	accessed                 time.Time // last access tracking's time, when set
	md5                      []byte
	meta, tags               map[string]string
	// What listings hide unless asked: a version (current or not), a snapshot,
	// a soft-deleted item.
	version, snapshot string
	current, deleted  bool
	data              []byte // fixed content; otherwise content() makes it up
	etag              int    // bumped on every write
	snapshots         int    // snapshots taken
	did               string // deletion ID, when soft-deleted in a Data Lake fake
}

// listDFS answers a non-recursive Data Lake path listing: the folder's files
// and sub-folders, a page at a time.
func (f *fakeAccount) listDFS(w http.ResponseWriter, cont string, q url.Values) {
	blobs, ok := f.conts[cont]
	if !ok {
		fakeError(w, 404, "FilesystemNotFound")
		return
	}
	prefix := ""
	if d := q.Get("directory"); d != "" {
		prefix = d + "/"
	}
	type entry struct {
		Name          string `json:"name"`
		IsDirectory   string `json:"isDirectory,omitempty"`
		ContentLength string `json:"contentLength"`
		LastModified  string `json:"lastModified"`
		CreationTime  string `json:"creationTime,omitempty"`
		Owner         string `json:"owner,omitempty"`
	}
	var all []entry
	seen := map[string]bool{}
	hasLog := func(dir string) bool { // a Delta table folder
		for _, b := range blobs {
			if strings.HasPrefix(b.name, dir+"_delta_log/") {
				return true
			}
		}
		return false
	}
	if f.virtualIceberg && strings.HasSuffix(prefix, "/metadata/") && hasLog(strings.TrimSuffix(prefix, "metadata/")) {
		// inside OneLake's made-up Iceberg folder: files no other listing shows
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"paths": []entry{{Name: prefix + "v1.metadata.json", ContentLength: "777", LastModified: time.Now().UTC().Format(http.TimeFormat)}}})
		return
	}
	for _, b := range blobs {
		if b.deleted || b.snapshot != "" || (b.version != "" && !b.current) || !strings.HasPrefix(b.name, prefix) {
			continue
		}
		rest := b.name[len(prefix):]
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			d := prefix + rest[:i]
			if !seen[d] {
				seen[d] = true
				all = append(all, entry{Name: d, IsDirectory: "true", ContentLength: "0", LastModified: b.mod.UTC().Format(http.TimeFormat),
					CreationTime: strconv.FormatInt(b.created.UnixNano()/100+116444736000000000, 10), Owner: "$superuser"})
			}
			continue
		}
		ft := b.created.UnixNano()/100 + 116444736000000000
		all = append(all, entry{Name: b.name, ContentLength: strconv.FormatInt(b.size, 10), LastModified: b.mod.UTC().Format(http.TimeFormat), CreationTime: strconv.FormatInt(ft, 10)})
	}
	if f.virtualIceberg && hasLog(prefix) { // OneLake adds it after the files, without creation time or owner
		all = append(all, entry{Name: prefix + "metadata", IsDirectory: "true", LastModified: time.Now().UTC().Format(http.TimeFormat)})
	}
	start, _ := strconv.Atoi(q.Get("continuation"))
	n, _ := strconv.Atoi(q.Get("maxResults"))
	if f.maxPage > 0 && (n == 0 || f.maxPage < n) {
		n = f.maxPage
	}
	end := len(all)
	if n > 0 && start+n < end {
		end = start + n
		w.Header().Set("x-ms-continuation", strconv.Itoa(end))
	}
	if start > len(all) {
		start = len(all)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"paths": all[start:end]})
}

// content is a blob's deterministic bytes.
func content(name string, size int64) []byte {
	b := make([]byte, size)
	seed := int64(len(name))
	for _, c := range name {
		seed = seed*31 + int64(c)
	}
	for i := range b {
		b[i] = byte((seed + int64(i)*7) % 251)
	}
	return b
}

// fakeAccount is an in-process stand-in for the Blob service: listing (prefix,
// delimiter, paging), properties, tags, block lists, downloads with ranges,
// deletes, tier changes, containers and account details.
type fakeAccount struct {
	mu             sync.Mutex
	conts          map[string][]*fakeBlob // each sorted by name
	latency        time.Duration
	failPrefix     string // listing exactly this prefix fails with 409
	forbidden      string // this container answers 403
	cutPrefix      string // the first listing of this prefix drops the connection mid-body
	cut            atomic.Bool
	hostileN       atomic.Int64      // requests counted for hostileFake
	key            *sharedKeyPolicy  // when set, requests must carry a valid Shared Key signature
	maxPage        int               // when set, list pages hold at most this many items
	staged         map[string][]byte // uploaded blocks not committed yet: container/name/blockid
	noVersions     bool              // listing versions fails, as in Data Lake accounts
	flaky          atomic.Int64      // this many list requests fail with 503 first
	hangOnce       atomic.Bool       // the first list request after this is set never answers in time
	capacity       int64             // when set, more requests in flight than this get 503 ServerBusy
	softDelete     bool              // deletes keep blobs and containers as soft-deleted, to be restored
	virtualIceberg bool              // Data Lake listings show OneLake's made-up Iceberg folder beside each _delta_log
	bearerNoData   bool              // an Entra sign-in with no data role: it may list containers (as Reader can), nothing else
	bearerReqs     atomic.Int64      // requests that came with a bearer token
	forbidAll      bool              // every container refuses access
	listRefused    bool              // the account refuses to list its containers
	keyOff         bool              // the account turns key access off: Shared Key requests are refused
	failTier       string            // the next tier change of this blob fails, once
	failGet        string            // reading this blob's content is refused (403)
	clock          time.Duration     // the service's clock runs this far ahead of the PC's (behind when negative)
	keyReqs        atomic.Int64      // requests signed with the account key
	hns            bool              // with softDelete: deletes answer a deletion ID, as Data Lake does
	goneConts      map[string][]*fakeBlob
	seq            int

	reqs, inflight, maxInflight atomic.Int64
}

// findLive returns the blob a plain request means: not soft-deleted, not a
// snapshot, not a previous version.
func (f *fakeAccount) findLive(cont, name string) (int, *fakeBlob) {
	list := f.conts[cont]
	for i := sort.Search(len(list), func(i int) bool { return list[i].name >= name }); i < len(list) && list[i].name == name; i++ {
		if b := list[i]; !b.deleted && b.snapshot == "" && (b.version == "" || b.current) {
			return i, b
		}
	}
	return -1, nil
}

func (f *fakeAccount) insert(cont string, b *fakeBlob) {
	f.conts[cont] = append(f.conts[cont], b)
	sort.SliceStable(f.conts[cont], func(i, j int) bool { return f.conts[cont][i].name < f.conts[cont][j].name })
}

func newFake(blobs map[string][]*fakeBlob) *fakeAccount {
	for _, b := range blobs {
		sort.SliceStable(b, func(i, j int) bool { return b[i].name < b[j].name })
	}
	f := &fakeAccount{conts: blobs}
	if hostileFake {
		f.maxPage = 3
	}
	return f
}

// hostileFake (WASTEGATE_FAKE_HOSTILE=1) makes every fake Blob service
// misbehave the way real networks and services do: tiny list pages, a list
// response now and then that is refused (503) or ends early but cleanly, and
// a blob read now and then that breaks off halfway. The whole suite should
// pass the same; what differs shows where the app takes a partial answer for
// a whole one.
var hostileFake = os.Getenv("WASTEGATE_FAKE_HOSTILE") != ""

// hostileFaults: the failures too, not only the tiny pages ("pages" turns them off).
var hostileFaults = hostileFake && os.Getenv("WASTEGATE_FAKE_HOSTILE") != "pages"

func xmlText(s string) string {
	var sb strings.Builder
	xml.EscapeText(&sb, []byte(s))
	return sb.String()
}

func fakeError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("x-ms-error-code", code)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><Error><Code>%s</Code><Message>fake</Message></Error>`, code)
}

func (f *fakeAccount) find(cont, name string) (int, *fakeBlob) {
	list := f.conts[cont]
	i := sort.Search(len(list), func(i int) bool { return list[i].name >= name })
	if i < len(list) && list[i].name == name {
		return i, list[i]
	}
	return -1, nil
}

func (f *fakeAccount) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.reqs.Add(1)
	if f.clock != 0 {
		w.Header().Set("Date", time.Now().Add(f.clock).UTC().Format(http.TimeFormat))
	}
	cur := f.inflight.Add(1)
	defer f.inflight.Add(-1)
	for m := f.maxInflight.Load(); cur > m && !f.maxInflight.CompareAndSwap(m, cur); m = f.maxInflight.Load() {
	}
	if f.capacity > 0 && cur > f.capacity {
		fakeError(w, 503, "ServerBusy")
		return
	}
	if f.latency > 0 {
		time.Sleep(f.latency)
	}
	if bearer := strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "); bearer && f.bearerNoData {
		f.bearerReqs.Add(1)
		if !(strings.Count(strings.Trim(r.URL.Path, "/"), "/") == 0 && r.URL.Query().Get("comp") == "list") {
			fakeError(w, 403, "AuthorizationPermissionMismatch")
			return
		}
		r.Header.Del("Authorization")
	} else if f.key != nil {
		auth := r.Header.Get("Authorization")
		f.keyReqs.Add(1)
		if f.keyOff {
			fakeError(w, 403, "KeyBasedAuthenticationNotPermitted")
			return
		}
		r.Header.Del("Authorization")
		if auth != "SharedKey "+f.key.account+":"+f.key.sign(r) {
			fakeError(w, 403, "AuthenticationFailed")
			return
		}
	}
	q := r.URL.Query()
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3) // account, container, blob
	cont, name := "", ""
	if len(parts) > 1 {
		cont = parts[1]
	}
	if len(parts) > 2 {
		name = parts[2]
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	if q.Get("resource") == "filesystem" { // a Data Lake listing, as OneLake answers
		if strings.HasSuffix(q.Get("directory"), ".Report") {
			fakeError(w, 400, "BadRequest") // as OneLake answers for items without data
			return
		}
		f.listDFS(w, cont, q)
		return
	}
	if cont == "" {
		switch {
		case q.Get("comp") == "list" && f.listRefused:
			fakeError(w, 403, "AuthorizationPermissionMismatch")
		case q.Get("comp") == "list":
			names := make([]string, 0, len(f.conts))
			for n := range f.conts {
				names = append(names, n)
			}
			sort.Strings(names)
			var sb strings.Builder
			sb.WriteString(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="http://fake/"><Containers>`)
			for _, n := range names {
				fmt.Fprintf(&sb, `<Container><Name>%s</Name><Properties><Etag>0x1</Etag></Properties></Container>`, xmlText(n))
			}
			if strings.Contains(q.Get("include"), "deleted") {
				for n := range f.goneConts {
					fmt.Fprintf(&sb, `<Container><Name>%s</Name><Deleted>true</Deleted><Version>v-%s</Version><Properties><DeletedTime>%s</DeletedTime></Properties></Container>`,
						xmlText(n), xmlText(n), time.Now().UTC().Format(http.TimeFormat))
				}
			}
			sb.WriteString(`</Containers><NextMarker/></EnumerationResults>`)
			w.Write([]byte(sb.String()))
		case q.Get("restype") == "account":
			w.Header().Set("x-ms-sku-name", "Standard_LRS")
			w.Header().Set("x-ms-account-kind", "StorageV2")
			w.Header().Set("x-ms-is-hns-enabled", strconv.FormatBool(f.hns))
		case q.Get("restype") == "service":
			w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><StorageServiceProperties><DeleteRetentionPolicy><Enabled>true</Enabled><Days>7</Days></DeleteRetentionPolicy></StorageServiceProperties>`))
		default:
			fakeError(w, 400, "UnsupportedQueryParameter")
		}
		return
	}
	if cont == f.forbidden || f.forbidAll {
		fakeError(w, 403, "AuthorizationPermissionMismatch")
		return
	}
	if name == "" && r.Method == http.MethodPut && q.Get("comp") == "undelete" { // Restore Container
		gone, ok := f.goneConts[r.Header.Get("x-ms-deleted-container-name")]
		switch {
		case !ok || r.Header.Get("x-ms-deleted-container-version") != "v-"+cont:
			fakeError(w, 404, "ContainerNotFound")
		case f.conts[cont] != nil:
			fakeError(w, 409, "ContainerAlreadyExists")
		default:
			f.conts[cont] = gone
			delete(f.goneConts, cont)
			w.WriteHeader(201)
		}
		return
	}
	blobs, ok := f.conts[cont]
	if !ok {
		fakeError(w, 404, "ContainerNotFound")
		return
	}
	if name == "" {
		switch {
		case q.Get("comp") == "list":
			f.list(w, cont, blobs, q)
		case r.Method == http.MethodDelete:
			if f.softDelete {
				if f.goneConts == nil {
					f.goneConts = map[string][]*fakeBlob{}
				}
				f.goneConts[cont] = blobs
			}
			delete(f.conts, cont)
			w.WriteHeader(202)
		default:
			w.Header().Set("Last-Modified", time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat))
			w.Header().Set("x-ms-meta-owner", "data-team")
			w.Header().Set("x-ms-lease-state", "available")
		}
		return
	}
	i, b := f.find(cont, name)
	if f.softDelete {
		i, b = f.findLive(cont, name)
	}
	if snap := q.Get("snapshot"); snap != "" { // a snapshot, read as it was
		i, b = -1, nil
		for _, x := range f.conts[cont] {
			if x.name == name && x.snapshot == snap {
				b = x
			}
		}
	}
	etagOf := func(b *fakeBlob) string { return fmt.Sprintf(`"0x8DE%d"`, b.etag+1) }
	if r.Method == http.MethodPut && q.Get("comp") == "undelete" { // Undelete Blob, or a Data Lake path by its deletion ID
		src := r.Header.Get("x-ms-undelete-source")
		_, did, _ := strings.Cut(src, "?deletionid=")
		found := false
		for _, x := range f.conts[cont] {
			if !x.deleted {
				continue
			}
			if did != "" && x.did == did || did == "" && x.name == name {
				x.deleted, x.did, found = false, "", true
			}
		}
		if !found && b == nil {
			fakeError(w, 404, "BlobNotFound")
			return
		}
		w.WriteHeader(200)
		return
	}
	if r.Method == http.MethodPut && q.Get("comp") == "block" { // Put Block
		data, _ := io.ReadAll(r.Body)
		if m := r.Header.Get("Content-MD5"); m != "" {
			if sum := md5.Sum(data); base64.StdEncoding.EncodeToString(sum[:]) != m {
				fakeError(w, 400, "Md5Mismatch")
				return
			}
		}
		if f.staged == nil {
			f.staged = map[string][]byte{}
		}
		f.staged[cont+"/"+name+"/"+q.Get("blockid")] = data
		w.WriteHeader(201)
		return
	}
	if r.Method == http.MethodPut && q.Get("comp") == "blocklist" { // Put Block List
		if r.Header.Get("If-None-Match") == "*" && b != nil {
			fakeError(w, 409, "BlobAlreadyExists")
			return
		}
		var bl struct {
			Latest []string `xml:"Latest"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&bl); err != nil {
			fakeError(w, 400, "InvalidXmlDocument")
			return
		}
		var data []byte
		for _, id := range bl.Latest {
			part, ok := f.staged[cont+"/"+name+"/"+id]
			if !ok {
				fakeError(w, 400, "InvalidBlockList")
				return
			}
			data = append(data, part...)
		}
		if b == nil {
			b = &fakeBlob{name: name, created: time.Now()}
			f.conts[cont] = append(f.conts[cont], b)
			sort.SliceStable(f.conts[cont], func(i, j int) bool { return f.conts[cont][i].name < f.conts[cont][j].name })
		} else {
			b.etag++
		}
		b.data, b.size, b.mod, b.btype = data, int64(len(data)), time.Now().Add(f.clock), "BlockBlob"
		b.ctype, b.tier = r.Header.Get("x-ms-blob-content-type"), r.Header.Get("x-ms-access-tier")
		b.md5, _ = base64.StdEncoding.DecodeString(r.Header.Get("x-ms-blob-content-md5"))
		w.Header().Set("ETag", etagOf(b))
		w.WriteHeader(201)
		return
	}
	if r.Method == http.MethodPut && r.Header.Get("x-ms-blob-type") != "" && q.Get("comp") == "" { // Put Blob
		if m := r.Header.Get("If-Match"); m != "" && (b == nil || m != etagOf(b)) {
			fakeError(w, 412, "ConditionNotMet")
			return
		}
		if r.Header.Get("If-None-Match") == "*" && b != nil {
			fakeError(w, 409, "BlobAlreadyExists")
			return
		}
		data, _ := io.ReadAll(r.Body)
		if b == nil {
			b = &fakeBlob{name: name, created: time.Now()}
			f.conts[cont] = append(f.conts[cont], b)
			sort.SliceStable(f.conts[cont], func(i, j int) bool { return f.conts[cont][i].name < f.conts[cont][j].name })
		} else {
			b.etag++
		}
		b.data, b.size, b.mod, b.btype = data, int64(len(data)), time.Now().Add(f.clock), r.Header.Get("x-ms-blob-type")
		b.ctype = r.Header.Get("x-ms-blob-content-type")
		b.tier = r.Header.Get("x-ms-access-tier")
		if m := r.Header.Get("x-ms-blob-content-md5"); m != "" {
			b.md5, _ = base64.StdEncoding.DecodeString(m)
		}
		b.meta = map[string]string{}
		for k, v := range r.Header {
			if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-ms-meta-") {
				b.meta[strings.TrimPrefix(lk, "x-ms-meta-")] = v[0]
			}
		}
		b.tags = map[string]string{}
		if t, err := url.ParseQuery(r.Header.Get("x-ms-tags")); err == nil {
			for k, v := range t {
				b.tags[k] = v[0]
			}
		}
		w.Header().Set("ETag", etagOf(b))
		w.WriteHeader(201)
		return
	}
	if b == nil {
		fakeError(w, 404, "BlobNotFound")
		return
	}
	if r.Method == http.MethodPut && q.Get("comp") == "snapshot" {
		if m := r.Header.Get("If-Match"); m != "" && m != etagOf(b) {
			fakeError(w, 412, "ConditionNotMet")
			return
		}
		b.snapshots++
		f.seq++
		ts := fmt.Sprintf("2026-12-12T10:00:%02d.0000000Z", f.seq%60)
		data := b.data
		if data == nil {
			data = content(b.name, b.size)
		}
		snap := *b
		snap.snapshot, snap.data, snap.snapshots = ts, slices.Clone(data), 0
		f.insert(cont, &snap)
		w.Header().Set("x-ms-snapshot", ts)
		w.WriteHeader(201)
		return
	}
	switch {
	case r.Method == http.MethodDelete:
		if m := r.Header.Get("If-Match"); m != "" && m != etagOf(b) {
			fakeError(w, 412, "ConditionNotMet")
			return
		}
		if t, err := http.ParseTime(r.Header.Get("If-Unmodified-Since")); err == nil && b.mod.Truncate(time.Second).After(t) {
			fakeError(w, 412, "ConditionNotMet")
			return
		}
		if !f.softDelete {
			f.conts[cont] = append(blobs[:i:i], blobs[i+1:]...)
			w.WriteHeader(202)
			return
		}
		b.deleted = true
		if f.hns {
			f.seq++
			b.did = fmt.Sprintf("1344%d", f.seq)
			w.Header().Set("x-ms-deletion-id", b.did)
		}
		for _, x := range f.conts[cont] { // its snapshots go with it
			if x.name == name && x.snapshot != "" {
				x.deleted = true
			}
		}
		w.WriteHeader(202)
	case r.Method == http.MethodPut && q.Get("comp") == "tier":
		if f.failTier != "" && strings.HasSuffix(r.URL.Path, "/"+f.failTier) {
			f.failTier = ""
			http.Error(w, "", http.StatusConflict)
			return
		}
		b.tier = r.Header.Get("x-ms-access-tier")
		w.WriteHeader(200)
	case q.Get("comp") == "tags":
		var sb strings.Builder
		sb.WriteString(`<?xml version="1.0" encoding="utf-8"?><Tags><TagSet>`)
		for k, v := range b.tags {
			fmt.Fprintf(&sb, `<Tag><Key>%s</Key><Value>%s</Value></Tag>`, xmlText(k), xmlText(v))
		}
		sb.WriteString(`</TagSet></Tags>`)
		w.Write([]byte(sb.String()))
	case q.Get("comp") == "blocklist":
		w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><BlockList><CommittedBlocks><Block><Name>AAA=</Name><Size>8388608</Size></Block><Block><Name>AAE=</Name><Size>8388608</Size></Block><Block><Name>AAI=</Name><Size>1000</Size></Block></CommittedBlocks><UncommittedBlocks/></BlockList>`))
	default: // properties (HEAD) or content (GET)
		h := w.Header()
		h.Set("Content-Type", b.ctype)
		h.Set("Last-Modified", b.mod.UTC().Format(http.TimeFormat))
		h.Set("x-ms-creation-time", b.created.UTC().Format(http.TimeFormat))
		h.Set("x-ms-blob-type", b.btype)
		h.Set("ETag", etagOf(b))
		h.Set("x-ms-server-encrypted", "true")
		if b.tier != "" {
			h.Set("x-ms-access-tier", b.tier)
		}
		if b.md5 != nil {
			h.Set("Content-MD5", base64.StdEncoding.EncodeToString(b.md5))
		}
		for k, v := range b.meta {
			h.Set("x-ms-meta-"+k, v)
		}
		if r.Method == http.MethodHead {
			h.Set("Content-Length", strconv.FormatInt(b.size, 10))
			return
		}
		if f.failGet != "" && b.name == f.failGet {
			fakeError(w, 403, "AuthorizationPermissionMismatch")
			return
		}
		data := b.data
		if data == nil {
			data = content(b.name, b.size)
		}
		if hostileFaults && r.Header.Get("x-ms-range") == "" && len(data) > 64 && f.hostileN.Add(1)%9 == 0 {
			conn, buf, _ := w.(http.Hijacker).Hijack() // breaks off halfway
			fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nETag: %s\r\n\r\n", len(data), etagOf(b))
			buf.Write(data[:len(data)/2])
			buf.Flush()
			conn.Close()
			return
		}
		if rg := r.Header.Get("x-ms-range"); strings.HasPrefix(rg, "bytes=") { // "bytes=A-" or "bytes=A-B"
			lo, hi, _ := strings.Cut(strings.TrimPrefix(rg, "bytes="), "-")
			from, _ := strconv.ParseInt(lo, 10, 64)
			to := int64(len(data)) - 1
			if hi != "" {
				to, _ = strconv.ParseInt(hi, 10, 64)
				if to > int64(len(data))-1 {
					to = int64(len(data)) - 1
				}
			}
			if from >= int64(len(data)) {
				fakeError(w, 416, "InvalidRange")
				return
			}
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, len(data)))
			h.Set("Content-Length", strconv.FormatInt(to-from+1, 10))
			w.WriteHeader(206)
			w.Write(data[from : to+1])
			return
		}
		w.Write(data)
	}
}

func (f *fakeAccount) list(w http.ResponseWriter, cont string, blobs []*fakeBlob, q url.Values) {
	prefix, delim := q.Get("prefix"), q.Get("delimiter")
	if f.failPrefix != "" && prefix == f.failPrefix {
		fakeError(w, 409, "OperationNotAllowed")
		return
	}
	max := 5000
	if v := q.Get("maxresults"); v != "" {
		max, _ = strconv.Atoi(v)
	}
	if f.maxPage > 0 {
		max = f.maxPage
	}
	inc := q.Get("include")
	onlyDeleted := q.Get("showonly") == "deleted"
	if onlyDeleted {
		inc += ",deleted"
	}
	if f.noVersions && strings.Contains(inc, "versions") {
		fakeError(w, 400, "InvalidQueryParameterValue")
		return
	}
	if f.hangOnce.CompareAndSwap(true, false) {
		time.Sleep(2 * time.Second) // longer than the test's list timeout
	}
	if f.flaky.Add(-1) >= 0 {
		fakeError(w, 503, "ServerBusy")
		return
	}
	i := sort.Search(len(blobs), func(i int) bool { return blobs[i].name >= prefix })
	// The marker names where to go on, as Azure's does: the next name, and how
	// many entries of that name (versions, snapshots) were listed already. An
	// index would shift when blobs are deleted between pages.
	if m := q.Get("marker"); m != "" {
		k, name, _ := strings.Cut(m, ":") // "count:name"
		skip, _ := strconv.Atoi(k)
		i = sort.Search(len(blobs), func(i int) bool { return blobs[i].name >= name })
		for ; skip > 0 && i < len(blobs) && blobs[i].name == name; skip-- {
			i++
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, `<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="http://fake/" ContainerName="%s"><Prefix>%s</Prefix><Delimiter>%s</Delimiter><Blobs>`,
		xmlText(cont), xmlText(prefix), xmlText(delim))
	n, lastPrefix := 0, ""
	for ; i < len(blobs) && strings.HasPrefix(blobs[i].name, prefix) && n < max; i++ {
		b := blobs[i]
		if (b.snapshot != "" && !strings.Contains(inc, "snapshots")) || (b.version != "" && !b.current && !strings.Contains(inc, "versions")) ||
			(b.deleted && !strings.Contains(inc, "deleted")) || (onlyDeleted && !b.deleted) {
			continue
		}
		rest := b.name[len(prefix):]
		if k := strings.Index(rest, delim); delim != "" && k >= 0 {
			if p := prefix + rest[:k+len(delim)]; p != lastPrefix {
				lastPrefix = p
				fmt.Fprintf(&sb, `<BlobPrefix><Name>%s</Name></BlobPrefix>`, xmlText(p))
				n++
			}
			continue
		}
		lastPrefix = ""
		extra := ""
		if b.tier != "" {
			extra += "<AccessTier>" + b.tier + "</AccessTier>"
		}
		md := "<Content-MD5 />"
		if b.md5 != nil {
			md = "<Content-MD5>" + base64.StdEncoding.EncodeToString(b.md5) + "</Content-MD5>"
		}
		head := ""
		if b.deleted {
			head += "<Deleted>true</Deleted>"
			if b.did != "" {
				head += "<DeletionId>" + b.did + "</DeletionId>"
			}
		}
		if b.snapshot != "" {
			head += "<Snapshot>" + b.snapshot + "</Snapshot>"
		}
		if b.version != "" {
			head += "<VersionId>" + b.version + "</VersionId>"
			if b.current {
				head += "<IsCurrentVersion>true</IsCurrentVersion>"
			}
		}
		if !b.accessed.IsZero() {
			extra += "<LastAccessTime>" + b.accessed.UTC().Format(http.TimeFormat) + "</LastAccessTime>"
		}
		fmt.Fprintf(&sb, `<Blob><Name>%s</Name>%s<Properties><Creation-Time>%s</Creation-Time><Last-Modified>%s</Last-Modified><Etag>0x1</Etag><Content-Length>%d</Content-Length><Content-Type>%s</Content-Type><Content-Encoding />%s<BlobType>%s</BlobType>%s<ServerEncrypted>true</ServerEncrypted></Properties><OrMetadata /></Blob>`,
			xmlText(b.name), head, b.created.UTC().Format(http.TimeFormat), b.mod.UTC().Format(http.TimeFormat), b.size, xmlText(b.ctype), md, b.btype, extra)
		n++
	}
	for lastPrefix != "" && i < len(blobs) && strings.HasPrefix(blobs[i].name, lastPrefix) {
		i++ // names sharing a prefix are contiguous: skip the rest of the last folder
	}
	next := ""
	if i < len(blobs) && strings.HasPrefix(blobs[i].name, prefix) {
		k := 0
		for j := i - 1; j >= 0 && blobs[j].name == blobs[i].name; j-- {
			k++
		}
		next = strconv.Itoa(k) + ":" + blobs[i].name
	}
	fmt.Fprintf(&sb, `</Blobs><NextMarker>%s</NextMarker></EnumerationResults>`, xmlText(next))
	body := sb.String()
	if hostileFaults {
		switch k := f.hostileN.Add(1); {
		case k%7 == 0:
			fakeError(w, 503, "ServerBusy")
			return
		case k%5 == 0: // ends early, but as a whole response
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(body[:len(body)*2/3]))
			return
		}
	}
	if f.cutPrefix != "" && prefix == f.cutPrefix && f.cut.CompareAndSwap(false, true) {
		conn, buf, _ := w.(http.Hijacker).Hijack()
		fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/xml\r\nContent-Length: %d\r\n\r\n%s", len(body), body[:len(body)/2])
		buf.Flush()
		conn.Close()
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.Write([]byte(body))
}

// sampleData mirrors a typical account: photos, big videos, many small logs,
// huge backups, a folder needing paging, deep partitions, duplicates, small
// readable documents and names that need escaping.
func sampleData() map[string][]*fakeBlob {
	r := rand.New(rand.NewSource(42))
	d := map[string][]*fakeBlob{}
	now := time.Now().Add(-time.Minute) // before the scan: deletes leave what changed after it
	add := func(c, name string, size int64, tier string, mod time.Time) *fakeBlob {
		b := &fakeBlob{name: name, size: size, tier: tier, mod: mod, created: mod.Add(-time.Hour), btype: "BlockBlob", ctype: "application/octet-stream"}
		d[c] = append(d[c], b)
		return b
	}
	for y := 2021; y <= 2024; y++ {
		tier := "Hot"
		if y <= 2022 {
			tier = "Cool"
		}
		for m := 1; m <= 12; m++ {
			mod := time.Date(y, time.Month(m), 15, 10, 0, 0, 0, time.UTC)
			for i := 0; i < 40; i++ {
				add("media", fmt.Sprintf("photos/%d/%02d/IMG_%04d.jpg", y, m, i), 1024+r.Int63n(8<<20), tier, mod)
			}
			for i := 0; i < 3; i++ {
				add("media", fmt.Sprintf("videos/%d/%02d/clip_%02d.mp4", y, m, i), 50<<20+r.Int63n(2<<30), tier, mod)
			}
		}
	}
	for a := 1; a <= 5; a++ {
		tier := "Hot"
		if a == 5 {
			tier = "Archive"
		}
		for day := 0; day < 60; day++ {
			for i := 0; i < 20; i++ {
				add("logs", fmt.Sprintf("app%d/2026-%03d/part-%03d.log", a, day, i), r.Int63n(4<<20), tier, now.AddDate(0, 0, -day))
			}
		}
	}
	for i := 0; i < 12; i++ {
		add("backups", fmt.Sprintf("sql/full/db_%02d.bak", i), 2<<30+r.Int63n(48<<30), "Cold", now.AddDate(0, -i, 0))
		add("backups", fmt.Sprintf("sql/diff/db_%02d.bak", i), 100<<20+r.Int63n(4<<30), "Cold", now.AddDate(0, -i, -3))
	}
	add("backups", "vm/osdisk.vhd", 128<<30, "", now.AddDate(-3, 0, 0)).btype = "PageBlob"
	for i := 0; i < 12000; i++ {
		add("flat", fmt.Sprintf("events/evt-%06d.json", i), r.Int63n(64<<10), "Cool", now.AddDate(0, 0, -i%400))
	}
	for s := 1; s <= 4; s++ {
		for t := 1; t <= 10; t++ {
			for m := 1; m <= 12; m++ {
				for p := 0; p < 4; p++ {
					add("datalake", fmt.Sprintf("raw/source%d/table%02d/year=2026/month=%02d/part-%04d.parquet", s, t, m, p), 1<<20+r.Int63n(400<<20), "Hot", now.AddDate(0, -m, 0))
				}
			}
		}
	}
	sum := md5.Sum([]byte("same"))
	for _, p := range []string{"dupes/a/report.pdf", "dupes/b/report-copy.pdf", "dupes/c/report (1).pdf"} {
		add("media", p, 5<<20, "Hot", now.AddDate(0, -2, 0)).md5 = sum[:]
	}
	for _, p := range []string{"docs/a.txt", "docs/sub/b.txt", "docs/sub/c d.txt"} {
		b := add("media", p, int64(1000+len(p)*37), "Hot", now.AddDate(0, 0, -400))
		b.ctype, b.meta, b.tags = "text/plain", map[string]string{"author": "ana"}, map[string]string{"project": "x"}
	}
	for _, n := range []string{"weird/a b & c <d>.txt", "weird/ünïcødé/文件.csv", "weird/no-extension", "weird//double-slash.bin", "weird/.hidden", "README", "weird/empty.txt"} {
		size := 1 + r.Int63n(9000)
		if n == "weird/empty.txt" {
			size = 0
		}
		add("media", n, size, "Hot", now)
	}
	d["empty"] = nil
	return d
}

// expectations computes what a full scan should report.
func expectations(d map[string][]*fakeBlob, cont, prefix string) (bytes, blobs, folders int64) {
	seen := map[string]bool{}
	for c, list := range d {
		if cont != "" && c != cont {
			continue
		}
		for _, b := range list {
			if !strings.HasPrefix(b.name, prefix) {
				continue
			}
			bytes += b.size
			blobs++
			rest := b.name[len(prefix):]
			for i := 0; i < len(rest); i++ {
				if rest[i] == '/' {
					seen[c+"|"+rest[:i+1]] = true
				}
			}
		}
	}
	return bytes, blobs, int64(len(seen))
}

// ============================================================ report mode

type reportData struct {
	Meta map[string]any  `json:"meta"`
	Exts [][]any         `json:"exts"`
	Dups []dupGroup      `json:"dups"`
	Tree json.RawMessage `json:"tree"`
}

func report(t *testing.T, args ...string) reportData {
	t.Helper()
	out := filepath.Join(t.TempDir(), "r.json")
	if err := run(append([]string{"report", "--no-open", "-o", out}, args...)); err != nil {
		t.Fatalf("report: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var r reportData
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("report is not valid JSON: %v", err)
	}
	return r
}

type jsonFolder struct {
	N string            `json:"n"`
	K *int              `json:"k"`
	S int64             `json:"s"`
	C int64             `json:"c"`
	D int64             `json:"d"`
	T []int64           `json:"t"`
	A []int64           `json:"a"`
	F int               `json:"f"`
	X []json.RawMessage `json:"x"`
}

// checkTree verifies every folder's totals against its children, and returns
// the full paths of all named files and the folder objects by path.
func checkTree(t *testing.T, raw json.RawMessage, topFiles int) ([]string, map[string]*jsonFolder) {
	t.Helper()
	var names []string
	folders := map[string]*jsonFolder{}
	var walk func(raw json.RawMessage, path string) (int64, int64)
	walk = func(raw json.RawMessage, path string) (int64, int64) {
		if raw[0] == '[' {
			var arr []any
			json.Unmarshal(raw, &arr)
			if _, ok := arr[0].(float64); ok {
				return int64(arr[0].(float64)), int64(arr[1].(float64))
			}
			names = append(names, path+"/"+arr[0].(string))
			return int64(arr[1].(float64)), 1
		}
		var f jsonFolder
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		p := path + "/" + f.N
		folders[p] = &f
		var s, c, tiers, ages int64
		for _, v := range f.T {
			tiers += v
		}
		for _, v := range f.A {
			ages += v
		}
		files, prev := 0, int64(-1)
		for _, k := range f.X {
			ks, kc := walk(k, p)
			if prev >= 0 && ks > prev {
				t.Errorf("%s: children not sorted by size", p)
			}
			prev = ks
			s += ks
			c += kc
			if k[0] == '[' {
				files++
			}
		}
		if s != f.S || c != f.C || tiers != f.S || (f.A != nil && ages != f.S) {
			t.Errorf("%s: says %d bytes/%d blobs; children %d/%d; tiers %d; ages %d", p, f.S, f.C, s, c, tiers, ages)
		}
		if files > topFiles+1 {
			t.Errorf("%s: %d files kept, limit %d", p, files, topFiles)
		}
		return f.S, f.C
	}
	walk(raw, "")
	return names, folders
}

func num(v any) int64 { f, _ := v.(float64); return int64(f) }

func startFake(t *testing.T, data map[string][]*fakeBlob) (*fakeAccount, string) {
	f := newFake(data)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL + "/acct"
}

func TestWholeAccount(t *testing.T) {
	data := sampleData()
	f, url := startFake(t, data)
	r := report(t, "--sas", "sv=fake", "--top-files", "25", url)
	wantBytes, wantBlobs, wantFolders := expectations(data, "", "")
	if num(r.Meta["bytes"]) != wantBytes || num(r.Meta["blobs"]) != wantBlobs || num(r.Meta["folders"]) != wantFolders {
		t.Errorf("got %v bytes/%v blobs/%v folders, want %d/%d/%d", r.Meta["bytes"], r.Meta["blobs"], r.Meta["folders"], wantBytes, wantBlobs, wantFolders)
	}
	names, folders := checkTree(t, r.Tree, 25)
	joined := strings.Join(names, "\n")
	for _, want := range []string{"/acct/media/weird/a b & c <d>.txt", "/acct/media/weird/ünïcødé/文件.csv", "/acct/media/weird//double-slash.bin", "/acct/backups/vm/osdisk.vhd"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q", want)
		}
	}
	if a := folders["/acct/logs/app5"]; a == nil || a.T[4] != a.S {
		t.Errorf("app5 should be all Archive: %+v", a)
	}
	if len(r.Dups) != 1 || r.Dups[0].Count != 3 {
		t.Errorf("duplicates: %+v", r.Dups)
	}
	if !strings.Contains(string(r.Tree), `"k":0`) || !strings.Contains(string(r.Tree), `"k":1`) {
		t.Errorf("account and container kinds missing")
	}
	t.Logf("%d requests, up to %d in parallel", f.reqs.Load(), f.maxInflight.Load())
}

func TestFolderScope(t *testing.T) {
	data := sampleData()
	_, url := startFake(t, data)
	r := report(t, "--sas", "sv=fake", url+"/media/photos/")
	wantBytes, wantBlobs, _ := expectations(data, "media", "photos/")
	if num(r.Meta["bytes"]) != wantBytes || num(r.Meta["blobs"]) != wantBlobs {
		t.Errorf("got %v/%v, want %d/%d", r.Meta["bytes"], r.Meta["blobs"], wantBytes, wantBlobs)
	}
	checkTree(t, r.Tree, 1000)
}

func TestPruning(t *testing.T) {
	data := sampleData()
	_, url := startFake(t, data)
	r := report(t, "--sas", "sv=fake", "--max-nodes", "300", url)
	wantBytes, _, _ := expectations(data, "", "")
	if num(r.Meta["bytes"]) != wantBytes || num(r.Meta["prunedBelow"]) < 0 {
		t.Errorf("bytes %v, prunedBelow %v", r.Meta["bytes"], r.Meta["prunedBelow"])
	}
	names, folders := checkTree(t, r.Tree, 1000)
	if n := len(names) + len(folders); n > 2*300+50 {
		t.Errorf("pruned report still has %d items", n)
	}
}

func TestFailedFolderIsReported(t *testing.T) {
	data := sampleData()
	f, url := startFake(t, data)
	f.failPrefix = "app3/"
	r := report(t, "--sas", "sv=fake", url+"/logs")
	if num(r.Meta["errors"]) != 1 || !strings.Contains(string(r.Tree), `"n":"app3","s":0`) || !strings.Contains(string(r.Tree), `"f":1`) {
		t.Errorf("errors=%v; failed folder not marked", r.Meta["errors"])
	}
}

func TestBrokenConnectionRetried(t *testing.T) {
	data := sampleData()
	f, url := startFake(t, data)
	f.cutPrefix = "events/"
	r := report(t, "--sas", "sv=fake", url+"/flat")
	want, blobs, _ := expectations(data, "flat", "")
	if !f.cut.Load() || num(r.Meta["bytes"]) != want || num(r.Meta["blobs"]) != blobs || num(r.Meta["errors"]) != 0 {
		t.Errorf("cut=%v, got %v/%v/%v errors", f.cut.Load(), r.Meta["bytes"], r.Meta["blobs"], r.Meta["errors"])
	}
}

func TestForbiddenExplains(t *testing.T) {
	data := sampleData()
	data["secret"] = []*fakeBlob{{name: "x", size: 1}}
	f, url := startFake(t, data)
	f.forbidden = "secret"
	out := filepath.Join(t.TempDir(), "r.json")
	err := run([]string{"report", "--sas", "sv=fake", "--no-open", "-o", out, url + "/secret"})
	if err == nil || !strings.Contains(err.Error(), "Storage Blob Data Reader") {
		t.Errorf("err = %v, want a role hint", err)
	}
	err = run([]string{"report", "--sas", "sv=fake", "--no-open", "-o", out, url + "/nope"})
	if err == nil || !strings.Contains(err.Error(), "ContainerNotFound") {
		t.Errorf("err = %v, want ContainerNotFound", err)
	}
}

func TestHTMLReport(t *testing.T) {
	_, url := startFake(t, sampleData())
	out := os.Getenv("WASTEGATE_HTML")
	if out == "" {
		out = filepath.Join(t.TempDir(), "r.html")
	}
	if err := run([]string{"report", "--sas", "sv=fake", "--no-open", "-o", out, url}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	s := string(b)
	if strings.Contains(s, "/*__BOOT__*/") || strings.Contains(s, "/*__JS__*/") || !strings.Contains(s, `const BOOT = {"meta":`) {
		t.Errorf("data or script not embedded")
	}
	if strings.Contains(s, "<d>.txt") {
		t.Errorf("blob names not escaped for <script>")
	}
	// A report keeps data health and the Delta inventory, from the listing.
	if !strings.Contains(s, `"diag":{`) {
		t.Errorf("report has no diagnostics")
	}
	// A SAS URL names the account: no separate target needed.
	out2 := filepath.Join(t.TempDir(), "r2.json")
	if err := run([]string{"report", "--no-open", "--sas", url + "?sv=fake", "-o", out2}); err != nil {
		t.Fatalf("report from a SAS URL alone: %v", err)
	}
	if b, _ := os.ReadFile(out2); !strings.Contains(string(b), `"diag":{`) {
		t.Errorf("JSON report has no diagnostics")
	}
}

func TestTableMetadataNotEditable(t *testing.T) {
	h := http.Header{"X-Ms-Blob-Type": {"BlockBlob"}}
	for _, name := range []string{"sales/_delta_log/00000000000000000003.json", "_delta_log/_last_checkpoint", "t/metadata/v2.metadata.json", "t/metadata/version-hint.text"} {
		if editableReason(name, 100, h) == "" {
			t.Errorf("%s should not be editable", name)
		}
	}
	for _, name := range []string{"sales/orders.json", "metadata.json", "deltalog/notes.txt"} {
		if r := editableReason(name, 100, h); r != "" {
			t.Errorf("%s should be editable: %s", name, r)
		}
	}
	// Saving is refused before the blob is even read (a nil client would panic otherwise).
	if _, err := saveText(context.Background(), nil, false, editSave{Cont: "c", Path: "t/_delta_log/00000000000000000000.json", ETag: "any"}); err == nil {
		t.Error("saving a Delta log file must be refused")
	}
	if _, _, err := regexOf("/a(/"); err == nil || strings.Contains(err.Error(), "(?i)") {
		t.Errorf("regex error should not show the internal prefix: %v", err)
	}
}

// ============================================================ sign-in

func TestSharedKeyMatchesSDK(t *testing.T) {
	f := newFake(sampleData())
	var mu sync.Mutex
	var reqs []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.Clone(context.Background()))
		mu.Unlock()
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	ctx := context.Background()
	cred, _ := azblob.NewSharedKeyCredential("acct", azuriteKey)
	cli, err := azblob.NewClientWithSharedKeyCredential(srv.URL+"/acct/", cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.NewListContainersPager(nil).NextPage(ctx); err != nil {
		t.Fatal(err)
	}
	cc := cli.ServiceClient().NewContainerClient("media")
	for _, prefix := range []string{"photos/2021/", "weird/ünïcødé/", "weird/a b & c"} {
		opts := &container.ListBlobsHierarchyOptions{Prefix: to.Ptr(prefix), Include: container.ListBlobsInclude{Snapshots: true, Versions: true}}
		if _, err := cc.NewListBlobsHierarchyPager("/", opts).NextPage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cc.NewBlobClient("docs/sub/c d.txt").GetProperties(ctx, nil); err != nil {
		t.Fatal(err)
	}
	p, _ := newSharedKeyPolicy("acct", azuriteKey)
	if len(reqs) != 5 {
		t.Fatalf("captured %d requests", len(reqs))
	}
	for _, r := range reqs {
		want := r.Header.Get("Authorization")
		r.Header.Del("Authorization")
		if got := "SharedKey acct:" + p.sign(r); got != want {
			t.Errorf("%s %s: signature %s, SDK sent %s", r.Method, r.URL, got, want)
		}
	}
}

func TestAccountKeyAndConnectionString(t *testing.T) {
	f, url := startFake(t, sampleData())
	f.key, _ = newSharedKeyPolicy("acct", azuriteKey)
	report(t, "--key", azuriteKey, url+"/media")
	report(t, "--conn", "DefaultEndpointsProtocol=http;AccountName=acct;AccountKey="+azuriteKey+";BlobEndpoint="+url+";", "media/photos")
	out := filepath.Join(t.TempDir(), "r.json")
	err := run([]string{"report", "--key", "d3Jvbmcga2V5", "--no-open", "-o", out, url + "/media"})
	if err == nil || !strings.Contains(err.Error(), "AuthenticationFailed") {
		t.Errorf("wrong key: err = %v", err)
	}
}

type fakeCred struct{ calls atomic.Int64 }

func (c *fakeCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.calls.Add(1)
	return azcore.AccessToken{Token: "fake-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestBearerToken(t *testing.T) {
	f := newFake(sampleData())
	var bad atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-token" {
			bad.Add(1)
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	dt := http.DefaultTransport.(*http.Transport)
	old := dt.TLSClientConfig
	dt.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	defer func() { dt.TLSClientConfig = old }()
	cred := &fakeCred{}
	cached := &cachedCred{TokenCredential: cred, toks: map[string]azcore.AccessToken{}}
	c := newBlobClient("acct", srv.URL+"/acct/", "", azruntime.NewBearerTokenPolicy(cached, []string{storageScope}, nil), 8)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cached.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{storageScope}}) // the app's sign-in check
	s := newScanner(c, "", 100, time.Now().Unix(), cancel)
	root := &node{name: "media", kind: kindContainer, cont: "media"}
	s.run(ctx, []*node{root}, 8)
	finalize(root)
	want, blobs, _ := expectations(sampleData(), "media", "")
	if root.total.size != want || root.total.count != blobs || bad.Load() != 0 || cred.calls.Load() != 1 {
		t.Errorf("size %d/%d, blobs %d/%d, requests without token %d, token fetches %d",
			root.total.size, want, root.total.count, blobs, bad.Load(), cred.calls.Load())
	}
}

func TestTokenIdentity(t *testing.T) {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"name":"Ana Lima","upn":"ana@contoso.com","tid":"t1"}`))
	id := tokenIdentity("x." + claims + ".y")
	if id.Name != "Ana Lima" || id.User != "ana@contoso.com" || id.Tenant != "t1" || id.App {
		t.Errorf("%+v", id)
	}
	app := tokenIdentity("x." + base64.RawURLEncoding.EncodeToString([]byte(`{"appid":"abc","tid":"t1"}`)) + ".y")
	if !app.App || app.User != "abc" {
		t.Errorf("%+v", app)
	}
}

func TestParseTarget(t *testing.T) {
	cases := []struct{ in, acct, url, cont, prefix string }{
		{"myacct", "myacct", "https://myacct.blob.core.windows.net/", "", ""},
		{"myacct/c1/a/b/", "myacct", "https://myacct.blob.core.windows.net/", "c1", "a/b/"},
		{"https://x1.blob.core.windows.net/c/d", "x1", "https://x1.blob.core.windows.net/", "c", "d/"},
		{"http://127.0.0.1:10000/devstoreaccount1/c", "devstoreaccount1", "http://127.0.0.1:10000/devstoreaccount1/", "c", ""},
	}
	for _, c := range cases {
		tg, err := parseTarget(c.in)
		if err != nil || tg.account != c.acct || tg.serviceURL != c.url || tg.container != c.cont || tg.prefix != c.prefix {
			t.Errorf("parseTarget(%q) = %+v, %v", c.in, tg, err)
		}
	}
	if _, err := parseTarget("My_Account"); err == nil {
		t.Errorf("bad account name accepted")
	}
	acct, base, sas, cont, _, err := parseSAS("https://acc1.blob.core.windows.net/c1?sv=2024&sig=abc", "", "")
	if err != nil || acct != "acc1" || base != "https://acc1.blob.core.windows.net/" || sas != "sv=2024&sig=abc" || cont != "c1" {
		t.Errorf("parseSAS = %q %q %q %q %v", acct, base, sas, cont, err)
	}
}

func TestSafeJoin(t *testing.T) {
	dest := t.TempDir()
	for _, rel := range []string{"../../evil.txt", "a/../../b", "/abs/x", "a//b", "c:/x"} {
		p := safeJoin(dest, rel)
		if r, err := filepath.Rel(dest, p); err != nil || strings.HasPrefix(r, "..") {
			t.Errorf("safeJoin(%q) = %q escapes %q", rel, p, dest)
		}
	}
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		p, s string
		ok   bool
	}{{"*.pdf", "report.pdf", true}, {"*.pdf", "report.pdf.bak", false}, {"rep*t?.pdf", "report1.pdf", true}, {"*", "", true}, {"a*b*c", "axxbyyc", true}, {"a*b*c", "axxbyy", false}} {
		if globMatch(c.p, c.s) != c.ok {
			t.Errorf("globMatch(%q, %q) != %v", c.p, c.s, c.ok)
		}
	}
}

// TestSearchCoverage checks that search reports the blobs it cannot list:
// those summed into a folder's total instead of kept by name.
func TestSearchCoverage(t *testing.T) {
	root := &node{name: "c", kind: kindContainer, cont: "c"}
	big := &node{name: "big", kind: kindFolder, parent: root, cont: "c", prefix: "big/"}
	root.dirs = []*node{big}
	root.files = fileHeap{{name: "a.pdf", size: 10}}
	big.files = fileHeap{{name: "b.pdf", size: 20}}
	big.restCount, big.restSize = 5, 50
	root.total.count = 7
	res := search(root, searchQuery{Q: "*.pdf"}, nil)
	if res.Total != 2 || res.Blobs != 7 || res.Unindexed != 5 || res.UnindexedBytes != 50 || !res.Partial {
		t.Errorf("total %d, blobs %d, unindexed %d (%d bytes), partial %v; want 2, 7, 5 (50), true",
			res.Total, res.Blobs, res.Unindexed, res.UnindexedBytes, res.Partial)
	}
}

// TestIndexedSearchSeesEveryBlob scans keeping only 3 blobs per folder by name
// and checks that search, reading the index, still finds every blob with
// exact totals, and that a folder listed again replaces its own records.
func TestIndexedSearchSeesEveryBlob(t *testing.T) {
	data := sampleData()
	_, u := startFake(t, data)
	c := newBlobClient("acct", u+"/", "sv=fake", nil, 8)
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 3, time.Now().Unix(), cancel)
	s.idx = ix
	root := &node{name: "media", kind: kindContainer, cont: "media"}
	s.run(ctx, []*node{root}, 8)
	finalize(root)
	wantBytes, wantBlobs, _ := expectations(data, "media", "")
	all := search(root, searchQuery{Limit: 20000}, ix)
	if all.Total != wantBlobs || all.TotalBytes != wantBytes || all.Partial || all.Unindexed != 0 || all.Blobs != wantBlobs {
		t.Fatalf("indexed search: %d blobs, %d bytes, partial %v, unindexed %d; want %d, %d", all.Total, all.TotalBytes, all.Partial, all.Unindexed, wantBlobs, wantBytes)
	}
	tree := search(root, searchQuery{Limit: 20000}, nil)
	if tree.Unindexed == 0 || tree.Total+tree.Unindexed != wantBlobs {
		t.Errorf("tree-only search: %d found + %d unindexed, want %d in all", tree.Total, tree.Unindexed, wantBlobs)
	}
	jpg := search(root, searchQuery{Q: "*.jpg", Limit: 20000}, ix)
	var wantJpg int64
	for _, b := range data["media"] {
		if strings.HasSuffix(b.name, ".jpg") {
			wantJpg++
		}
	}
	if jpg.Total != wantJpg {
		t.Errorf("*.jpg: %d, want %d", jpg.Total, wantJpg)
	}
	// List one folder again: its old records must drop out, not double up.
	photos, _ := find(root, "media", "photos")
	fresh := &node{name: photos.name, kind: photos.kind, cont: "media", prefix: photos.prefix}
	s2 := newScanner(c, "", 3, time.Now().Unix(), cancel)
	s2.idx = ix
	s2.run(ctx, []*node{fresh}, 8)
	finalize(fresh)
	photos.adopt(fresh)
	again := search(root, searchQuery{Limit: 20000}, ix)
	if again.Total != wantBlobs || again.TotalBytes != wantBytes {
		t.Errorf("after relisting a folder: %d blobs, %d bytes; want %d, %d", again.Total, again.TotalBytes, wantBlobs, wantBytes)
	}
}

// TestHiddenDataMeasured lists versions, snapshots and soft-deleted items and
// checks every category to the byte, with versions of one blob split across
// pages, and that current-blob sizes and search stay unchanged by them.
func TestHiddenDataMeasured(t *testing.T) {
	now := time.Now().Add(-time.Hour)
	bl := func(name string, size int64, tier string, mut func(b *fakeBlob)) *fakeBlob {
		b := &fakeBlob{name: name, size: size, tier: tier, btype: "BlockBlob", mod: now, created: now}
		if mut != nil {
			mut(b)
		}
		return b
	}
	ver := func(id string, current bool) func(b *fakeBlob) {
		return func(b *fakeBlob) { b.version, b.current = id, current }
	}
	data := map[string][]*fakeBlob{"v": {
		bl("a.csv", 40, "Hot", ver("2024-01-01", false)),
		bl("a.csv", 60, "Hot", ver("2024-02-01", false)),
		bl("a.csv", 100, "Hot", ver("2024-03-01", true)), // current: its two versions are of a live blob
		bl("b.csv", 30, "Hot", ver("2024-01-01", false)),
		bl("b.csv", 20, "Hot", ver("2024-02-01", false)), // no current version: b.csv was deleted
		bl("c.csv", 7, "Hot", func(b *fakeBlob) { b.snapshot = "2024-05-01" }),
		bl("c.csv", 10, "Hot", nil),
		bl("d.csv", 9, "Hot", func(b *fakeBlob) { b.deleted = true }),
		bl("sub/x.bin", 3, "Cool", ver("2024-01-01", false)),
		bl("sub/x.bin", 5, "Hot", ver("2024-02-01", true)),
	}}
	f := newFake(data)
	f.maxPage = 2 // a.csv's versions span pages
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "versions,snapshots,deleted", 1000, time.Now().Unix(), cancel)
	s.idx = ix
	root := &node{name: "v", kind: kindContainer, cont: "v"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	tt := root.total
	if tt.size != 115 || tt.count != 3 {
		t.Errorf("current blobs: %d bytes in %d, want 115 in 3", tt.size, tt.count)
	}
	wantHid := [nHid]int64{103, 50, 7, 9}
	wantCnt := [nHid]int64{3, 2, 1, 1}
	if tt.hid != wantHid || tt.hidCount != wantCnt {
		t.Errorf("hidden bytes %v in %v items, want %v in %v", tt.hid, tt.hidCount, wantHid, wantCnt)
	}
	if tt.hidTiers[1] != 166 || tt.hidTiers[2] != 3 || tt.hidTierN[1] != 6 || tt.hidTierN[2] != 1 {
		t.Errorf("hidden by tier %v in %v items, want Hot 166 in 6, Cool 3 in 1", tt.hidTiers, tt.hidTierN)
	}
	if tt.tierCount[1] != 3 {
		t.Errorf("current blobs by tier %v, want 3 Hot", tt.tierCount)
	}
	for state, want := range map[string]int64{"": 3, "versions": 5, "snapshots": 1, "deleted": 1, "hidden": 7, "all": 10} {
		if got := search(root, searchQuery{State: state, Limit: 100}, ix).Total; got != want {
			t.Errorf("search state %q: %d, want %d", state, got, want)
		}
	}
	// Without include, listings return current blobs only, and nothing is hidden.
	s2 := newScanner(c, "", 1000, time.Now().Unix(), cancel)
	plain := &node{name: "v", kind: kindContainer, cont: "v"}
	s2.run(ctx, []*node{plain}, 4)
	finalize(plain)
	if plain.total.size != 115 || plain.total.count != 3 || plain.total.hiddenSize() != 0 {
		t.Errorf("plain scan: %d bytes in %d, hidden %d; want 115 in 3, 0", plain.total.size, plain.total.count, plain.total.hiddenSize())
	}
}

// TestListingRecovers checks that a scan survives a busy service (503s) and an
// account that can't list versions, and still counts everything exactly.
func TestListingRecovers(t *testing.T) {
	defer func(a, b, c time.Duration) { retryDelay, walkRetry, listTimeout = a, b, c }(retryDelay, walkRetry, listTimeout)
	retryDelay, walkRetry, listTimeout = time.Millisecond, time.Millisecond, 300*time.Millisecond
	data := sampleData()
	f := newFake(data)
	f.noVersions = true
	f.flaky.Store(6)
	f.hangOnce.Store(true)
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "versions,snapshots,deleted", 1000, time.Now().Unix(), cancel)
	root := &node{name: "media", kind: kindContainer, cont: "media"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	want, blobs, _ := expectations(data, "media", "")
	if root.total.size != want || root.total.count != blobs || s.errs.Load() != 0 || !c.noVersions.Load() {
		t.Errorf("got %d bytes in %d blobs, %d failed folders, noVersions %v; want %d in %d, 0, true",
			root.total.size, root.total.count, s.errs.Load(), c.noVersions.Load(), want, blobs)
	}
}

// TestPreview checks each kind of preview against files with known content:
// text cut at a line, byte order marks, UTF-16, binary, gzip, Archive, Parquet
// metadata and an Excel sheet, reading no more of each blob than needed.
func TestPreview(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var big strings.Builder
	for i := 0; big.Len() < 3<<20; i++ {
		fmt.Fprintf(&big, "%d,row %d\n", i, i)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("a,b\n1,2\n"))
	zw.Close()
	u16 := []byte{0xFF, 0xFE}
	for _, r := range "hé\n" {
		u16 = append(u16, byte(r), byte(r>>8))
	}
	now := time.Now()
	files := map[string][]byte{
		"big.csv": []byte(big.String()), "bom.txt": append([]byte{0xEF, 0xBB, 0xBF}, "hi\n"...), "u16.txt": u16,
		"bin.dat": {0, 1, 2, 3, 0, 5}, "data.csv.gz": gz.Bytes(), "sample.parquet": read("sample.parquet"),
		"sample.xlsx": read("sample.xlsx"), "noext": read("sample.parquet"),
	}
	var list []*fakeBlob
	for n, d := range files {
		list = append(list, &fakeBlob{name: n, size: int64(len(d)), data: d, tier: "Hot", btype: "BlockBlob", mod: now, created: now})
	}
	list = append(list, &fakeBlob{name: "cold.csv", size: 10, data: []byte("a,b\n1,2\n12"), tier: "Archive", btype: "BlockBlob", mod: now, created: now})
	f := newFake(map[string][]*fakeBlob{"p": list})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ctx := context.Background()
	get := func(name string) *preview {
		p, err := buildPreview(ctx, c, "p", name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return p
	}
	if p := get("big.csv"); p.Kind != "csv" || !p.Truncated || p.ReadBytes != previewText || !strings.HasSuffix(p.Text, "\n") || !strings.HasPrefix(p.Text, "0,row 0\n") {
		t.Errorf("big.csv: kind %s, truncated %v, read %d, ends with newline %v", p.Kind, p.Truncated, p.ReadBytes, strings.HasSuffix(p.Text, "\n"))
	}
	if p := get("bom.txt"); p.Text != "hi\n" || p.Encoding != "UTF-8 with BOM" || p.Truncated {
		t.Errorf("bom.txt: %q %s", p.Text, p.Encoding)
	}
	if p := get("u16.txt"); p.Text != "hé\n" || p.Encoding != "UTF-16 LE" {
		t.Errorf("u16.txt: %q %s", p.Text, p.Encoding)
	}
	if p := get("bin.dat"); p.Kind != "none" {
		t.Errorf("bin.dat: kind %s", p.Kind)
	}
	if p := get("data.csv.gz"); p.Kind != "csv" || p.Text != "a,b\n1,2\n" || !p.Gzip || p.Truncated {
		t.Errorf("data.csv.gz: %s %q gzip %v truncated %v", p.Kind, p.Text, p.Gzip, p.Truncated)
	}
	if p := get("cold.csv"); p.Kind != "none" || !strings.Contains(p.Note, "Archive") || p.ReadBytes != 0 {
		t.Errorf("cold.csv: %s %q read %d", p.Kind, p.Note, p.ReadBytes)
	}
	for _, name := range []string{"sample.parquet", "noext"} {
		p := get(name)
		pq := p.Parquet
		if p.Kind != "parquet" || pq == nil {
			t.Fatalf("%s: kind %s, note %q", name, p.Kind, p.Note)
		}
		if pq.Rows != 5 || pq.RowGroups != 2 || len(pq.Columns) != 6 || !strings.Contains(pq.CreatedBy, "parquet") {
			t.Errorf("%s: %d rows, %d row groups, %d columns, by %q", name, pq.Rows, pq.RowGroups, len(pq.Columns), pq.CreatedBy)
		}
		want := []struct {
			name, typ, logical, min, max string
			nulls                        int64
		}{
			{"id", "INT64", "", "1", "5", 0},
			{"name", "BYTE_ARRAY", "string", "alpha", "gamma", 2},
			{"price", "DOUBLE", "", "-3", "10.75", 0},
			{"day", "INT32", "date", "2023-12-31", "2024-06-30", 0},
			{"ts", "INT64", "timestamp (µs)", "2024-01-01 12:00:00.000000", "2024-01-05 08:30:00.000000", 0},
			{"flag", "BOOLEAN", "", "false", "true", 0},
		}
		for i, w := range want {
			if i >= len(pq.Columns) {
				break
			}
			g := pq.Columns[i]
			if g.Name != w.name || g.Type != w.typ || g.Logical != w.logical || g.Min != w.min || g.Max != w.max || g.Nulls != w.nulls || g.Codec != "Snappy" {
				t.Errorf("%s column %d: %+v, want %+v", name, i, g, w)
			}
		}
		if p.ReadBytes >= p.Size && p.Size > 4096 {
			t.Errorf("%s: read %d of %d bytes: should read only the footer", name, p.ReadBytes, p.Size)
		}
	}
	p := get("sample.xlsx")
	if p.Kind != "sheet" || p.Sheet == nil {
		t.Fatalf("sample.xlsx: kind %s, note %q", p.Kind, p.Note)
	}
	s := p.Sheet
	wantRows := [][]string{{"Order", "Customer", "Amount", "Paid"}, {"1001", "Acme", "12.5", "TRUE"}, {"1002", "Globex", "7", "FALSE"}, {"", "", "", "", "", "far"}}
	if s.Name != "Orders" || strings.Join(s.Sheets, ",") != "Orders,Notes" || fmt.Sprint(s.Rows) != fmt.Sprint(wantRows) {
		t.Errorf("sample.xlsx: sheet %q of %v, rows %q", s.Name, s.Sheets, s.Rows)
	}
}

// TestEditSave writes a text blob again and checks that only its content
// changed: content type, metadata, index tags, tier and MD5 are kept; a stale
// ETag is refused; a snapshot is taken first when asked.
func TestEditSave(t *testing.T) {
	now := time.Now()
	orig := []byte("id,name\n1,alpha\n")
	b := &fakeBlob{name: "dir/data.csv", size: int64(len(orig)), data: orig, tier: "Cool", btype: "BlockBlob", ctype: "text/csv", mod: now, created: now,
		meta: map[string]string{"owner": "data-team"}, tags: map[string]string{"project": "x"}}
	arch := &fakeBlob{name: "old.csv", size: 4, data: []byte("a,b\n"), tier: "Archive", btype: "BlockBlob", mod: now, created: now}
	f := newFake(map[string][]*fakeBlob{"c": {b, arch}})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ctx := context.Background()
	h, err := c.blobProps(ctx, "c", "dir/data.csv")
	if err != nil {
		t.Fatal(err)
	}
	etag := h.Get("ETag")
	text := "id,name\n1,\"alpha, beta\"\n"
	res, err := saveText(ctx, c, false, editSave{Cont: "c", Path: "dir/data.csv", ETag: etag, Text: text, BOM: true, Snapshot: true})
	if err != nil || res.Conflict {
		t.Fatalf("save: %v %+v", err, res)
	}
	want := append([]byte{0xEF, 0xBB, 0xBF}, text...)
	sum := md5.Sum(want)
	if !bytes.Equal(b.data, want) || b.ctype != "text/csv" || b.meta["owner"] != "data-team" || b.tags["project"] != "x" || b.tier != "Cool" || !bytes.Equal(b.md5, sum[:]) || b.snapshots != 1 {
		t.Errorf("after save: data %q, type %q, meta %v, tags %v, tier %q, md5 ok %v, snapshots %d", b.data, b.ctype, b.meta, b.tags, b.tier, bytes.Equal(b.md5, sum[:]), b.snapshots)
	}
	if res.ETag == etag || res.Size != int64(len(want)) {
		t.Errorf("result: %+v", res)
	}
	// The old ETag no longer matches: the save is refused and nothing changes.
	before := append([]byte(nil), b.data...)
	res2, err := saveText(ctx, c, false, editSave{Cont: "c", Path: "dir/data.csv", ETag: etag, Text: "changed"})
	if err != nil || !res2.Conflict || !bytes.Equal(b.data, before) {
		t.Errorf("stale save: %v %+v, data %q", err, res2, b.data)
	}
	ha, _ := c.blobProps(ctx, "c", "old.csv")
	if _, err := saveText(ctx, c, false, editSave{Cont: "c", Path: "old.csv", ETag: ha.Get("ETag"), Text: "x"}); err == nil || string(arch.data) != "a,b\n" {
		t.Errorf("an Archive blob was written: %v", err)
	}
}

// TestUpload writes a small file in one request and a large one in blocks, and
// checks content, MD5, type and tier; an existing name is kept unless replacing.
func TestUpload(t *testing.T) {
	f := newFake(map[string][]*fakeBlob{"up": {}})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ctx := context.Background()
	small := []byte("hello,world\n")
	big := make([]byte, 2*uploadBlock+123)
	for i := range big {
		big[i] = byte(i * 31)
	}
	for _, tc := range []struct {
		name, tier string
		data       []byte
	}{{"a/small.csv", "", small}, {"a/b/big.parquet", "Cool", big}} {
		n, _, _, err := uploadStream(ctx, c, "up", tc.name, bytes.NewReader(tc.data), int64(len(tc.data)), tc.tier, false)
		if err != nil || n != int64(len(tc.data)) {
			t.Fatalf("%s: %d bytes, %v", tc.name, n, err)
		}
		_, b := f.find("up", tc.name)
		sum := md5.Sum(tc.data)
		if b == nil || !bytes.Equal(b.data, tc.data) || !bytes.Equal(b.md5, sum[:]) || b.tier != tc.tier || b.ctype == "" {
			t.Errorf("%s: stored %v, md5 ok %v, tier %q, type %q", tc.name, b != nil && bytes.Equal(b.data, tc.data), b != nil && bytes.Equal(b.md5, sum[:]), b.tier, b.ctype)
		}
	}
	if _, b := f.find("up", "a/small.csv"); b.ctype != "text/csv" {
		t.Errorf("content type %q", b.ctype)
	}
	// The same names again: refused without replace, written with it.
	for _, name := range []string{"a/small.csv", "a/b/big.parquet"} {
		data := small
		if strings.HasSuffix(name, "parquet") {
			data = big
		}
		_, _, _, err := uploadStream(ctx, c, "up", name, bytes.NewReader(data), int64(len(data)), "", false)
		var re *azcore.ResponseError
		if !errors.As(err, &re) || (re.StatusCode != 409 && re.StatusCode != 412) {
			t.Errorf("%s again without replace: %v", name, err)
		}
	}
	if _, _, _, err := uploadStream(ctx, c, "up", "a/small.csv", bytes.NewReader([]byte("new\n")), 4, "", true); err != nil {
		t.Errorf("replace: %v", err)
	}
	if _, b := f.find("up", "a/small.csv"); string(b.data) != "new\n" {
		t.Errorf("after replace: %q", b.data)
	}
}

// TestDiagnostics plants one example of each layout problem and checks that
// each is found, with exact numbers, and nothing else is.
func TestDiagnostics(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	old := now.AddDate(0, -3, 0)
	var list []*fakeBlob
	add := func(name string, size int64, mod time.Time) {
		list = append(list, &fakeBlob{name: name, size: size, tier: "Hot", btype: "BlockBlob", mod: mod, created: mod})
	}
	for i := 0; i < 600; i++ { // 600 Parquet files of 40 KB: fragmented
		add(fmt.Sprintf("bronze/events/part-%05d.parquet", i), 40_000, now)
	}
	for d := 1; d <= 10; d++ { // daily partitions, 5 December missing
		if d != 5 {
			add(fmt.Sprintf("sales/year=2026/month=12/day=%02d/data.parquet", d), 50<<20, now)
		}
	}
	add("skew/customer=a/x.parquet", 900<<20, now) // one partition with 90%
	add("skew/customer=b/x.parquet", 50<<20, now)
	add("skew/customer=c/x.parquet", 50<<20, now)
	for d := 0; d < 14; d++ { // a daily export, 1 December missing, last on 8 December
		day := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d)
		if day.Day() != 1 {
			add("exports/orders_"+day.Format("2006-01-02")+".csv", 1000, now)
		}
	}
	for d := 0; d < 30; d++ { // backups piling up
		add("backups/db_backup_"+time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d).Format("20060102")+"_0300.bak", 1<<20, now)
	}
	add("data/x.csv", 0, now) // empty data file
	add("data/_SUCCESS", 0, now)
	add("data/bad.parquet", 4, now) // too small to be Parquet
	add("data/fine.csv", 10, now)
	add("logs/app1.log", 800<<20, old) // 1.5 GiB of uncompressed text
	add("logs/app2.log", 736<<20, old)
	f := newFake(map[string][]*fakeBlob{"lake": list})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 8)
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 50, now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "lake", kind: kindContainer, cont: "lake"}
	s.run(ctx, []*node{root}, 8)
	finalize(root)
	d := computeDiagnostics(root, ix, now)
	if !d.Complete || d.Day != "2026-12-12" {
		t.Errorf("complete %v, day %s", d.Complete, d.Day)
	}
	if len(d.Small) != 1 || d.Small[0].Path != "bronze/events" || d.Small[0].Files != 600 || !d.Small[0].Columnar {
		t.Errorf("small files: %+v", d.Small)
	}
	parts := map[string]partFinding{}
	for _, p := range d.Partitions {
		parts[p.Path] = p
	}
	if p := parts["sales"]; p.Cadence != "daily" || p.Parts != 9 || p.Missing != 1 || strings.Join(p.MissingEx, ",") != "2026-12-05" || p.Last != "2026-12-10" || p.StaleDays != 2 {
		t.Errorf("sales partitions: %+v", p)
	}
	if p := parts["skew"]; p.Key != "customer" || p.TopName != "customer=a" || p.TopShare < 0.89 || p.TopShare > 0.91 {
		t.Errorf("skew: %+v", p)
	}
	series := map[string]seriesFinding{}
	for _, s := range d.Series {
		series[s.Pattern] = s
	}
	if s := series["orders_{date}.csv"]; s.Files != 13 || s.Cadence != "daily" || s.Missing != 1 || s.Last != "2026-12-08" || s.StaleDays != 4 || s.Backup {
		t.Errorf("export series: %+v (all: %v)", s, d.Series)
	}
	if s := series["db_backup_{date}{time}.bak"]; s.Files != 30 || !s.Backup || s.Bytes != 30<<20 {
		t.Errorf("backup series: %+v", s)
	}
	if len(d.Empty) != 1 || d.Empty[0].Path != "data" || d.Empty[0].Files != 2 {
		t.Errorf("empty files: %+v", d.Empty)
	}
	if len(d.Uncompressed) != 1 || d.Uncompressed[0].Path != "logs" || d.Uncompressed[0].Bytes != 1536<<20 || d.Uncompressed[0].OldBytes != 1536<<20 {
		t.Errorf("uncompressed: %+v", d.Uncompressed)
	}
}

// TestAdaptiveConcurrency scans an account that takes only 8 requests at a
// time with 64 workers: the scan must back off, finish, and count exactly.
func TestAdaptiveConcurrency(t *testing.T) {
	defer func(a, b time.Duration) { retryDelay, walkRetry = a, b }(retryDelay, walkRetry)
	retryDelay, walkRetry = 5*time.Millisecond, 5*time.Millisecond
	data := sampleData()
	f := newFake(data)
	f.capacity = 8
	f.latency = 5 * time.Millisecond
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 64)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 1000, time.Now().Unix(), cancel)
	root := &node{name: "media", kind: kindContainer, cont: "media"}
	s.run(ctx, []*node{root}, 64)
	finalize(root)
	want, blobs, _ := expectations(data, "media", "")
	limit, _, throttles := c.lim.State()
	if root.total.size != want || root.total.count != blobs || s.errs.Load() != 0 {
		t.Errorf("got %d bytes in %d blobs with %d failed folders; want %d in %d", root.total.size, root.total.count, s.errs.Load(), want, blobs)
	}
	if throttles == 0 || limit >= 64 {
		t.Errorf("limiter didn't back off: limit %d, %d busy answers", limit, throttles)
	}
	t.Logf("busy answers %d, limit at the end %d, most in flight %d", throttles, limit, f.maxInflight.Load())
}

// TestLifecycleSimulation runs rules over blobs of known ages and tiers,
// versions and snapshots, and checks each action lands where Azure's rules say.
func TestLifecycleSimulation(t *testing.T) {
	now := time.Now()
	ago := func(d int) time.Time { return now.Add(-time.Duration(d) * 24 * time.Hour) }
	bl := func(name string, size int64, tier string, age int, mut func(b *fakeBlob)) *fakeBlob {
		b := &fakeBlob{name: name, size: size, tier: tier, btype: "BlockBlob", mod: ago(age), created: ago(age)}
		if mut != nil {
			mut(b)
		}
		return b
	}
	ver := func(age int, current bool) func(b *fakeBlob) {
		return func(b *fakeBlob) { b.version, b.current = ago(age).UTC().Format(time.RFC3339Nano), current }
	}
	data := map[string][]*fakeBlob{"c": {
		bl("data/a.csv", 100, "Hot", 400, nil),          // older than delete: deleted
		bl("data/b.csv", 200, "Hot", 100, nil),          // past archive: archived
		bl("data/c.csv", 300, "Hot", 40, nil),           // past cool: cooled
		bl("data/d.csv", 400, "Hot", 10, nil),           // too young: stays
		bl("data/e.csv", 500, "Cool", 100, nil),         // already Cool, past archive: archived
		bl("data/f.csv", 600, "Archive", 200, nil),      // already Archive: stays
		bl("data/v.csv", 10, "Hot", 10, ver(10, false)), // a version 10 days old: deleted
		bl("data/v.csv", 20, "Hot", 2, ver(2, false)),   // 2 days old: kept
		bl("data/v.csv", 30, "Hot", 1, ver(1, true)),    // the current version, 1 day old: stays
		bl("data/s.csv", 7, "Hot", 40, func(b *fakeBlob) { b.snapshot = ago(40).UTC().Format(time.RFC3339Nano) }), // snapshot 40 days: deleted
		bl("data/s.csv", 8, "Hot", 1, nil),
		bl("data/z.csv", 9, "Hot", 500, func(b *fakeBlob) { b.deleted = true }),        // soft-deleted: left alone
		bl("logs/old.log", 1000, "Hot", 45, nil),                                       // only the logs rule deletes this
		bl("data/disk.vhd", 5000, "", 400, func(b *fakeBlob) { b.btype = "PageBlob" }), // the policy is for block blobs: untouched
	}}
	f := newFake(data)
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "versions,snapshots,deleted", 1000, now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "c", kind: kindContainer, cont: "c"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	rules := []lcRule{
		{Name: "data", Prefixes: []string{"c/data/"}, Cool: 30, Archive: 90, Delete: 365, Versions: 7, Snaps: 30},
		{Name: "logs", Prefixes: []string{"c/logs/"}, Delete: 30},
	}
	sim, err := simulateLifecycle(root, ix, rules, true, now)
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, a lcAction, count, bytes int64) {
		if a.Count != count || a.Bytes != bytes {
			t.Errorf("%s: %d items, %d bytes; want %d, %d", what, a.Count, a.Bytes, count, bytes)
		}
	}
	check("delete", sim.Delete, 2, 1100) // a.csv and logs/old.log
	check("archive", sim.ToArchive, 2, 700)
	check("cool", sim.ToCool, 1, 300)
	check("cold", sim.ToCold, 0, 0)
	check("versions deleted", sim.DelVersions, 1, 10)
	check("versions kept", sim.KeptVersions, 1, 20)
	check("snapshots deleted", sim.DelSnapshots, 1, 7)
	if !ruleNameOK("deleteOldVersions") || ruleNameOK("delete-old-versions") {
		t.Error("rule names: letters and digits only")
	}
	pol, _ := json.Marshal(sim.Policy)
	for _, want := range []string{`"prefixMatch":["c/data/"]`, `"tierToArchive":{"daysAfterModificationGreaterThan":90}`, `"version":{"delete":{"daysAfterCreationGreaterThan":7}}`, `"blobTypes":["blockBlob"]`} {
		if !strings.Contains(string(pol), want) {
			t.Errorf("policy lacks %s: %s", want, pol)
		}
	}
}

// TestLifecycleApply merges new rules into the account's policy through a fake
// Resource Manager: the rules it had stay, a same-named one is replaced.
func TestLifecycleApply(t *testing.T) {
	var put []byte
	arm := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/managementPolicies/default") || r.Header.Get("Authorization") != "Bearer fake-token" {
			http.Error(w, "unexpected", 400)
			return
		}
		if r.Method == http.MethodPut {
			put, _ = io.ReadAll(r.Body)
			w.Write(put)
			return
		}
		w.Write([]byte(`{"properties":{"policy":{"rules":[{"enabled":true,"name":"keep-me","type":"Lifecycle","definition":{"actions":{"baseBlob":{"delete":{"daysAfterModificationGreaterThan":999}}},"filters":{"blobTypes":["blockBlob"]}}},{"enabled":true,"name":"versions","type":"Lifecycle","definition":{"actions":{},"filters":{"blobTypes":["blockBlob"]}}}]}}}`))
	}))
	defer arm.Close()
	defer func(b string, tr policy.Transporter) { armBase, armTransport = b, tr }(armBase, armTransport)
	armBase, armTransport = arm.URL, arm.Client()
	a := newARM(&fakeCred{})
	_, before, existed, err := a.applyLifecycle(context.Background(), "/subscriptions/s/resourceGroups/g/providers/Microsoft.Storage/storageAccounts/x", []lcRule{{Name: "versions", Versions: 7}})
	if err != nil {
		t.Fatal(err)
	}
	if !existed || !strings.Contains(string(before), `"keep-me"`) || !strings.Contains(string(before), `"daysAfterModificationGreaterThan":999`) {
		t.Errorf("the policy before, kept for undo: existed %v, %s", existed, before)
	}
	var body struct {
		Properties struct {
			Policy struct {
				Rules []map[string]any `json:"rules"`
			} `json:"policy"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(put, &body); err != nil {
		t.Fatalf("%v: %s", err, put)
	}
	rules := body.Properties.Policy.Rules
	if len(rules) != 2 || rules[0]["name"] != "keep-me" || rules[1]["name"] != "versions" || !strings.Contains(string(put), `"daysAfterCreationGreaterThan":7`) {
		t.Errorf("merged policy: %s", put)
	}
}

// TestDeltaInventory finds Delta tables in a listing and measures them: data,
// log, partitions, versions, checkpoints, and what needs maintenance.
func TestDeltaInventory(t *testing.T) {
	now := time.Now()
	ago := func(d int) time.Time { return now.Add(-time.Duration(d) * 24 * time.Hour) }
	var blobs []*fakeBlob
	put := func(name string, size int64, age int) {
		blobs = append(blobs, &fakeBlob{name: name, size: size, tier: "Hot", btype: "BlockBlob", mod: ago(age), created: ago(age)})
	}
	// sales: partitioned by date, 3 x 30 small files, 121 commits, last checkpoint at 10.
	for d := 1; d <= 3; d++ {
		for f := 0; f < 30; f++ {
			put(fmt.Sprintf("sales/date=2026-01-0%d/part-%05d.snappy.parquet", d, f), 1<<20, 2)
		}
	}
	put("sales/date=2026-01-01/deletion_vector_0a1b.bin", 300, 2)
	put("sales/_change_data/cdc-00000.parquet", 5000, 2)
	for v := 0; v <= 120; v++ {
		put(fmt.Sprintf("sales/_delta_log/%020d.json", v), 2000, 120-v)
	}
	put("sales/_delta_log/00000000000000000010.checkpoint.parquet", 9000, 110)
	put("sales/metadata/v1.metadata.json", 700, 2) // Iceberg metadata, as Fabric keeps it
	put("sales/metadata/version-hint.text", 1, 2)
	put("sales/_delta_log/_last_checkpoint", 50, 110)
	// archive: 3 big files, last written 200 days ago, a two-part checkpoint.
	for f := 0; f < 3; f++ {
		put(fmt.Sprintf("archive/part-%05d.parquet", f), 200<<20, 200)
	}
	put("archive/_delta_log/00000000000000000000.json", 900, 201)
	put("archive/_delta_log/00000000000000000001.json", 900, 200)
	put("archive/_delta_log/00000000000000000001.checkpoint.0000000001.0000000002.parquet", 100, 200)
	put("archive/_delta_log/00000000000000000001.checkpoint.0000000002.0000000002.parquet", 100, 200)
	// tmp: a leftover with an empty log (as Synapse leaves in _$azuretmpfolder$).
	put("tmp/_delta_log/.tmp.crc", 10, 3)
	put("tmp/part-00000.snappy.parquet", 500, 3)
	// raw: not a table, and its small files are an ordinary finding.
	for f := 0; f < 120; f++ {
		put(fmt.Sprintf("raw/f%03d.parquet", f), 1000, 3)
	}
	f := newFake(map[string][]*fakeBlob{"lake": blobs})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 1000, now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "lake", kind: kindContainer, cont: "lake"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	d := computeDiagnostics(root, ix, now)
	if len(d.Delta) != 3 {
		t.Fatalf("found %d Delta tables, want 3: %+v", len(d.Delta), d.Delta)
	}
	byPath := map[string]deltaTable{}
	for _, x := range d.Delta {
		byPath[x.Path] = x
	}
	sales, arch := byPath["sales"], byPath["archive"]
	if sales.DataFiles != 90 || sales.DataBytes != 90<<20 || sales.SmallFiles != 90 || sales.DVFiles != 1 || sales.CDFBytes != 5000 {
		t.Errorf("sales data: %+v", sales)
	}
	if sales.IcebergFiles != 2 || sales.IcebergBytes != 701 {
		t.Errorf("sales Iceberg metadata: %d files, %d bytes", sales.IcebergFiles, sales.IcebergBytes)
	}
	if sales.Bytes != 90<<20+300+5000 || sales.LogFiles != 123 || sales.Commits != 121 || sales.Version != 120 || sales.FirstVersion != 0 || sales.Checkpoint != 10 || sales.Checkpoints != 1 {
		t.Errorf("sales log: %+v", sales)
	}
	if strings.Join(sales.PartKeys, ",") != "date" || sales.Parts != 3 {
		t.Errorf("sales partitions: %v %d", sales.PartKeys, sales.Parts)
	}
	if strings.Join(sales.Issues, ",") != "optimize,checkpoint" {
		t.Errorf("sales issues: %v", sales.Issues)
	}
	if arch.DataFiles != 3 || arch.SmallFiles != 0 || arch.Version != 1 || arch.Checkpoint != 1 || arch.Checkpoints != 1 || strings.Join(arch.Issues, ",") != "stale" {
		t.Errorf("archive: %+v", arch)
	}
	if len(d.Small) != 1 || d.Small[0].Path != "raw" {
		t.Errorf("small-file findings should hold only raw: %+v", d.Small)
	}
	if tmp := byPath["tmp"]; strings.Join(tmp.Issues, ",") != "empty" || tmp.Version != -1 || tmp.DataFiles != 1 {
		t.Errorf("tmp: %+v", tmp)
	}
	// Its log reads as no table: every file unused.
	tn, _ := find(root, "lake", "tmp")
	rep, err := readDeltaLog(context.Background(), c, tn, ix, now.Add(30*24*time.Hour), 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.NoCommits || rep.Untracked.Files != 1 || rep.VacuumNow.Files != 1 || rep.Current.Files != 0 {
		t.Errorf("empty log: %+v", rep)
	}
}

// TestOneLake lists a Fabric workspace through a fake Fabric API and a fake
// OneLake: workspaces with their capacity's region, storage items only, and a
// Lakehouse scanned through DFS listings with its shortcut left unscanned.
func TestOneLake(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	put := func(name string, size int64) *fakeBlob {
		return &fakeBlob{name: name, size: size, tier: "Hot", btype: "BlockBlob", mod: now.Add(-48 * time.Hour), created: now.Add(-72 * time.Hour)}
	}
	var blobs []*fakeBlob
	for v := 0; v < 3; v++ {
		blobs = append(blobs, put(fmt.Sprintf("Sales.Lakehouse/Tables/orders/_delta_log/%020d.json", v), 900))
	}
	for i := 0; i < 7; i++ {
		blobs = append(blobs, put(fmt.Sprintf("Sales.Lakehouse/Tables/orders/part-%05d.snappy.parquet", i), 1<<20))
	}
	blobs = append(blobs, put("Sales.Lakehouse/Files/raw/a.csv", 5000), put("Sales.Lakehouse/Files/raw/b.csv", 7000))
	blobs = append(blobs, put("Monthly.Report/definition.pbir", 10)) // listed at the workspace root, refused inside
	// A shortcut's target data, which a scan must not list or count.
	for i := 0; i < 50; i++ {
		blobs = append(blobs, put(fmt.Sprintf("Sales.Lakehouse/Tables/ext_customers/part-%05d.parquet", i), 10<<20))
	}
	f := newFake(map[string][]*fakeBlob{"Sales WS": blobs})
	f.maxPage = 4 // DFS continuation tokens are followed
	f.virtualIceberg = true
	lake := httptest.NewServer(f)
	defer lake.Close()

	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-token" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/v1/workspaces" && r.URL.Query().Get("continuationToken") == "":
			w.Write([]byte(`{"value":[{"id":"w1","displayName":"Sales WS","type":"Workspace","capacityId":"C1"}],"continuationToken":"p2"}`))
		case r.URL.Path == "/v1/workspaces":
			w.Write([]byte(`{"value":[{"id":"w2","displayName":"Reports","type":"Workspace"},{"id":"w3","displayName":"Trial","type":"Workspace","capacityId":"T9"}]}`))
		case r.URL.Path == "/v1/capacities":
			w.Write([]byte(`{"value":[{"id":"c1","displayName":"F8 capacity","sku":"F8","region":"South Africa North"}]}`))
		case r.URL.Path == "/v1/workspaces/w3":
			w.Write([]byte(`{"id":"w3","capacityRegion":"West Europe"}`))
		case r.URL.Path == "/v1/workspaces/w1/items":
			w.Write([]byte(`{"value":[{"id":"i1","displayName":"Sales","type":"Lakehouse"},{"id":"i2","displayName":"Monthly","type":"Report"},{"id":"i3","displayName":"Sales","type":"SQLEndpoint"}]}`))
		case r.URL.Path == "/v1/workspaces/w1/items/i1/shortcuts":
			w.Write([]byte(`{"value":[{"name":"ext_customers","path":"Tables","target":{"type":"AdlsGen2","adlsGen2":{"location":"https://other.dfs.core.windows.net","subpath":"/crm/customers","connectionId":"x"}}}]}`))
		default:
			http.Error(w, "unexpected "+r.URL.Path, 404)
		}
	}))
	defer api.Close()
	defer func(b, ob, od string, tr policy.Transporter) {
		fabricBase, oneLakeBlob, oneLakeDFS, armTransport = b, ob, od, tr
	}(fabricBase, oneLakeBlob, oneLakeDFS, armTransport)
	fabricBase, armTransport = api.URL+"/v1", api.Client()
	oneLakeBlob, oneLakeDFS = lake.URL+"/onelake/", lake.URL+"/onelake/"

	ctx := context.Background()
	fc := newAPIClient(&fakeCred{}, fabricScope)
	ws, err := fabricWorkspaces(ctx, fc)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 3 || ws[0].Name != "Sales WS" || ws[0].Region != "southafricanorth" || ws[0].SKU != "F8" || ws[2].Name != "Reports" || ws[2].Capacity != "" {
		t.Errorf("workspaces: %+v", ws)
	}
	if ws[1].Name != "Trial" || ws[1].Region != "westeurope" || ws[1].Location != "West Europe" {
		t.Errorf("a trial capacity's region comes from the workspace: %+v", ws[1])
	}
	items, err := fabricItems(ctx, fc, "w1")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Type != "Lakehouse" {
		t.Errorf("items, storage ones only: %+v", items)
	}
	sc, err := fabricShortcuts(ctx, fc, "w1", "i1", "Sales.Lakehouse")
	if err != nil {
		t.Fatal(err)
	}
	if len(sc) != 1 || sc[0].Path != "Sales.Lakehouse/Tables/ext_customers" || !strings.Contains(sc[0].Target, "other.dfs.core.windows.net") {
		t.Errorf("shortcuts: %+v", sc)
	}

	// The scan, as connectFabric sets it up.
	c := newOneLakeClient(nil, 4, oneLakeBlob, oneLakeDFS)
	c.skip = map[string]bool{"Sales WS/" + sc[0].Path + "/": true}
	ix, err := newBlobIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s := newScanner(c, "", 1000, now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "Sales.Lakehouse", kind: kindFolder, cont: "Sales WS", prefix: "Sales.Lakehouse/"}
	s.run(sctx, []*node{root}, 4)
	finalize(root)
	want := int64(3*900 + 7<<20 + 5000 + 7000)
	if root.total.size != want || root.total.count != 12 {
		t.Errorf("scanned %d bytes in %d files; want %d in 12 (the shortcut's data left out)", root.total.size, root.total.count, want)
	}
	ext, _ := find(root, "Sales WS", "Sales.Lakehouse/Tables/ext_customers")
	if ext == nil || ext.total.count != 0 {
		t.Errorf("the shortcut should show as an empty folder: %+v", ext)
	}
	orders, _ := find(root, "Sales WS", "Sales.Lakehouse/Tables/orders")
	if orders == nil || orders.total.count != 10 {
		t.Fatalf("orders: %+v", orders)
	}
	var created int64
	ix.each(orders.idx, new([]byte), func(r *record) {
		if strings.HasSuffix(r.name, ".parquet") {
			created = r.created
		}
	})
	if created != now.Add(-72*time.Hour).Unix() {
		t.Errorf("creation time from the Windows file time: %d, want %d", created, now.Add(-72*time.Hour).Unix())
	}
	d := computeDiagnostics(root, ix, now)
	if len(d.Delta) != 1 || d.Delta[0].Path != "Sales.Lakehouse/Tables/orders" || d.Delta[0].Version != 2 {
		t.Errorf("Delta in OneLake: %+v", d.Delta)
	}
	// A whole workspace: the report's folder is empty, not a failure.
	ws2 := &node{name: "Sales WS", kind: kindContainer, cont: "Sales WS"}
	s2 := newScanner(c, "", 1000, now.Unix(), cancel)
	s2.run(sctx, []*node{ws2}, 4)
	finalize(ws2)
	rep, _ := find(ws2, "Sales WS", "Monthly.Report")
	if rep == nil || rep.failed || rep.total.count != 0 || ws2.total.size != want {
		t.Errorf("workspace scan: %d bytes (want %d), report folder %+v", ws2.total.size, want, rep)
	}
	// Writes are refused on a OneLake connection.
	if readOnly(&connection{Fabric: &fabricTarget{}}) == nil || readOnly(&connection{}) != nil {
		t.Error("OneLake connections must be read-only")
	}
}

func TestRegexSearch(t *testing.T) {
	m := matcher(`/evt-00000[0-4]\.json$/`)
	if !m("evt-000003.json", "flat/events/evt-000003.json") || m("evt-000005.json", "flat/events/evt-000005.json") || m("x", "flat/events/evt-000003.json.bak") {
		t.Error("regex matching")
	}
	if !matcher(`/EVENTS\/evt/`)("evt-1.json", "flat/events/evt-1.json") {
		t.Error("regex should ignore case and match the full path")
	}
	if _, ok, err := regexOf("/a(/"); !ok || err == nil {
		t.Error("an invalid pattern must be reported")
	}
	if _, ok, _ := regexOf("reports/2024"); ok {
		t.Error("a path with slashes is not a pattern")
	}
}

// TestCompressionMeasured gzips a sample of a folder's text files and applies
// the measured ratio to the folder.
func TestCompressionMeasured(t *testing.T) {
	now := time.Now()
	var blobs []*fakeBlob
	var csvBytes int64
	for i := 0; i < 20; i++ {
		var sb strings.Builder
		for r := 0; r < 2000; r++ {
			fmt.Fprintf(&sb, "%d,customer %d,Durban,%d.00,paid\n", i*2000+r, r%50, r%900)
		}
		data := []byte(sb.String())
		csvBytes += int64(len(data))
		blobs = append(blobs, &fakeBlob{name: fmt.Sprintf("exports/day-%02d.csv", i), data: data, size: int64(len(data)), tier: "Hot", btype: "BlockBlob", mod: now, created: now})
	}
	blobs = append(blobs, &fakeBlob{name: "exports/archive.zip", size: 5000, tier: "Hot", btype: "BlockBlob", mod: now, created: now})
	f := newFake(map[string][]*fakeBlob{"c": blobs})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ix, _ := newBlobIndex()
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 1000, now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "c", kind: kindContainer, cont: "c"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	n, _ := find(root, "c", "exports")
	rep, err := measureCompression(context.Background(), c, n, ix)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Files != compressFiles || rep.TextFiles != 20 || rep.TextBytes != csvBytes {
		t.Errorf("sampled %d of %d text files, %d bytes (want %d of 20, %d)", rep.Files, rep.TextFiles, rep.TextBytes, compressFiles, csvBytes)
	}
	if rep.ReadBytes <= 0 || rep.Ratio <= 0 || rep.Ratio > 0.5 || rep.SavedBytes != int64(float64(csvBytes)*(1-rep.Ratio)) {
		t.Errorf("ratio %.3f, read %d, saved %d", rep.Ratio, rep.ReadBytes, rep.SavedBytes)
	}
}

// TestSchemaDrift reads the footers of Parquet files written over time with
// two schemas, and finds when and how the schema changed.
func TestSchemaDrift(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	oldF, err := os.ReadFile("testdata/sample.parquet")
	if err != nil {
		t.Fatal(err)
	}
	newF, err := os.ReadFile("../parquet/testdata/pq/plain_snappy_v1.parquet")
	if err != nil {
		t.Fatal(err)
	}
	pq := func(name string, data []byte, days int) *fakeBlob {
		m := now.Add(-time.Duration(days) * 24 * time.Hour)
		return &fakeBlob{name: name, data: data, size: int64(len(data)), tier: "Hot", btype: "BlockBlob", mod: m, created: m}
	}
	blobs := []*fakeBlob{
		pq("sales/2026/01/a.parquet", oldF, 40), pq("sales/2026/02/b.parquet", oldF, 30), pq("sales/2026/03/c.parquet", oldF, 20),
		pq("sales/2026/04/d.parquet", newF, 10), pq("sales/2026/05/e.parquet", newF, 1),
		pq("sales/notes.txt", []byte("not parquet"), 5),
	}
	f := newFake(map[string][]*fakeBlob{"c": blobs})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	ix, _ := newBlobIndex()
	defer ix.close()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := newScanner(c, "", 1000, now.Unix(), cancel)
	s.idx = ix
	root := &node{name: "c", kind: kindContainer, cont: "c"}
	s.run(ctx, []*node{root}, 4)
	finalize(root)
	n, _ := find(root, "c", "sales")
	rep, err := measureDrift(context.Background(), c, n, ix)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 5 || rep.Sampled != 5 || len(rep.Schemas) != 2 || len(rep.Changes) != 1 {
		t.Fatalf("drift: %d files, %d sampled, %d schemas, %d changes", rep.Total, rep.Sampled, len(rep.Schemas), len(rep.Changes))
	}
	ch := rep.Changes[0]
	if ch.When != now.Add(-10*24*time.Hour).Unix() || len(ch.Added) == 0 || len(ch.Removed) == 0 {
		t.Errorf("change: %+v", ch)
	}
	if rep.Schemas[0].Files != 3 || rep.Schemas[1].Files != 2 || !strings.Contains(strings.Join(ch.Added, ","), "i64 (INT64") || rep.Alternating {
		t.Errorf("schemas: %+v; added %v; alternating %v", rep.Schemas, ch.Added, rep.Alternating)
	}
	// An old-schema file written after the new ones: alternating, still one change.
	f.mu.Lock()
	f.conts["c"] = append(f.conts["c"], pq("sales/2026/06/f.parquet", oldF, 0))
	sort.SliceStable(f.conts["c"], func(i, j int) bool { return f.conts["c"][i].name < f.conts["c"][j].name })
	f.mu.Unlock()
	ix2, _ := newBlobIndex()
	defer ix2.close()
	s2 := newScanner(c, "", 1000, now.Unix(), cancel)
	s2.idx = ix2
	root2 := &node{name: "c", kind: kindContainer, cont: "c"}
	s2.run(ctx, []*node{root2}, 4)
	finalize(root2)
	n2, _ := find(root2, "c", "sales")
	rep, err = measureDrift(context.Background(), c, n2, ix2)
	if err != nil || len(rep.Changes) != 1 || !rep.Alternating {
		t.Errorf("alternating schemas: %v, %d changes, alternating %v", err, len(rep.Changes), rep.Alternating)
	}
}

// TestMain keeps every test's saved scans in a temporary folder, never in the
// user's own app-data folder.
func TestMain(m *testing.M) {
	// The licence texts the wastegate command embeds, as Main would set them.
	lic, _ := os.ReadFile(filepath.Join("..", "..", "LICENSE"))
	notes, _ := os.ReadFile(filepath.Join("..", "..", "THIRD_PARTY_NOTICES.txt"))
	licenseText, thirdPartyNotices = string(lic), string(notes)
	// Tests never write into the real app data: saved scans and the action log
	// go to folders of their own.
	dir, err := os.MkdirTemp("", "wastegate-scans-")
	if err == nil {
		os.Setenv("WASTEGATE_SCANS_DIR", dir)
	}
	adir, err := os.MkdirTemp("", "wastegate-actions-")
	if err == nil {
		os.Setenv("WASTEGATE_ACTIONS_DIR", adir)
	}
	if hostileFake {
		retryDelay, walkRetry = 5*time.Millisecond, 5*time.Millisecond
	}
	code := m.Run()
	if dir != "" {
		os.RemoveAll(dir)
	}
	if adir != "" {
		os.RemoveAll(adir)
	}
	os.Exit(code)
}

// TestSavedScanAndCompare saves a scan, reopens it with every number intact,
// then changes the account and compares: exactly one blob added, one deleted,
// one modified.
func TestSavedScanAndCompare(t *testing.T) {
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	now := time.Now().Add(-time.Hour)
	mk := func(name string, size int64) *fakeBlob {
		return &fakeBlob{name: name, size: size, tier: "Hot", btype: "BlockBlob", mod: now, created: now}
	}
	f := newFake(map[string][]*fakeBlob{"c": {mk("a/keep.csv", 100), mk("a/gone.csv", 50), mk("a/grow.csv", 10), mk("b/x.bin", 7)}})
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	scan := func(at time.Time) *result {
		ix, err := newBlobIndex()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		s := newScanner(c, "", 1000, at.Unix(), cancel)
		s.idx = ix
		root := &node{name: "c", kind: kindContainer, cont: "c"}
		s.run(ctx, []*node{root}, 4)
		finalize(root)
		return &result{root: root, account: "acct", scope: "acct/c", started: at, idx: ix, topFiles: 1000}
	}
	first := scan(time.Now().Add(-2 * time.Hour))
	defer first.idx.close()
	if err := saveScan(first); err != nil {
		t.Fatal(err)
	}
	list := savedFor("acct/c")
	if len(list) != 1 || list[0].Blobs != 4 || list[0].Bytes != 167 {
		t.Fatalf("saved: %+v", list)
	}
	back, err := loadSaved("acct/c", list[0].Stamp, true)
	if err != nil {
		t.Fatal(err)
	}
	defer back.idx.close()
	if back.root.total != first.root.total || search(back.root, searchQuery{Limit: 100}, back.idx).Total != 4 {
		t.Errorf("reloaded scan differs: %+v vs %+v", back.root.total, first.root.total)
	}
	if a, _ := find(back.root, "c", "a"); a == nil || a.total.count != 3 {
		t.Errorf("reloaded tree: folder a %+v", a)
	}
	// Change the account: add, delete, grow one blob each.
	f.mu.Lock()
	cont := f.conts["c"]
	for i, b := range cont {
		switch b.name {
		case "a/gone.csv":
			cont = append(cont[:i], cont[i+1:]...)
		}
	}
	for _, b := range cont {
		if b.name == "a/grow.csv" {
			b.size, b.mod = 1010, time.Now()
		}
	}
	cont = append(cont, mk("b/new.parquet", 500))
	sort.SliceStable(cont, func(i, j int) bool { return cont[i].name < cont[j].name })
	f.conts["c"] = cont
	f.mu.Unlock()
	second := scan(time.Now())
	defer second.idx.close()
	prev, err := loadSaved("acct/c", list[0].Stamp, false)
	if err != nil {
		t.Fatal(err)
	}
	cmp := compareScans(prev, second)
	prev.idx.close()
	if _, err := os.Stat(filepath.Join(scansDir(), scopeDir("acct/c"), list[0].Stamp+".idx.gz")); err != nil {
		t.Errorf("comparing deleted the saved index: %v", err)
	}
	if !cmp.Complete || cmp.Added != (countBytes{1, 500}) || cmp.Deleted != (countBytes{1, 50}) || cmp.Modified != (countBytes{1, 1010}) || cmp.ModDelta != 1000 {
		t.Errorf("changes: added %+v deleted %+v modified %+v (%+d)", cmp.Added, cmp.Deleted, cmp.Modified, cmp.ModDelta)
	}
	if cmp.NewBytes-cmp.OldBytes != 1450 || len(cmp.Growing) == 0 {
		t.Errorf("growth: %d → %d, growing %+v", cmp.OldBytes, cmp.NewBytes, cmp.Growing)
	}
	for _, g := range cmp.Growing {
		if g.Path == "" { // the container's growth is all in its folders
			t.Errorf("container listed as growing: %+v", cmp.Growing)
		}
	}
}

// ============================================================ the app

type appClient struct {
	t    *testing.T
	base string
	c    *http.Client
	a    *app
}

func startApp(t *testing.T) *appClient {
	a := newApp(&config{}, 32, 1000, 250000)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a.addr = ln.Addr().String()
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: a.handler()}}
	srv.Start()
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	ac := &appClient{t: t, base: "http://" + a.addr, c: &http.Client{Jar: jar}, a: a}
	resp, err := ac.c.Get(ac.base + "/?t=" + a.token)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("open app: %v %v", err, resp)
	}
	resp.Body.Close()
	return ac
}

func (ac *appClient) call(method, path string, body, out any) int {
	ac.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, ac.base+path, rd)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ac.c.Do(req)
	if err != nil {
		ac.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if b, ok := out.(*[]byte); ok {
			*b, _ = io.ReadAll(resp.Body)
		} else {
			json.NewDecoder(resp.Body).Decode(out)
		}
	}
	return resp.StatusCode
}

func (ac *appClient) state() map[string]any {
	var st map[string]any
	ac.call("GET", "/api/state", nil, &st)
	return st
}

func (ac *appClient) waitScan() {
	ac.t.Helper()
	tries := 400
	if hostileFake { // three items a page: thousands of requests for a scan
		tries *= 10
	}
	for i := 0; i < tries; i++ {
		st := ac.state()
		if !st["scan"].(map[string]any)["running"].(bool) && st["hasTree"].(bool) {
			return
		}
		if e, _ := st["scanErr"].(string); e != "" {
			ac.t.Fatalf("scan failed: %s", e)
		}
		time.Sleep(25 * time.Millisecond)
	}
	ac.t.Fatal("scan didn't finish")
}

func (ac *appClient) job(req jobReq) map[string]any {
	ac.t.Helper()
	var r map[string]string
	if code := ac.call("POST", "/api/jobs", req, &r); code != 200 {
		ac.t.Fatalf("start %s job: %d %v", req.Kind, code, r)
	}
	for i := 0; i < 400; i++ {
		for _, j := range ac.state()["jobs"].([]any) {
			jm := j.(map[string]any)
			if jm["id"] == r["id"] && jm["status"] != "running" {
				return jm
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	ac.t.Fatal("job didn't finish")
	return nil
}

func (ac *appClient) tree() (reportData, map[string]*jsonFolder) {
	ac.t.Helper()
	var raw []byte
	if code := ac.call("GET", "/api/tree", nil, &raw); code != 200 {
		ac.t.Fatalf("tree: %d %s", code, raw)
	}
	var r reportData
	if err := json.Unmarshal(raw, &r); err != nil {
		ac.t.Fatal(err)
	}
	_, folders := checkTree(ac.t, r.Tree, 1000)
	return r, folders
}

func TestAppGuard(t *testing.T) {
	ac := startApp(t)
	resp, _ := http.Get(ac.base + "/api/state") // no cookie
	if resp.StatusCode != 401 {
		t.Errorf("without the token cookie: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", ac.base+"/api/state", nil)
	req.Host = "evil.example:80"
	if resp, _ := ac.c.Do(req); resp.StatusCode != 403 {
		t.Errorf("foreign Host header: %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", ac.base+"/api/signout", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://evil.example")
	if resp, _ := ac.c.Do(req); resp.StatusCode != 403 {
		t.Errorf("cross-origin POST: %d", resp.StatusCode)
	}
	if resp, _ := http.Get(ac.base + "/?t=wrong"); resp.StatusCode != 401 {
		t.Errorf("wrong token: %d", resp.StatusCode)
	}
	var page []byte
	ac.call("GET", "/", nil, &page)
	if !bytes.Contains(page, []byte(`const BOOT = {`)) || !bytes.Contains(page, []byte(`"live":true`)) || bytes.Contains(page, []byte("/*__JS__*/")) {
		t.Errorf("app page not rendered")
	}
}

func TestAppFlow(t *testing.T) {
	data := sampleData()
	f, url := startFake(t, data)
	ac := startApp(t)
	if code := ac.call("POST", "/api/signin", authSpec{Method: "sas", SAS: "sv=fake", Endpoint: url}, nil); code != 200 {
		t.Fatalf("signin: %d", code)
	}
	if code := ac.call("POST", "/api/connect", connectReq{}, nil); code != 200 {
		t.Fatalf("connect: %d", code)
	}
	ac.waitScan()
	r, _ := ac.tree()
	wantBytes, wantBlobs, _ := expectations(data, "", "")
	if num(r.Meta["bytes"]) != wantBytes || num(r.Meta["blobs"]) != wantBlobs {
		t.Fatalf("tree: %v/%v, want %d/%d", r.Meta["bytes"], r.Meta["blobs"], wantBytes, wantBlobs)
	}

	// search
	var sr searchResult
	ac.call("POST", "/api/search", searchQuery{Q: "*.bak"}, &sr)
	if sr.Total != 24 || len(sr.Items) != 24 || sr.Items[0].Size < sr.Items[1].Size {
		t.Errorf("search *.bak: total %d, %d items", sr.Total, len(sr.Items))
	}
	ac.call("POST", "/api/search", searchQuery{Exts: []string{"txt"}, Tiers: []int{1}, Cont: "media", Path: "docs", Sort: "name"}, &sr)
	if sr.Total != 3 || sr.Items[0].Path != "docs/a.txt" {
		t.Errorf("search docs: %+v", sr)
	}
	ac.call("POST", "/api/search", searchQuery{Q: "report", ModBefore: time.Now().AddDate(0, -1, 0).Unix()}, &sr)
	if sr.Total != 3 || len(sr.Folders) != 0 {
		t.Errorf("search report: %d, folders %d", sr.Total, len(sr.Folders))
	}

	// properties
	var props map[string]any
	ac.call("GET", "/api/props?cont=media&path="+urlq("docs/sub/c d.txt")+"&kind=file", nil, &props)
	h, _ := props["headers"].(map[string]any)
	md, _ := props["metadata"].(map[string]any)
	if h["content-type"] != "text/plain" || md["author"] != "ana" || props["blocks"].(map[string]any)["count"] != 3.0 || len(props["tags"].([]any)) != 1 {
		t.Errorf("props: %+v", props)
	}
	ac.call("GET", "/api/props?cont=media&path=docs&kind=folder", nil, &props)
	if sum, _ := props["summary"].(map[string]any); sum == nil || sum["count"] != 3.0 {
		t.Errorf("folder props: %+v", props)
	}
	ac.call("GET", "/api/props?kind=account", nil, &props)
	if props["service"] == nil || props["sku"] != "Standard_LRS" {
		t.Errorf("account props: %+v", props)
	}

	// download one blob, then a folder as zip
	var got []byte
	ac.call("GET", "/api/download?cont=media&kind=file&path="+urlq("docs/sub/c d.txt"), nil, &got)
	_, b := f.find("media", "docs/sub/c d.txt")
	if !bytes.Equal(got, content(b.name, b.size)) {
		t.Errorf("download: %d bytes", len(got))
	}
	var zr map[string]string
	ac.call("POST", "/api/zip", map[string]any{"items": []opItem{{Cont: "media", Path: "docs", Kind: "folder"}}}, &zr)
	ac.call("GET", "/api/download?zip="+zr["id"], nil, &got)
	z, err := zip.NewReader(bytes.NewReader(got), int64(len(got)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	var zipNames []string
	for _, zf := range z.File {
		zipNames = append(zipNames, zf.Name)
		rc, _ := zf.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		_, b := f.find("media", zf.Name)
		if b == nil || !bytes.Equal(data, content(b.name, b.size)) {
			t.Errorf("zip entry %s doesn't match", zf.Name)
		}
	}
	if strings.Join(zipNames, ",") != "docs/a.txt,docs/sub/b.txt,docs/sub/c d.txt" {
		t.Errorf("zip entries: %v", zipNames)
	}

	// download to a folder, twice: the second run skips what's there
	dest := t.TempDir()
	j := ac.job(jobReq{Kind: "download", Items: []opItem{{Cont: "media", Path: "docs", Kind: "folder", Size: 3000, Count: 3}}, Dest: dest, SkipExisting: true})
	if j["status"] != "done" || num(j["done"]) != 3 {
		t.Errorf("download job: %v", j)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "docs", "sub", "c d.txt")); err != nil || !bytes.Equal(data, content("docs/sub/c d.txt", int64(len(data)))) {
		t.Errorf("downloaded file: %v", err)
	}
	j = ac.job(jobReq{Kind: "download", Items: []opItem{{Cont: "media", Path: "docs", Kind: "folder"}}, Dest: dest, SkipExisting: true})
	if num(j["skipped"]) != 3 {
		t.Errorf("second download should skip 3: %v", j)
	}

	// change tier of a folder: the blobs and the tree follow
	j = ac.job(jobReq{Kind: "tier", Items: []opItem{{Cont: "media", Path: "docs", Kind: "folder"}}, Tier: "archive"})
	if j["status"] != "done" {
		t.Errorf("tier job: %v", j)
	}
	if _, b := f.find("media", "docs/a.txt"); b.tier != "Archive" {
		t.Errorf("tier not changed: %q", b.tier)
	}
	_, folders := ac.tree()
	if d := folders["/acct/media/docs"]; d == nil || d.T[4] != d.S {
		t.Errorf("tree tiers after the change: %+v", d)
	}
	// Back to Cool: archived blobs stay archived unless rehydrating is asked for.
	j = ac.job(jobReq{Kind: "tier", Items: []opItem{{Cont: "media", Path: "docs", Kind: "folder"}}, Tier: "cool", TierOpts: tierOpts{KeepCooler: true}})
	if _, b := f.find("media", "docs/a.txt"); b.tier != "Archive" || num(j["skipped"]) != 3 {
		t.Errorf("archived blobs moved without asking: %q, %v", b.tier, j)
	}
	j = ac.job(jobReq{Kind: "tier", Items: []opItem{{Cont: "media", Path: "docs", Kind: "folder"}}, Tier: "cool", TierOpts: tierOpts{Rehydrate: true}})
	if _, b := f.find("media", "docs/a.txt"); b.tier != "Cool" || !strings.Contains(fmt.Sprint(j["message"]), "leaving Archive") {
		t.Errorf("asked to rehydrate: %q, %v", b.tier, j)
	}

	// delete a file, a folder and a container
	_, before := ac.tree()
	appSize := before["/acct/logs/app5"].S
	_, a := f.find("media", "docs/a.txt")
	j = ac.job(jobReq{Kind: "delete", Items: []opItem{
		{Cont: "media", Path: "docs/a.txt", Kind: "file", Size: a.size},
		{Cont: "logs", Path: "app5", Kind: "folder"},
		{Cont: "flat", Kind: "container"},
	}})
	if j["status"] != "done" {
		t.Errorf("delete job: %v", j)
	}
	if _, b := f.find("media", "docs/a.txt"); b != nil {
		t.Errorf("blob not deleted")
	}
	for _, b := range f.conts["logs"] {
		if strings.HasPrefix(b.name, "app5/") {
			t.Fatalf("folder not deleted: %s; job %v", b.name, j)
		}
	}
	if _, ok := f.conts["flat"]; ok {
		t.Errorf("container not deleted")
	}
	r2, after := ac.tree()
	if after["/acct/logs/app5"] != nil || after["/acct/flat"] != nil || after["/acct/media/docs"].C != 2 {
		t.Errorf("tree after delete: app5 %v, flat %v, docs %v", after["/acct/logs/app5"], after["/acct/flat"], after["/acct/media/docs"])
	}
	if got, want := num(r2.Meta["bytes"]), wantBytes-a.size-appSize-before["/acct/flat"].S; got != want {
		t.Errorf("total after delete %d, want %d", got, want)
	}

	// exports and the saved report
	var csv []byte
	if ac.call("GET", "/api/export?what=files", nil, &csv); !bytes.Contains(csv, []byte("container,path,bytes")) {
		t.Errorf("files csv: %.80s", csv)
	}
	// Every blob, not only those the tree keeps by name (1,000 per folder here).
	if rows, want := int64(bytes.Count(csv, []byte("\n"))-1), num(r2.Meta["blobs"]); rows != want {
		t.Errorf("files csv has %d rows, the scan %d blobs", rows, want)
	}
	var page []byte
	if ac.call("GET", "/api/report", nil, &page); !bytes.Contains(page, []byte(`const BOOT = {"meta":`)) {
		t.Errorf("saved report missing data")
	}

	// a new connection must never reuse a revision, or the page keeps the old tree
	revBefore := num(ac.state()["rev"])
	ac.call("POST", "/api/connect", connectReq{Container: "media"}, nil)
	ac.waitScan()
	r3, _ := ac.tree()
	if rev := num(r3.Meta["rev"]); rev <= revBefore || r3.Meta["scope"] != "acct/media" {
		t.Errorf("after reconnecting: rev %d (was %d), scope %v", rev, revBefore, r3.Meta["scope"])
	}
}

func urlq(s string) string { return url.QueryEscape(s) }

// ============================================================ speed

// bigData is a million blobs in 10,200 folders, plus wide and flat layouts.
func bigData() map[string][]*fakeBlob {
	now := time.Now()
	mk := func(name string, size int64, tier string) *fakeBlob {
		return &fakeBlob{name: name, size: size, tier: tier, mod: now, created: now, btype: "BlockBlob", ctype: "application/octet-stream"}
	}
	big := make([]*fakeBlob, 0, 1_000_000)
	for a := 0; a < 200; a++ {
		for b := 0; b < 50; b++ {
			for c := 0; c < 100; c++ {
				big = append(big, mk(fmt.Sprintf("tenant%03d/batch%02d/file%03d.parquet", a, b, c), int64(1+(a*7919+b*104729+c*15485863)%50_000_000), "Hot"))
			}
		}
	}
	flat := make([]*fakeBlob, 0, 200_000)
	for i := 0; i < 200_000; i++ {
		flat = append(flat, mk(fmt.Sprintf("dump/rec%07d.json", i), int64(100+i%5000), "Cool"))
	}
	wide := make([]*fakeBlob, 0, 1_000_000)
	for a := 0; a < 100; a++ {
		for c := 0; c < 10_000; c++ {
			wide = append(wide, mk(fmt.Sprintf("year=2026/month=%02d/day=%02d/hour=%02d/part-%05d-of-a-long-spark-output-name.snappy.parquet", 1+a/28, 1+a%28, a%24, c), int64(1+(a*7919+c*15485863)%90_000_000), "Cool"))
		}
	}
	return map[string][]*fakeBlob{"big": big, "flat": flat, "wide": wide}
}

// TestServeFake serves bigData on WASTEGATE_SERVE (e.g. 127.0.0.1:18080) for ten
// minutes, so the real binary can be measured in its own process.
func TestServeFake(t *testing.T) {
	addr := os.Getenv("WASTEGATE_SERVE")
	if addr == "" {
		t.Skip("set WASTEGATE_SERVE=host:port")
	}
	data := sampleData()
	if os.Getenv("WASTEGATE_SMALL") == "" {
		for k, v := range bigData() {
			data[k] = v
		}
	}
	// Text files to preview and edit.
	now := time.Now().Add(-48 * time.Hour)
	txt := func(name, s, tier string) *fakeBlob {
		return &fakeBlob{name: name, data: []byte(s), size: int64(len(s)), tier: tier, btype: "BlockBlob", ctype: "text/plain", mod: now, created: now, meta: map[string]string{"source": "pipeline"}}
	}
	var csv strings.Builder
	csv.WriteString("order_id,customer,city,amount,status\r\n")
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&csv, "%d,\"Customer %d, Ltd\",%s,%d.%02d,%s\r\n", 10000+i, i, []string{"Durban", "Cape Town", "Johannesburg", "Pretoria"}[i%4], i*7%900, i%100, []string{"paid", "open", "refunded"}[i%3])
	}
	data["edit"] = []*fakeBlob{
		txt("orders/orders.csv", csv.String(), "Hot"),
		txt("config/settings.json", "{\n  \"retentionDays\": 30,\n  \"regions\": [\"za\", \"eu\"]\n}\n", "Hot"),
		txt("notes/readme.txt", "Line one\nLine two\n", "Cool"),
	}
	// Real files for Delta, Parquet preview, schema drift and Excel preview.
	data["lake"] = lakeData(t, now)
	f := newFake(data)
	if ms, _ := strconv.Atoi(os.Getenv("WASTEGATE_LATENCY_MS")); ms > 0 {
		f.latency = time.Duration(ms) * time.Millisecond
	}
	srv := &http.Server{Addr: addr, Handler: f}
	go func() { time.Sleep(10 * time.Minute); srv.Close() }()
	t.Logf("serving on %s", addr)
	srv.ListenAndServe()
}

// lakeData is a container of real files from testdata: a Delta table written by
// delta-rs, Parquet files with two schemas written over time, and Excel.
func lakeData(t *testing.T, now time.Time) []*fakeBlob {
	var out []*fakeBlob
	file := func(name, path string, mod time.Time) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, &fakeBlob{name: name, data: b, size: int64(len(b)), tier: "Hot", btype: "BlockBlob", mod: mod, created: mod})
	}
	filepath.WalkDir("testdata/delta/sales", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel("testdata/delta", p)
			file("tables/"+filepath.ToSlash(rel), p, now.Add(-72*time.Hour))
		}
		return err
	})
	for i := 0; i < 4; i++ {
		file(fmt.Sprintf("raw/orders/2026-0%d.parquet", i+1), "testdata/sample.parquet", now.AddDate(0, 0, -60+i*7))
	}
	for i := 0; i < 3; i++ {
		file(fmt.Sprintf("raw/orders/2026-0%d.parquet", i+5), "../parquet/testdata/pq/dict_snappy_v1.parquet", now.AddDate(0, 0, -25+i*7))
	}
	file("files/sample.xlsx", "testdata/sample.xlsx", now.Add(-24*time.Hour))
	file("files/types.parquet", "../parquet/testdata/pq/plain_snappy_v1.parquet", now.Add(-24*time.Hour))
	return out
}

// TestSpeed scans a million blobs in 10,200 folders with 40 ms per request.
func TestSpeed(t *testing.T) {
	if os.Getenv("WASTEGATE_PERF") == "" {
		t.Skip("set WASTEGATE_PERF=1")
	}
	f := newFake(bigData())
	f.latency = 40 * time.Millisecond
	srv := httptest.NewServer(f)
	defer srv.Close()
	for _, j := range []string{"64", "128"} {
		f.reqs.Store(0)
		f.maxInflight.Store(0)
		runtime.GC()
		start := time.Now()
		if err := run([]string{"report", "--sas", "sv=fake", "--no-open", "-j", j, "-o", filepath.Join(t.TempDir(), "s.json"), srv.URL + "/acct/big"}); err != nil {
			t.Fatal(err)
		}
		t.Logf("-j %s: 1M blobs / 10,200 folders in %s, %d requests (%d parallel)", j, time.Since(start).Round(10*time.Millisecond), f.reqs.Load(), f.maxInflight.Load())
	}
	start := time.Now()
	if err := run([]string{"report", "--sas", "sv=fake", "--no-open", "-o", filepath.Join(t.TempDir(), "f.json"), srv.URL + "/acct/flat"}); err != nil {
		t.Fatal(err)
	}
	t.Logf("one folder with 200k blobs (sequential pages): %s", time.Since(start).Round(10*time.Millisecond))

	// The app's scan writes every blob to the search index too: time it with and without.
	for _, withIndex := range []bool{false, true, false, true} {
		c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 128)
		ctx, cancel := context.WithCancelCause(context.Background())
		s := newScanner(c, "", 1000, time.Now().Unix(), cancel)
		if withIndex {
			ix, err := newBlobIndex()
			if err != nil {
				t.Fatal(err)
			}
			s.idx = ix
			defer ix.close()
		}
		root := &node{name: "big", kind: kindContainer, cont: "big"}
		runtime.GC()
		start := time.Now()
		s.run(ctx, []*node{root}, 128)
		finalize(root)
		el := time.Since(start)
		var size int64
		if s.idx != nil {
			size = s.idx.end.Load()
			q := time.Now()
			res := search(root, searchQuery{Q: "*.jpg", Limit: 5000}, s.idx)
			t.Logf("index: %d MiB on disk; searching all %d blobs took %s (%d matches)", size>>20, root.total.count, time.Since(q).Round(time.Millisecond), res.Total)
		}
		t.Logf("app scan, index %v: %d blobs in %s", withIndex, root.total.count, el.Round(10*time.Millisecond))
		cancel(nil)
	}
}

// Every page gets its own nonce, and only scripts carrying it may run.
func TestPageNonce(t *testing.T) {
	ac := startApp(t)
	nonceOf := func() string {
		resp, err := ac.c.Get(ac.base + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		csp := resp.Header.Get("Content-Security-Policy")
		_, rest, ok := strings.Cut(csp, "script-src 'nonce-")
		nonce, _, _ := strings.Cut(rest, "'")
		scripts, _, _ := strings.Cut(rest, ";")
		if !ok || len(nonce) < 20 || strings.Contains(scripts, "unsafe-inline") {
			t.Fatalf("policy: %s", csp)
		}
		if n, all := bytes.Count(body, []byte(`<script nonce="`+nonce+`">`)), bytes.Count(body, []byte("<script")); n != 2 || all != 2 {
			t.Errorf("%d of %d scripts carry the nonce", n, all)
		}
		return nonce
	}
	if a, b := nonceOf(), nonceOf(); a == b {
		t.Error("two pages got the same nonce")
	}
	var st map[string]any
	resp, _ := ac.c.Get(ac.base + "/api/state")
	resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'none'") {
		t.Errorf("an API response lets scripts run: %s %v", csp, st)
	}
}

// A read that breaks off resumes from where it was, but only from the same
// blob: one that changed in between fails the read instead of joining the
// start of one version to the rest of another.
func TestReadResumesOnlyTheSameBlob(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 10_000)
	var changeOnResume atomic.Bool
	var resumed atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rg := r.Header.Get("x-ms-range")
		if rg == "" { // the first read breaks off halfway
			conn, buf, _ := w.(http.Hijacker).Hijack()
			fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nETag: \"0x1\"\r\n\r\n", len(data))
			buf.Write(data[:len(data)/2])
			buf.Flush()
			conn.Close()
			return
		}
		resumed.Add(1)
		etag := `"0x1"`
		if changeOnResume.Load() { // written to in between
			etag = `"0x2"`
		}
		if r.Header.Get("If-Match") != etag {
			w.Header().Set("x-ms-error-code", "ConditionNotMet")
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		from, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[from:])
	}))
	t.Cleanup(srv.Close)
	c := newBlobClient("acct", srv.URL+"/acct/", "sv=fake", nil, 4)
	read := func() ([]byte, error) {
		r, err := c.openBlob(context.Background(), "c", "f.bin")
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}
	if got, err := read(); err != nil || !bytes.Equal(got, data) || resumed.Load() != 1 {
		t.Fatalf("resumed read: %v, %d of %d bytes, %d resumes", err, len(got), len(data), resumed.Load())
	}
	changeOnResume.Store(true)
	if got, err := read(); !errors.Is(err, errBlobChanged) || resumed.Load() != 2 {
		t.Errorf("a blob changed mid-read: %v after %d of %d bytes", err, len(got), len(data))
	}
}

// lastJobOf waits for the newest job of a kind to finish and returns it.
func (ac *appClient) lastJobOf(kind string) map[string]any {
	ac.t.Helper()
	for i := 0; i < 800; i++ {
		for _, j := range ac.state()["jobs"].([]any) {
			if jm := j.(map[string]any); jm["kind"] == kind {
				if jm["status"] != "running" {
					return jm
				}
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	ac.t.Fatalf("no %s job finished", kind)
	return nil
}

// A zip holds everything asked for or fails: a folder that can't be listed
// fails it before anything is sent, and a blob that can't be read breaks the
// download off, so the browser doesn't keep a smaller or broken zip.
func TestZipCompleteOrFailed(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	f := newFake(map[string][]*fakeBlob{"c": {blob("d/a.txt", 100, old), blob("d/b.txt", 200, old), blob("d/sub/c.txt", 300, old)}})
	ac := openFake(t, f)
	zipOf := func() (int, []byte, error) {
		var zr map[string]string
		if code := ac.call("POST", "/api/zip", map[string]any{"items": []opItem{{Cont: "c", Path: "d", Kind: "folder"}}}, &zr); code != 200 || zr["id"] == "" {
			t.Fatalf("zip request: %d %v", code, zr)
		}
		resp, err := ac.c.Get(ac.base + "/api/download?zip=" + zr["id"])
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, body, err
	}
	code, body, err := zipOf()
	if z, zerr := zip.NewReader(bytes.NewReader(body), int64(len(body))); err != nil || code != 200 || zerr != nil || len(z.File) != 3 {
		t.Fatalf("whole zip: %d %v %v", code, err, zerr)
	}
	f.mu.Lock()
	f.failPrefix = "d/sub/"
	f.mu.Unlock()
	if code, _, err = zipOf(); err != nil || code != 502 {
		t.Errorf("a folder that can't be listed: HTTP %d, %v", code, err)
	}
	if j := ac.lastJobOf("zip"); j["status"] != "failed" {
		t.Errorf("its job: %v", j)
	}
	f.mu.Lock()
	f.failPrefix, f.failGet = "", "d/b.txt"
	f.mu.Unlock()
	code, body, err = zipOf()
	if _, zerr := zip.NewReader(bytes.NewReader(body), int64(len(body))); err == nil && (code == 200 || zerr == nil) {
		t.Errorf("a blob that can't be read: HTTP %d, a zip of %d bytes that opens", code, len(body))
	}
	if j := ac.lastJobOf("zip"); j["status"] != "failed" {
		t.Errorf("its job: %v", j)
	}
	// A big blob fails after part of the zip is sent: the download breaks off.
	f.mu.Lock()
	f.insert("c", blob("d/m.jpg", 256<<10, old)) // stored, not compressed: it reaches the browser before the failure
	f.insert("c", blob("d/z-big.bin", 12<<20, old))
	f.failGet = "d/z-big.bin"
	f.mu.Unlock()
	if code, body, err = zipOf(); err == nil {
		t.Errorf("a big blob that can't be read: HTTP %d, %d bytes read without an error", code, len(body))
	}
	if j := ac.lastJobOf("zip"); j["status"] != "failed" {
		t.Errorf("its job: %v", j)
	}
	// A zip download asked for twice (a retry) doesn't become a zip of nothing.
	var zr map[string]string
	ac.call("POST", "/api/zip", map[string]any{"items": []opItem{{Cont: "c", Path: "d/a.txt", Kind: "file"}, {Cont: "c", Path: "d/sub", Kind: "folder"}}}, &zr)
	f.mu.Lock()
	f.failGet = ""
	f.mu.Unlock()
	if code := ac.call("GET", "/api/download?zip="+zr["id"], nil, &body); code != 200 {
		t.Errorf("zip: HTTP %d", code)
	}
	if code := ac.call("GET", "/api/download?zip="+zr["id"], nil, &body); code != 404 {
		t.Errorf("the same zip again: HTTP %d", code)
	}
}

// Blobs that would land on one file on this PC (names that differ only by
// case on Windows and macOS, or two selected files of the same name) are
// each downloaded to a file of their own.
func TestDownloadKeepsCollidingNames(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	mk := func(n string, data string) *fakeBlob {
		b := blob(n, int64(len(data)), old)
		b.data = []byte(data)
		return b
	}
	f := newFake(map[string][]*fakeBlob{"c": {mk("d/Report.csv", "upper case"), mk("d/report.csv", "lower case"), mk("e/report.csv", "another folder"), mk("f/report.csv", "a third folder")}})
	ac := openFake(t, f)
	dest := t.TempDir()
	j := ac.job(jobReq{Kind: "download", Dest: dest, Items: []opItem{{Cont: "c", Path: "d", Kind: "folder", Count: 2},
		{Cont: "c", Path: "e/report.csv", Kind: "file", Size: 14}, {Cont: "c", Path: "f/report.csv", Kind: "file", Size: 14}}})
	if j["status"] != "done" || num(j["done"]) != 4 {
		t.Fatalf("download: %v", j)
	}
	got := map[string]int{}
	filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			got[string(b)]++
		}
		return nil
	})
	if got["upper case"] != 1 || got["lower case"] != 1 || got["another folder"] != 1 || got["a third folder"] != 1 || len(got) != 4 {
		t.Errorf("files downloaded, by content: %v", got)
	}
}

// An upload whose body ends before its length is refused, small or large: a
// file cut short isn't stored as if whole.
func TestShortUploadRefused(t *testing.T) {
	f := newFake(map[string][]*fakeBlob{"c": {}})
	ac := openFake(t, f)
	for _, size := range []int64{1000, uploadBlock + 1000} {
		short := io.MultiReader(bytes.NewReader(make([]byte, size/2)), iotest.ErrReader(io.ErrUnexpectedEOF))
		if _, _, _, err := uploadStream(context.Background(), ac.a.conn.client, "c", "cut.bin", short, size, "", false); err == nil {
			t.Errorf("%d bytes cut in half: stored", size)
		}
		f.mu.Lock()
		_, b := f.findLive("c", "cut.bin")
		f.mu.Unlock()
		if b != nil {
			t.Errorf("%d bytes cut in half: a blob of %d bytes was written", size, b.size)
		}
	}
}
