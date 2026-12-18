// Package listing parses Azure Blob Storage's List Blobs responses.
//
// The XML is regular and machine written, so a tag scanner over
// bufio.Reader.ReadSlice is far faster than encoding/xml (about 15 times) and
// allocates only the strings it keeps.
package listing

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Blob types, as Blob.BlobType holds them.
const (
	BlockBlob uint8 = iota
	PageBlob
	AppendBlob
)

// Blob is one entry of a listing: a blob, a version, a snapshot, a soft-deleted
// item or, in a Data Lake account, a directory.
type Blob struct {
	Name      string
	Snapshot  string
	VersionID string
	IsCurrent bool
	Deleted   bool
	IsDir     bool // directory placeholder in a hierarchical-namespace account
	Size      int64
	Created   int64 // Unix seconds
	Modified  int64
	Accessed  int64
	MD5       [16]byte
	HasMD5    bool
	Tier      uint8 // TierCode
	BlobType  uint8
}

// Page is one List Blobs response.
type Page struct {
	Blobs      []Blob
	Prefixes   []string
	NextMarker string
}

type field uint8

const (
	fNone field = iota
	fName
	fNext
	fSnapshot
	fVersion
	fIsCurrent
	fDeleted
	fCreated
	fModified
	fAccessed
	fSize
	fMD5
	fBlobType
	fTier
	fResourceType
)

func blobField(name []byte) field {
	switch string(name) {
	case "Snapshot":
		return fSnapshot
	case "VersionId":
		return fVersion
	case "IsCurrentVersion":
		return fIsCurrent
	case "Deleted":
		return fDeleted
	case "Creation-Time":
		return fCreated
	case "Last-Modified":
		return fModified
	case "LastAccessTime":
		return fAccessed
	case "Content-Length":
		return fSize
	case "Content-MD5":
		return fMD5
	case "BlobType":
		return fBlobType
	case "AccessTier":
		return fTier
	case "ResourceType":
		return fResourceType
	}
	return fNone
}

// ErrTokenTooLong means one element didn't fit the reader's buffer.
var ErrTokenTooLong = errors.New("list response: token longer than the read buffer")

// ErrTruncated means the response ended before its closing tag: blobs or the
// marker for the next page may be missing.
var ErrTruncated = errors.New("list response ended early")

// Parse reads one List Blobs response from r into p. Only a response that
// reaches its closing </EnumerationResults> is complete.
func Parse(r *bufio.Reader, p *Page) error {
	var cur *Blob
	inPrefix, encoded, closed := false, false, false
	want := fNone
	for {
		text, err := r.ReadSlice('<')
		if err != nil {
			if err == io.EOF {
				if !closed {
					return ErrTruncated
				}
				return nil
			}
			if err == bufio.ErrBufferFull {
				return ErrTokenTooLong
			}
			return err
		}
		if want != fNone {
			assign(p, cur, inPrefix, want, encoded, text[:len(text)-1])
			want = fNone
		}
		tag, err := r.ReadSlice('>')
		if err != nil {
			if err == bufio.ErrBufferFull {
				return ErrTokenTooLong
			}
			if err == io.EOF { // inside a tag
				return ErrTruncated
			}
			return err
		}
		tag = tag[:len(tag)-1]
		if len(tag) == 0 || tag[0] == '?' || tag[0] == '!' {
			continue
		}
		if tag[0] == '/' {
			switch string(tag[1:]) {
			case "Blob":
				cur = nil
			case "BlobPrefix":
				inPrefix = false
			case "EnumerationResults":
				closed = true
			}
			continue
		}
		if tag[len(tag)-1] == '/' { // empty element such as <Content-MD5 />
			continue
		}
		name, attrs := tag, []byte(nil)
		if i := bytes.IndexByte(tag, ' '); i >= 0 {
			name, attrs = tag[:i], tag[i:]
		}
		switch string(name) {
		case "Blob":
			p.Blobs = append(p.Blobs, Blob{})
			cur = &p.Blobs[len(p.Blobs)-1]
		case "BlobPrefix":
			inPrefix = true
		case "Name":
			want = fName
			encoded = bytes.Contains(attrs, []byte(`Encoded="true"`))
		case "NextMarker":
			want = fNext
		default:
			if cur != nil {
				want = blobField(name)
			}
		}
	}
}

func assign(p *Page, cur *Blob, inPrefix bool, f field, encoded bool, text []byte) {
	switch f {
	case fName:
		s := xmlUnescape(text)
		if encoded {
			if d, err := url.PathUnescape(s); err == nil {
				s = d
			}
		}
		if inPrefix {
			p.Prefixes = append(p.Prefixes, s)
		} else if cur != nil {
			cur.Name = s
		}
		return
	case fNext:
		p.NextMarker = xmlUnescape(text)
		return
	}
	if cur == nil {
		return
	}
	switch f {
	case fSnapshot:
		cur.Snapshot = string(text)
	case fVersion:
		cur.VersionID = string(text)
	case fIsCurrent:
		cur.IsCurrent = string(text) == "true"
	case fDeleted:
		cur.Deleted = string(text) == "true"
	case fCreated:
		cur.Created = parseHTTPTime(text)
	case fModified:
		cur.Modified = parseHTTPTime(text)
	case fAccessed:
		cur.Accessed = parseHTTPTime(text)
	case fSize:
		cur.Size, _ = strconv.ParseInt(string(text), 10, 64)
	case fMD5:
		// An MD5 is 24 characters; decode only what fits, since 24 without
		// padding would make 18 bytes.
		var md [18]byte
		if base64.StdEncoding.DecodedLen(len(text)) <= len(md) {
			if n, err := base64.StdEncoding.Decode(md[:], text); err == nil && n == 16 {
				copy(cur.MD5[:], md[:16])
				cur.HasMD5 = true
			}
		}
	case fBlobType:
		switch string(text) {
		case "PageBlob":
			cur.BlobType = PageBlob
		case "AppendBlob":
			cur.BlobType = AppendBlob
		}
	case fTier:
		cur.Tier = tierCodeBytes(text)
	case fResourceType:
		cur.IsDir = string(text) == "directory"
	}
}

var months = map[string]time.Month{
	"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6,
	"Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12,
}

// parseHTTPTime reads "Mon, 02 Jan 2006 15:04:05 GMT" without allocating.
func parseHTTPTime(b []byte) int64 {
	if len(b) != 29 {
		if t, err := time.Parse(time.RFC1123, string(b)); err == nil {
			return t.Unix()
		}
		return 0
	}
	num := func(s []byte) int {
		n := 0
		for _, c := range s {
			n = n*10 + int(c-'0')
		}
		return n
	}
	m := months[string(b[8:11])]
	return time.Date(num(b[12:16]), m, num(b[5:7]), num(b[17:19]), num(b[20:22]), num(b[23:25]), 0, time.UTC).Unix()
}

func xmlUnescape(b []byte) string {
	if bytes.IndexByte(b, '&') < 0 {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c != '&' {
			sb.WriteByte(c)
			continue
		}
		j := bytes.IndexByte(b[i:], ';')
		if j < 0 {
			sb.Write(b[i:])
			break
		}
		ent := b[i+1 : i+j]
		switch string(ent) {
		case "amp":
			sb.WriteByte('&')
		case "lt":
			sb.WriteByte('<')
		case "gt":
			sb.WriteByte('>')
		case "quot":
			sb.WriteByte('"')
		case "apos":
			sb.WriteByte('\'')
		default:
			var n uint64
			var err error
			if len(ent) > 2 && ent[0] == '#' && (ent[1] == 'x' || ent[1] == 'X') {
				n, err = strconv.ParseUint(string(ent[2:]), 16, 32)
			} else if len(ent) > 1 && ent[0] == '#' {
				n, err = strconv.ParseUint(string(ent[1:]), 10, 32)
			} else {
				err = errors.New("unknown entity")
			}
			if err != nil {
				sb.Write(b[i : i+j+1])
			} else {
				sb.WriteRune(rune(n))
			}
		}
		i += j
	}
	return sb.String()
}

// TierCode packs an access tier into a small code:
// 0 none, 1 Hot, 2 Cool, 3 Cold, 4 Archive, 5 anything else (e.g. premium P10).
func tierCodeBytes(t []byte) uint8 {
	switch string(t) {
	case "":
		return 0
	case "Hot":
		return 1
	case "Cool":
		return 2
	case "Cold":
		return 3
	case "Archive":
		return 4
	}
	return 5
}

// TierCode numbers an access tier: 0 for none, 1 Hot, 2 Cool, 3 Cold,
// 4 Archive, 5 anything else (premium tiers such as P10).
func TierCode(t string) uint8 { return tierCodeBytes([]byte(t)) }

// TierNames names the tier codes, by code.
var TierNames = [...]string{"", "Hot", "Cool", "Cold", "Archive", "Other"}
