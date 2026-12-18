package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// List prices read from a recorded answer of the Azure Retail Prices API (East
// US, general-purpose v2, December 2026): each tier's price per GB-month and its
// volume bands, writes and reads per 10,000, retrieval per GB, and the page-blob
// meter, against the published figures. Priority rehydration and list
// operations aren't taken for plain ones, nor another redundancy's meters for
// the account's. The answer comes in two pages, as a long one does.
func TestListPricesFromRecordedAnswer(t *testing.T) {
	blob, err := os.ReadFile("testdata/prices-eastus-blob.json")
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("testdata/prices-eastus-page.json")
	if err != nil {
		t.Fatal(err)
	}
	var all struct{ Items []json.RawMessage }
	if err := json.Unmarshal(blob, &all); err != nil || len(all.Items) < 60 {
		t.Fatalf("fixture: %v, %d items", err, len(all.Items))
	}
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		switch f := q.Get("$filter"); {
		case strings.Contains(f, "Standard Page Blob"):
			if strings.Contains(f, "'LRS Data Stored'") {
				w.Write(page)
			} else {
				io.WriteString(w, `{"Items":[]}`)
			}
		case q.Get("$skip") == "":
			json.NewEncoder(w).Encode(map[string]any{"Items": all.Items[:50], "NextPageLink": "http://" + r.Host + r.URL.Path + "?" + r.URL.RawQuery + "&$skip=50"})
		default:
			json.NewEncoder(w).Encode(map[string]any{"Items": all.Items[50:], "NextPageLink": nil})
		}
	}))
	t.Cleanup(srv.Close)
	old := pricesBase
	pricesBase = srv.URL
	t.Cleanup(func() { pricesBase = old })
	for _, k := range []string{"eastus|General Block Blob v2|LRS|USD", "eastus|General Block Blob v2|GRS|USD"} {
		priceCache.Delete(k)
		t.Cleanup(func() { priceCache.Delete(k) })
	}

	pt, err := fetchPrices(context.Background(), "eastus", "StorageV2", "Standard_LRS", false, "USD")
	if err != nil {
		t.Fatal(err)
	}
	// By tier: none (Hot's price), Hot, Cool, Cold, Archive, other.
	want := priceTable{Currency: "USD", Region: "eastus", Redundancy: "LRS", Product: "General Block Blob v2",
		PerGB:     [nTiers]float64{0.0208, 0.0208, 0.0152, 0.0036, 0.00099, 0},
		PageGB:    0.045,
		Write10k:  [nTiers]float64{0, 0.05, 0.1, 0.18, 0.1, 0},
		Read10k:   [nTiers]float64{0, 0.004, 0.01, 0.1, 5, 0},
		Retrieval: [nTiers]float64{0, 0, 0.01, 0.03, 0.02, 0},
		HotBands:  []priceBand{{0, 0.0208}, {51200, 0.019968}, {512000, 0.019136}},
	}
	got, _ := json.Marshal(pt)
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Errorf("East US LRS:\n got %s\nwant %s", got, exp)
	}
	if calls.Load() != 3 {
		t.Errorf("%d requests, want both pages and the page-blob price", calls.Load())
	}
	// Kept: asked again, no request.
	if fetchPrices(context.Background(), "eastus", "StorageV2", "Standard_LRS", false, "USD"); calls.Load() != 3 {
		t.Errorf("kept prices were asked for again")
	}
	// Another redundancy takes its own meters, not LRS's or RA-GRS's.
	pt, err = fetchPrices(context.Background(), "eastus", "StorageV2", "Standard_GRS", false, "USD")
	if err != nil || pt.PerGB[1] != 0.0458 || pt.PerGB[2] != 0.0334 || pt.HotBands[1].Price != 0.043968 {
		t.Errorf("East US GRS: %v %+v", err, pt)
	}
}

// Next-page links are followed only to the service that gave them, with its
// port written out or not.
func TestSameService(t *testing.T) {
	for link, want := range map[string]bool{
		"https://prices.azure.com:443/api/retail/prices?$skip=1000": true,
		"https://PRICES.azure.com/api/retail/prices?$skip=1000":     true,
		"https://prices.azure.com.example.net/api":                  false,
		"http://prices.azure.com/api":                               false,
		"https://prices.azure.com:8443/api":                         false,
		"https://example.net/?https://prices.azure.com":             false,
		"//prices.azure.com/api":                                    false,
	} {
		if got := sameService(link, "https://prices.azure.com"); got != want {
			t.Errorf("%s: %v, want %v", link, got, want)
		}
	}
}
