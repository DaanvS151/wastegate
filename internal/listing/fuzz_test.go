package listing

import (
	"bufio"
	"bytes"
	"testing"
)

// FuzzParse feeds the List Blobs parser arbitrary responses. Whatever arrives,
// it returns (an error at worst), never panics, and makes no more entries than
// the input could hold. A small read buffer exercises tokens that don't fit.
func FuzzParse(f *testing.F) {
	f.Add(azurePage(3))
	f.Add([]byte(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="x"><Blobs>` +
		`<Blob><Name>a b &amp; c &lt;d&gt; &#233;&#x4E2D;.txt</Name><Properties><Creation-Time>Mon, 01 Jan 2024 00:00:00 GMT</Creation-Time><Last-Modified>Fri, 05 Dec 2025 13:14:15 GMT</Last-Modified><Content-Length>42</Content-Length><Content-MD5>1B2M2Y8AsgTpgAmY7PhCfg==</Content-MD5><BlobType>AppendBlob</BlobType><AccessTier>Archive</AccessTier></Properties></Blob>` +
		`<Blob><Name Encoded="true">bad%EF%BF%BFname</Name><Snapshot>2025-01-01T00:00:00.0000000Z</Snapshot><VersionId>2025-01-02T00:00:00.0000000Z</VersionId><IsCurrentVersion>true</IsCurrentVersion><Deleted>true</Deleted><Properties><Content-Length>0</Content-Length><Content-MD5 /><BlobType>PageBlob</BlobType><ResourceType>directory</ResourceType></Properties></Blob>` +
		`<BlobPrefix><Name>dir/</Name></BlobPrefix></Blobs><NextMarker>m&amp;1</NextMarker></EnumerationResults>`))
	f.Add([]byte(`<EnumerationResults><Blobs><Blob><Name>x</Name><Properties><Content-Length>-1</Content-Length><LastAccessTime>bad</LastAccessTime></Properties></Blob></Blobs></EnumerationResults>`))
	f.Fuzz(func(t *testing.T, doc []byte) {
		for _, size := range []int{16, 64 << 10} {
			var p Page
			_ = Parse(bufio.NewReaderSize(bytes.NewReader(doc), size), &p)
			if len(p.Blobs)+len(p.Prefixes) > len(doc) {
				t.Fatalf("%d entries from %d bytes", len(p.Blobs)+len(p.Prefixes), len(doc))
			}
		}
	})
}
