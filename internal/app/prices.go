package app

// List prices, from the Azure Retail Prices API: per GB-month by tier, and per
// operation, for one account's region, redundancy and kind.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// priceTable holds list prices per GB-month by tier code for one account.
type priceTable struct {
	Currency   string          `json:"currency"`
	Region     string          `json:"region"`
	Redundancy string          `json:"redundancy"`
	Product    string          `json:"product"`
	PerGB      [nTiers]float64 `json:"perGB"`
	PageGB     float64         `json:"pageGB,omitempty"` // standard page blobs: their own meter, about three times Hot
	Write10k   [nTiers]float64 `json:"write10k"`         // write operations per 10,000, by tier: what a tier change costs
	Read10k    [nTiers]float64 `json:"read10k"`          // read operations per 10,000, by tier
	Retrieval  [nTiers]float64 `json:"retrieval"`        // per GB read, by tier (Cool, Cold, Archive)
	HotBands   []priceBand     `json:"hotBands,omitempty"`
}

type priceBand struct {
	FromGB float64 `json:"fromGB"`
	Price  float64 `json:"price"`
}

func redundancyOf(sku string) string {
	s := strings.ToUpper(sku)
	switch {
	case strings.HasPrefix(s, "PREMIUM"):
		return "Premium " + strings.TrimPrefix(s, "PREMIUM_")
	case strings.HasSuffix(s, "RAGZRS"):
		return "RA-GZRS"
	case strings.HasSuffix(s, "RAGRS"):
		return "RA-GRS"
	case strings.HasSuffix(s, "GZRS"):
		return "GZRS"
	case strings.HasSuffix(s, "GRS"):
		return "GRS"
	case strings.HasSuffix(s, "ZRS"):
		return "ZRS"
	}
	return "LRS"
}

func productOf(kind string, hns bool, redundancy string) string {
	switch {
	case strings.HasPrefix(redundancy, "Premium") && hns:
		return "Premium Block Blob v2 Hierarchical Namespace"
	case strings.HasPrefix(redundancy, "Premium"):
		return "Premium Block Blob"
	case hns:
		return "General Block Blob v2 Hierarchical Namespace"
	case kind == "Storage":
		return "General Block Blob"
	case kind == "BlobStorage":
		return "Blob Storage"
	}
	return "General Block Blob v2"
}

var priceCache sync.Map // key -> *priceTable

// pricesBase is the Azure Retail Prices API (tests point it elsewhere).
var pricesBase = "https://prices.azure.com"

// pricesURL asks the Retail Prices API for the items a filter selects.
func pricesURL(currency, filter string) string {
	return pricesBase + "/api/retail/prices?currencyCode=" + url.QueryEscape("'"+currency+"'") + "&$filter=" + url.QueryEscape(filter)
}

// pagePrice is the list price per GB-month of standard page blobs, 0 if unknown.
func pagePrice(ctx context.Context, client *http.Client, region, kind, red, currency string) float64 {
	prod := "Standard Page Blob v2"
	if kind == "Storage" {
		prod = "Standard Page Blob"
	}
	filter := fmt.Sprintf("serviceName eq 'Storage' and armRegionName eq '%s' and priceType eq 'Consumption' and productName eq '%s' and meterName eq '%s Data Stored'", region, prod, red)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, pricesURL(currency, filter), nil)
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var r struct {
		Items []struct {
			Unit     string  `json:"unitOfMeasure"`
			MinUnits float64 `json:"tierMinimumUnits"`
			Price    float64 `json:"retailPrice"`
		} `json:"Items"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&r) != nil {
		return 0
	}
	for _, it := range r.Items {
		if it.MinUnits == 0 && strings.Contains(it.Unit, "GB/Month") {
			return it.Price
		}
	}
	return 0
}

// fetchPrices reads an account's list prices from the public Azure Retail
// Prices API: per GB-month by tier, per operation and per GB retrieved.
func fetchPrices(ctx context.Context, region, kind, sku string, hns bool, currency string) (*priceTable, error) {
	red := redundancyOf(sku)
	prod := productOf(kind, hns, red)
	service := "Storage"
	if kind == "OneLake" { // billed per GB like storage, by Fabric
		red, prod, service = "", "OneLake", "Microsoft Fabric"
	}
	key := strings.Join([]string{region, prod, red, currency}, "|")
	if v, ok := priceCache.Load(key); ok {
		return v.(*priceTable), nil
	}
	filter := fmt.Sprintf("serviceName eq '%s' and armRegionName eq '%s' and priceType eq 'Consumption' and productName eq '%s' and (contains(meterName, 'Data Stored') or contains(meterName, 'Write Operations') or contains(meterName, 'Read Operations') or contains(meterName, 'Data Retrieval'))", service, region, prod)
	u := pricesURL(currency, filter)
	pt := &priceTable{Currency: currency, Region: region, Redundancy: red, Product: prod}
	client := &http.Client{Timeout: 20 * time.Second}
	found := false
	for u != "" {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		var r struct {
			Items []struct {
				SkuName  string  `json:"skuName"`
				Meter    string  `json:"meterName"`
				Unit     string  `json:"unitOfMeasure"`
				MinUnits float64 `json:"tierMinimumUnits"`
				Price    float64 `json:"retailPrice"`
			} `json:"Items"`
			Next string `json:"NextPageLink"`
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("price list: HTTP %d", resp.StatusCode)
		}
		if err := json.NewDecoder(bytes.NewReader(data)).Decode(&r); err != nil {
			return nil, err
		}
		for _, it := range r.Items {
			plain := !strings.Contains(it.Meter, "Iterative") && !strings.Contains(it.Meter, "Priority") // not list operations or high-priority rehydration
			ops := strings.Contains(it.Meter, "Write Operations") && plain && strings.Contains(it.Unit, "10K")
			reads := strings.Contains(it.Meter, "Read Operations") && plain && strings.Contains(it.Unit, "10K")
			retrieval := strings.Contains(it.Meter, "Data Retrieval") && plain && it.Unit == "1 GB"
			if !strings.Contains(it.Unit, "GB/Month") && !ops && !reads && !retrieval {
				continue
			}
			tier := uint8(255)
			name := it.SkuName
			switch {
			case prod == "OneLake":
				if strings.HasPrefix(name, "OneLake Storage ") && !ops { // OneLake Storage Hot / Cool / Cold
					tier = listing.TierCode(strings.TrimPrefix(name, "OneLake Storage "))
				}
			case strings.HasPrefix(name, "Premium"):
				if name == red {
					tier = 0
				}
			case strings.HasSuffix(name, " "+red):
				tier = listing.TierCode(strings.TrimSuffix(name, " "+red))
			case name == "Standard "+red: // older accounts have one price for all data
				tier = 0
			}
			if tier > 4 {
				continue
			}
			if ops || reads || retrieval {
				if it.MinUnits == 0 {
					switch {
					case ops:
						pt.Write10k[tier] = it.Price
					case reads:
						pt.Read10k[tier] = it.Price
					default:
						pt.Retrieval[tier] = it.Price
					}
				}
				continue
			}
			found = true
			if tier == 1 {
				pt.HotBands = append(pt.HotBands, priceBand{it.MinUnits, it.Price})
			}
			if it.MinUnits == 0 {
				pt.PerGB[tier] = it.Price
			}
		}
		if u = r.Next; u != "" && !sameService(u, pricesBase) {
			return nil, fmt.Errorf("price list: a next page outside the price service: %.80s", u)
		}
	}
	if !found {
		return nil, fmt.Errorf("no list prices for %s %s in %s", prod, red, region)
	}
	if pt.PerGB[0] == 0 { // blobs without a tier: assume the account's Hot price
		pt.PerGB[0] = pt.PerGB[1]
	}
	if !hns && prod != "OneLake" && !strings.HasPrefix(red, "Premium") { // page blobs are billed on their own meter
		pt.PageGB = pagePrice(ctx, client, region, kind, red, currency)
	}
	sort.Slice(pt.HotBands, func(i, j int) bool { return pt.HotBands[i].FromGB < pt.HotBands[j].FromGB })
	priceCache.Store(key, pt)
	return pt, nil
}

func (a *app) apiPrices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	if conn == nil {
		fail(w, 400, errors.New("connect first"))
		return
	}
	st := a.cfg.settings()
	currency := firstNonEmpty(q.Get("currency"), st.Currency, "USD")
	region := q.Get("region")
	if region == "" && conn.Info != nil {
		region = conn.Info.Location
	}
	if region == "" && conn.Fabric != nil {
		region = conn.Fabric.Region
	}
	if region == "" {
		region = st.Region
	}
	if region == "" {
		writeJSONResp(w, map[string]any{"needRegion": true, "regions": azureRegions})
		return
	}
	sku := firstNonEmpty(conn.SKU, "Standard_LRS")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	pt, err := fetchPrices(ctx, region, conn.Kind, sku, conn.HNS, currency)
	if err != nil {
		writeJSONResp(w, map[string]any{"error": err.Error(), "regions": azureRegions, "region": region})
		return
	}
	writeJSONResp(w, map[string]any{"prices": pt, "regions": azureRegions, "region": region})
}

var azureRegions = []string{
	"australiaeast", "australiasoutheast", "brazilsouth", "canadacentral", "canadaeast", "centralindia",
	"centralus", "eastasia", "eastus", "eastus2", "francecentral", "germanywestcentral", "italynorth",
	"japaneast", "japanwest", "koreacentral", "mexicocentral", "northcentralus", "northeurope", "norwayeast",
	"polandcentral", "qatarcentral", "southafricanorth", "southafricawest", "southcentralus", "southeastasia",
	"spaincentral", "swedencentral", "switzerlandnorth", "uaenorth", "uksouth", "ukwest", "westcentralus",
	"westeurope", "westus", "westus2", "westus3",
}
