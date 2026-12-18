package listing

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// azurePage renders n blobs exactly as Azure formats a List Blobs response.
func azurePage(n int) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="https://acct.blob.core.windows.net/" ContainerName="data"><Prefix>year=2026/month=01/</Prefix><MaxResults>5000</MaxResults><Delimiter>/</Delimiter><Blobs>`)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `<Blob><Name>year=2026/month=01/part-%05d-c000.snappy.parquet</Name><Properties><Creation-Time>Tue, 06 Jan 2026 10:%02d:12 GMT</Creation-Time><Last-Modified>Wed, 07 Jan 2026 11:%02d:13 GMT</Last-Modified><Etag>0x8DE4C1F2A3B4C5D</Etag><Content-Length>%d</Content-Length><Content-Type>application/octet-stream</Content-Type><Content-Encoding /><Content-Language /><Content-CRC64 /><Content-MD5>1B2M2Y8AsgTpgAmY7PhCfg==</Content-MD5><Cache-Control /><Content-Disposition /><BlobType>BlockBlob</BlobType><AccessTier>Cool</AccessTier><AccessTierInferred>true</AccessTierInferred><LeaseStatus>unlocked</LeaseStatus><LeaseState>available</LeaseState><ServerEncrypted>true</ServerEncrypted></Properties><OrMetadata /></Blob>`,
			i, i%60, i%60, 1000+i)
	}
	b.WriteString(`<BlobPrefix><Name>year=2026/month=01/_temporary/</Name></BlobPrefix></Blobs><NextMarker>2!152!MDAwMDQ2IXllYXI9MjAyNi9tb250aD0wMS9wYXJ0LTA1MDAwLWMwMDAuc25hcHB5LnBhcnF1ZXQhMDAwMDI4ITk5OTktMTItMzFUMjM6NTk6NTkuOTk5OTk5OVoh</NextMarker></EnumerationResults>`)
	return []byte(b.String())
}

func TestParseBlobPage(t *testing.T) {
	doc := `<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="x"><Blobs>` +
		`<Blob><Name>a b &amp; c &lt;d&gt; &#233;&#x4E2D;.txt</Name><Properties><Creation-Time>Mon, 01 Jan 2024 00:00:00 GMT</Creation-Time><Last-Modified>Fri, 05 Dec 2025 13:14:15 GMT</Last-Modified><Content-Length>42</Content-Length><Content-MD5>1B2M2Y8AsgTpgAmY7PhCfg==</Content-MD5><BlobType>AppendBlob</BlobType><AccessTier>Archive</AccessTier></Properties></Blob>` +
		`<Blob><Name Encoded="true">bad%EF%BF%BFname</Name><Snapshot>2025-01-01T00:00:00.0000000Z</Snapshot><VersionId>2025-01-02T00:00:00.0000000Z</VersionId><IsCurrentVersion>true</IsCurrentVersion><Deleted>true</Deleted><Properties><Content-Length>0</Content-Length><Content-MD5 /><BlobType>PageBlob</BlobType><ResourceType>directory</ResourceType></Properties></Blob>` +
		`<BlobPrefix><Name>dir/</Name></BlobPrefix><BlobPrefix><Name>x &amp; y/</Name></BlobPrefix>` +
		`</Blobs><NextMarker>m&amp;1</NextMarker></EnumerationResults>`
	var p Page
	if err := Parse(bufio.NewReader(strings.NewReader(doc)), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Blobs) != 2 || len(p.Prefixes) != 2 || p.NextMarker != "m&1" {
		t.Fatalf("got %d blobs, prefixes %q, marker %q", len(p.Blobs), p.Prefixes, p.NextMarker)
	}
	a, b := p.Blobs[0], p.Blobs[1]
	if a.Name != "a b & c <d> é中.txt" || a.Size != 42 || a.Tier != 4 || a.BlobType != AppendBlob || !a.HasMD5 || a.MD5[0] != 0xd4 {
		t.Errorf("first blob: %+v", a)
	}
	if a.Created != 1704067200 || a.Modified != 1764940455 {
		t.Errorf("dates: %d %d", a.Created, a.Modified)
	}
	if b.Name != "bad￿name" || !b.IsCurrent || !b.Deleted || !b.IsDir || b.HasMD5 || b.BlobType != PageBlob || b.Snapshot == "" || b.VersionID == "" {
		t.Errorf("second blob: %+v", b)
	}
	if p.Prefixes[1] != "x & y/" {
		t.Errorf("prefix: %q", p.Prefixes[1])
	}

	var big Page
	if err := Parse(bufio.NewReaderSize(bytes.NewReader(azurePage(5000)), 64<<10), &big); err != nil {
		t.Fatal(err)
	}
	if len(big.Blobs) != 5000 || big.Blobs[4999].Size != 5999 || big.Blobs[0].Tier != 2 || big.NextMarker == "" {
		t.Errorf("big page: %d blobs, last %+v", len(big.Blobs), big.Blobs[len(big.Blobs)-1])
	}
}

// A response cut short anywhere, between blobs, inside one, right after one or
// before its next-page marker, is an error: never a smaller listing.
func TestParseRejectsTruncated(t *testing.T) {
	doc := azurePage(3)
	for i := 0; i < len(doc); i++ {
		var p Page
		if err := Parse(bufio.NewReaderSize(bytes.NewReader(doc[:i]), 64<<10), &p); !errors.Is(err, ErrTruncated) {
			t.Fatalf("cut at %d (%q): %v, %d blobs", i, doc[max(0, i-20):i], err, len(p.Blobs))
		}
	}
	// Complete, with or without a newline after it, and an empty page.
	for _, d := range [][]byte{doc, append(doc, '\n'), []byte(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="x"><Blobs /><NextMarker /></EnumerationResults>`)} {
		var p Page
		if err := Parse(bufio.NewReader(bytes.NewReader(d)), &p); err != nil {
			t.Errorf("complete response: %v", err)
		}
	}
}

// stdPage is how the same page decodes with encoding/xml (the previous parser).
type stdPage struct {
	Blobs []struct {
		Name     string `xml:"Name"`
		Size     int64  `xml:"Properties>Content-Length"`
		Tier     string `xml:"Properties>AccessTier"`
		Modified string `xml:"Properties>Last-Modified"`
		Created  string `xml:"Properties>Creation-Time"`
		MD5      string `xml:"Properties>Content-MD5"`
		Type     string `xml:"Properties>BlobType"`
	} `xml:"Blobs>Blob"`
	Prefixes   []string `xml:"Blobs>BlobPrefix>Name"`
	NextMarker string   `xml:"NextMarker"`
}

func BenchmarkParseFast(b *testing.B) {
	doc := azurePage(5000)
	b.SetBytes(int64(len(doc)))
	for i := 0; i < b.N; i++ {
		var p Page
		if err := Parse(bufio.NewReaderSize(bytes.NewReader(doc), 64<<10), &p); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseStdlib(b *testing.B) {
	doc := azurePage(5000)
	b.SetBytes(int64(len(doc)))
	for i := 0; i < b.N; i++ {
		var p stdPage
		if err := xml.NewDecoder(bytes.NewReader(doc)).Decode(&p); err != nil {
			b.Fatal(err)
		}
	}
}
