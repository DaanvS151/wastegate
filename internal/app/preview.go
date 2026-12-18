package app

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/DaanvS151/wastegate/internal/parquet"
)

// File preview: read only what a preview needs, with ranged reads, so even a
// file of many GiB previews at once. Nothing from a blob ever runs as code in
// the app: text is shown as text, and the raw endpoint serves it sandboxed.

const (
	previewText = 1 << 20  // bytes of text shown
	previewGzIn = 8 << 20  // compressed bytes read at most for a .gz preview
	xlsxMaxRows = 500      // rows of the first sheet shown
	xlsxMaxCols = 60       // columns shown
	xlsxStrings = 32 << 20 // shared strings read at most
)

type preview struct {
	Kind      string        `json:"kind"` // text, csv, json, parquet, sheet, image, pdf, none
	Size      int64         `json:"size"`
	ReadBytes int64         `json:"readBytes"` // bytes read from Azure for this preview
	Text      string        `json:"text,omitempty"`
	Truncated bool          `json:"truncated,omitempty"` // only the start of the file is shown
	Encoding  string        `json:"encoding,omitempty"`
	Gzip      bool          `json:"gzip,omitempty"`
	Parquet   *parquet.Info `json:"parquet,omitempty"`
	Sheet     *sheetPreview `json:"sheet,omitempty"`
	Note      string        `json:"note,omitempty"`
	ETag      string        `json:"etag,omitempty"`
	Tier      string        `json:"tier,omitempty"`
	Type      string        `json:"blobType,omitempty"`
	Editable  bool          `json:"editable,omitempty"`
	EditNote  string        `json:"editNote,omitempty"` // why it can't be edited
}

// rangeRead reads bytes [off, off+n) of a blob, or from off to the end when n < 0.
// A connection that breaks while the bytes come in is tried again, twice: the
// pipeline retries failed requests, not bodies cut short.
func (c *blobClient) rangeRead(ctx context.Context, cont, name string, off, n int64) ([]byte, int64, http.Header, error) {
	for try := 0; ; try++ {
		data, total, h, cut, err := c.rangeReadOnce(ctx, cont, name, off, n)
		if !cut || try == 2 || ctx.Err() != nil {
			return data, total, h, err
		}
	}
}

// rangeReadOnce is one try of rangeRead; cut says the body broke off.
func (c *blobClient) rangeReadOnce(ctx context.Context, cont, name string, off, n int64) (data []byte, total int64, hdr http.Header, cut bool, err error) {
	h := map[string]string{}
	switch {
	case n >= 0:
		h["x-ms-range"] = fmt.Sprintf("bytes=%d-%d", off, off+n-1)
	case off > 0:
		h["x-ms-range"] = fmt.Sprintf("bytes=%d-", off)
	}
	resp, err := c.do(ctx, http.MethodGet, c.urlFor(c.base, cont, name, nil), h)
	if err != nil {
		return nil, -1, nil, false, err
	}
	defer resp.Body.Close()
	total = resp.ContentLength
	if cr := resp.Header.Get("Content-Range"); cr != "" { // bytes 0-1023/45678
		if i := strings.LastIndexByte(cr, '/'); i >= 0 {
			total, _ = strconv.ParseInt(cr[i+1:], 10, 64)
		}
	}
	data, err = io.ReadAll(resp.Body)
	return data, total, resp.Header, err != nil, err
}

// blobReaderAt reads a blob in cached chunks, for formats read from the end
// (zip) or in jumps.
type blobReaderAt struct {
	ctx        context.Context
	c          *blobClient
	cont, name string
	size       int64
	mu         sync.Mutex
	chunks     map[int64][]byte
	read       int64 // bytes fetched
}

const chunkSize = 256 << 10

func (r *blobReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.size {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && off+int64(n) < r.size {
		pos := off + int64(n)
		ci := pos / chunkSize
		r.mu.Lock()
		chunk, ok := r.chunks[ci]
		r.mu.Unlock()
		if !ok {
			want := int64(chunkSize)
			if ci*chunkSize+want > r.size {
				want = r.size - ci*chunkSize
			}
			data, _, _, err := r.c.rangeRead(r.ctx, r.cont, r.name, ci*chunkSize, want)
			if err != nil {
				return n, err
			}
			r.mu.Lock()
			if len(r.chunks) > 256 { // keep at most 64 MiB
				r.chunks = map[int64][]byte{}
			}
			r.chunks[ci] = data
			r.read += int64(len(data))
			r.mu.Unlock()
			chunk = data
		}
		k := copy(p[n:], chunk[pos-ci*chunkSize:])
		if k == 0 {
			break
		}
		n += k
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

var (
	textExts  = map[string]bool{"txt": true, "log": true, "md": true, "markdown": true, "yaml": true, "yml": true, "xml": true, "ini": true, "conf": true, "cfg": true, "sql": true, "sh": true, "ps1": true, "py": true, "js": true, "ts": true, "css": true, "html": true, "htm": true, "toml": true, "properties": true, "env": true, "status": true, "r": true, "scala": true, "java": true, "cs": true, "go": true, "bat": true, "cmd": true, "tf": true, "bicep": true, "kql": true, "dax": true, "ipynb": true, "svg": false}
	csvExts   = map[string]bool{"csv": true, "tsv": true, "psv": true, "tab": true}
	jsonExts  = map[string]bool{"json": true, "jsonl": true, "ndjson": true, "geojson": true}
	imageExts = map[string]string{"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp", "bmp": "image/bmp", "svg": "image/svg+xml", "ico": "image/x-icon", "avif": "image/avif"}
)

// textKind says how a text file is shown, by its extension.
func textKind(ext string) string {
	switch {
	case csvExts[ext]:
		return "csv"
	case jsonExts[ext]:
		return "json"
	}
	return "text"
}

// decodeText turns the start of a file into text: it strips a UTF-8 byte order
// mark, decodes UTF-16, and refuses binary data. cut says the data is only the
// start of the file, so a partial last line is dropped.
func decodeText(b []byte, cut bool) (text, enc string, ok bool) {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		b, enc = b[3:], "UTF-8 with BOM"
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		be := b[0] == 0xFE
		b = b[2:]
		u := make([]uint16, len(b)/2)
		for i := range u {
			if be {
				u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
			} else {
				u[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
			}
		}
		b = []byte(string(utf16.Decode(u)))
		enc = "UTF-16"
		if be {
			enc += " BE"
		} else {
			enc += " LE"
		}
	default:
		enc = "UTF-8"
	}
	if cut {
		if i := bytes.LastIndexByte(b, '\n'); i > 0 {
			b = b[:i+1]
		} else {
			for len(b) > 0 && !utf8.Valid(b) { // don't end mid-character
				b = b[:len(b)-1]
			}
		}
	}
	sample := b
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return "", "", false
	}
	bad := 0
	for i := 0; i < len(sample); {
		r, n := utf8.DecodeRune(sample[i:])
		if r == utf8.RuneError && n == 1 {
			bad++
		}
		i += n
	}
	if bad > len(sample)/50+2 { // not text, or a legacy code page
		return "", "", false
	}
	return strings.ToValidUTF8(string(b), "�"), enc, true
}

func (a *app) apiPreview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cont, name := q.Get("cont"), q.Get("path")
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	p, err := buildPreview(r.Context(), conn.client, cont, name)
	if err != nil {
		fail(w, 502, explain(err))
		return
	}
	if conn.Fabric != nil && p.Editable {
		p.Editable, p.EditNote = false, "OneLake is read-only in Wastegate: change Fabric data from Fabric."
	}
	writeJSONResp(w, p)
}

func buildPreview(ctx context.Context, c *blobClient, cont, name string) (*preview, error) {
	hdr, err := c.blobProps(ctx, cont, name)
	if err != nil {
		return nil, err
	}
	p := &preview{ETag: hdr.Get("ETag"), Tier: hdr.Get("x-ms-access-tier"), Type: hdr.Get("x-ms-blob-type")}
	p.Size, _ = strconv.ParseInt(hdr.Get("Content-Length"), 10, 64)
	p.EditNote = editableReason(name, p.Size, hdr)
	p.Editable = p.EditNote == ""
	if p.Tier == "Archive" {
		p.Kind, p.Note = "none", "This blob is in the Archive tier: it is offline until rehydrated to Hot, Cool or Cold, so it can't be read."
		return p, nil
	}
	ext := extOf(name)
	if p.Size == 0 {
		p.Kind, p.Note = "text", "This blob is empty."
		return p, nil
	}
	switch {
	case imageExts[ext] != "":
		p.Kind = "image"
		return p, nil
	case ext == "pdf":
		p.Kind = "pdf"
		return p, nil
	case ext == "parquet":
		return p, previewParquet(ctx, c, cont, name, p)
	case ext == "xlsx" || ext == "xlsm":
		return p, previewSheet(ctx, c, cont, name, p)
	case ext == "gz":
		inner := extOf(strings.TrimSuffix(name, ".gz"))
		return p, previewGzip(ctx, c, cont, name, inner, p)
	}
	n := int64(previewText)
	if n > p.Size {
		n = p.Size
	}
	data, _, _, err := c.rangeRead(ctx, cont, name, 0, n)
	if err != nil {
		return nil, err
	}
	p.ReadBytes = int64(len(data))
	// Unknown extensions: look at the content.
	if !textExts[ext] && !csvExts[ext] && !jsonExts[ext] {
		switch {
		case bytes.HasPrefix(data, []byte("PAR1")):
			return p, previewParquet(ctx, c, cont, name, p)
		case bytes.HasPrefix(data, []byte("%PDF")):
			p.Kind = "pdf"
			return p, nil
		case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
			return p, previewGzip(ctx, c, cont, name, "", p)
		}
	}
	text, enc, ok := decodeText(data, p.Size > n)
	if !ok {
		p.Kind, p.Note = "none", "No preview: this looks like a binary file."
		return p, nil
	}
	p.Kind, p.Text, p.Encoding, p.Truncated = textKind(ext), text, enc, p.Size > n
	return p, nil
}

func previewGzip(ctx context.Context, c *blobClient, cont, name, inner string, p *preview) error {
	n := int64(previewGzIn)
	if n > p.Size {
		n = p.Size
	}
	data, _, _, err := c.rangeRead(ctx, cont, name, 0, n)
	if err != nil {
		return err
	}
	p.ReadBytes, p.Gzip = int64(len(data)), true
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		p.Kind, p.Note = "none", "This doesn't look like a gzip file."
		return nil
	}
	out, rerr := io.ReadAll(io.LimitReader(zr, previewText+1))
	cut := len(out) > previewText || (rerr != nil && n < p.Size) // ran out of compressed input: only the start
	if len(out) > previewText {
		out = out[:previewText]
	}
	if rerr != nil && !cut && len(out) == 0 {
		p.Kind, p.Note = "none", "This gzip file couldn't be read."
		return nil
	}
	text, enc, ok := decodeText(out, cut)
	if !ok {
		p.Kind, p.Note = "none", "No preview: the compressed content looks binary."
		return nil
	}
	p.Kind, p.Text, p.Encoding, p.Truncated = textKind(inner), text, enc, cut
	return nil
}

// ---------- spreadsheets (.xlsx): the first sheet, read through ranged zip access ----------

type sheetPreview struct {
	Sheets []string   `json:"sheets"`
	Name   string     `json:"name"`
	Rows   [][]string `json:"rows"`
	More   bool       `json:"more,omitempty"` // the sheet has more rows than shown
}

func previewSheet(ctx context.Context, c *blobClient, cont, name string, p *preview) error {
	ra := &blobReaderAt{ctx: ctx, c: c, cont: cont, name: name, size: p.Size, chunks: map[int64][]byte{}}
	defer func() { p.ReadBytes = ra.read }()
	zr, err := zip.NewReader(ra, p.Size)
	if err != nil {
		p.Kind, p.Note = "none", "This workbook couldn't be opened: "+shortErr(err)
		return nil
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	readXML := func(n string, limit int64, into any) error {
		f := files[n]
		if f == nil {
			return errors.New("missing " + n)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		return xml.NewDecoder(io.LimitReader(rc, limit)).Decode(into)
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	var rels struct {
		Rel []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := readXML("xl/workbook.xml", 8<<20, &wb); err != nil || len(wb.Sheets) == 0 {
		p.Kind, p.Note = "none", "This workbook has no sheets to show."
		return nil
	}
	readXML("xl/_rels/workbook.xml.rels", 8<<20, &rels)
	sp := &sheetPreview{Name: wb.Sheets[0].Name}
	for _, s := range wb.Sheets {
		sp.Sheets = append(sp.Sheets, s.Name)
	}
	target := "xl/worksheets/sheet1.xml"
	for _, rel := range rels.Rel {
		if rel.ID == wb.Sheets[0].RID {
			t := strings.TrimPrefix(rel.Target, "/")
			if !strings.HasPrefix(t, "xl/") {
				t = path.Join("xl", t)
			}
			target = t
		}
	}
	var shared []string
	if f := files["xl/sharedStrings.xml"]; f != nil {
		if rc, err := f.Open(); err == nil {
			shared = readSharedStrings(io.LimitReader(rc, xlsxStrings))
			rc.Close()
		}
	}
	f := files[target]
	if f == nil {
		p.Kind, p.Note = "none", "The first sheet couldn't be found."
		return nil
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	sp.Rows, sp.More = readSheetRows(rc, shared)
	p.Kind, p.Sheet = "sheet", sp
	return nil
}

func readSharedStrings(r io.Reader) []string {
	var out []string
	d := xml.NewDecoder(r)
	var cur strings.Builder
	in, inT := false, false
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				in = true
				cur.Reset()
			case "t":
				inT = in
			case "rPh": // phonetic hints: not part of the text
				d.Skip()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				out = append(out, cur.String())
				in = false
			case "t":
				inT = false
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		}
	}
}

// colIndex turns a cell reference such as "AB12" into a 0-based column.
func colIndex(ref string) int {
	n := 0
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c < 'A' || c > 'Z' {
			break
		}
		n = n*26 + int(c-'A'+1)
	}
	return n - 1
}

func readSheetRows(r io.Reader, shared []string) ([][]string, bool) {
	d := xml.NewDecoder(r)
	var rows [][]string
	var row []string
	var cellType, cellRef string
	var val strings.Builder
	inV, inIs := false, false
	for {
		tok, err := d.Token()
		if err != nil {
			return rows, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				if len(rows) >= xlsxMaxRows {
					return rows, true
				}
				row = nil
			case "c":
				cellType, cellRef = "", ""
				val.Reset()
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "t":
						cellType = a.Value
					case "r":
						cellRef = a.Value
					}
				}
			case "v":
				inV = true
			case "is":
				inIs = true
			case "t":
				inV = inIs
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inV = false
			case "is":
				inIs = false
			case "c":
				v := val.String()
				switch cellType {
				case "s":
					if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(shared) {
						v = shared[i]
					}
				case "b":
					if v == "1" {
						v = "TRUE"
					} else if v == "0" {
						v = "FALSE"
					}
				}
				col := len(row)
				if cellRef != "" {
					col = colIndex(cellRef)
				}
				if col >= 0 && col < xlsxMaxCols {
					for len(row) < col {
						row = append(row, "")
					}
					if col == len(row) {
						row = append(row, v)
					}
				}
			case "row":
				rows = append(rows, row)
			}
		case xml.CharData:
			if inV {
				val.Write(t)
			}
		}
	}
}

// ---------- raw content, for images and PDFs ----------

// apiRaw streams a blob for the preview to show: only images and PDFs, with
// their own type; nothing else is served here. Responses can't run scripts.
func (a *app) apiRaw(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cont, name := q.Get("cont"), q.Get("path")
	ext := extOf(name)
	ctype := imageExts[ext]
	if ext == "pdf" {
		ctype = "application/pdf"
	}
	if ctype == "" {
		fail(w, 400, errors.New("only images and PDFs are shown this way"))
		return
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	br, err := conn.client.openBlob(r.Context(), cont, name)
	if err != nil {
		fail(w, 502, err)
		return
	}
	defer br.Close()
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN") // the preview frames PDFs; nothing else may
	if ext == "pdf" {                               // Edge's PDF viewer doesn't work in a sandbox; it runs no page scripts either way
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	} else {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; frame-ancestors 'self'")
	}
	w.Header().Set("Content-Disposition", "inline")
	if br.size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(br.size, 10))
	}
	io.Copy(w, br)
}
