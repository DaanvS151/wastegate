package app

// Azure Resource Manager: listing storage accounts, reading their settings,
// and Azure Monitor's figures for them.

import (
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

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
)

type armClient struct{ pl runtime.Pipeline }

func newARM(cred azcore.TokenCredential) *armClient {
	auth := runtime.NewBearerTokenPolicy(cred, []string{armScope}, nil)
	return &armClient{pl: runtime.NewPipeline("wastegate", version, runtime.PipelineOptions{PerRetry: []policy.Policy{auth}},
		&azcore.ClientOptions{Telemetry: policy.TelemetryOptions{ApplicationID: "wastegate/" + version}, Transport: armTransport})}
}

func (a *armClient) call(ctx context.Context, method, u string, body any, into any) error {
	req, err := runtime.NewRequest(ctx, method, u)
	if err != nil {
		return err
	}
	if body != nil {
		if err := runtime.MarshalAsJSON(req, body); err != nil {
			return err
		}
	}
	resp, err := a.pl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return runtime.NewResponseError(resp)
	}
	if into == nil {
		return nil
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

// nextARM checks a next-page link before it's followed: the sign-in's token
// goes with the request, so only to Resource Manager itself.
func nextARM(link string) (string, error) {
	if link != "" && !sameService(link, armBase) {
		return "", fmt.Errorf("a next-page link outside Resource Manager: %.80s", link)
	}
	return link, nil
}

// sameService says whether link is on base's scheme, host and port, a port
// written out (https://host:443/) or not.
func sameService(link, base string) bool {
	u, err := url.Parse(link)
	b, berr := url.Parse(base)
	if err != nil || berr != nil || u.Scheme != b.Scheme || !strings.EqualFold(u.Hostname(), b.Hostname()) {
		return false
	}
	port := func(x *url.URL) string {
		if p := x.Port(); p != "" {
			return p
		}
		return map[string]string{"https": "443", "http": "80"}[x.Scheme]
	}
	return port(u) == port(b)
}

// accountInfo is one storage account as the picker shows it.
type accountInfo struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Location      string            `json:"location"`
	Kind          string            `json:"kind"`
	SKU           string            `json:"sku"`
	ResourceGroup string            `json:"resourceGroup"`
	Subscription  string            `json:"subscription"`
	SubName       string            `json:"subscriptionName"`
	HNS           bool              `json:"hns"`
	Created       string            `json:"created,omitempty"`
	AccessTier    string            `json:"accessTier,omitempty"`
	BlobEndpoint  string            `json:"blobEndpoint,omitempty"`
	PublicAccess  *bool             `json:"publicAccess,omitempty"`
	SharedKey     *bool             `json:"sharedKey,omitempty"`
	MinTLS        string            `json:"minTls,omitempty"`
	NetDefault    string            `json:"networkDefault,omitempty"`
	Tags          map[string]string `json:"tags,omitempty"`
	Tenant        string            `json:"tenant,omitempty"` // the directory whose token reaches it

	owner string // the directory the account belongs to, which a delegated one isn't reached through
}

const graphQuery = `resources
| where type =~ 'microsoft.storage/storageaccounts'
| join kind=leftouter (resourcecontainers | where type =~ 'microsoft.resources/subscriptions' | project subscriptionId, subscriptionName = name) on subscriptionId
| project id, name, location, kind, sku = tostring(sku.name), resourceGroup, subscriptionId, subscriptionName, tenantId,
  hns = properties.isHnsEnabled, created = tostring(properties.creationTime), accessTier = tostring(properties.accessTier),
  blobEndpoint = tostring(properties.primaryEndpoints.blob), publicAccess = properties.allowBlobPublicAccess,
  sharedKey = properties.allowSharedKeyAccess, minTls = tostring(properties.minimumTlsVersion),
  networkDefault = tostring(properties.networkAcls.defaultAction), tags
| order by name asc`

// listAccounts returns every storage account the identity can see, through one
// Resource Graph query across all subscriptions; it falls back to listing each
// subscription when Resource Graph isn't available.
func (a *armClient) listAccounts(ctx context.Context) ([]accountInfo, error) {
	var out []accountInfo
	skip := ""
	for {
		body := map[string]any{"query": graphQuery, "options": map[string]any{"resultFormat": "objectArray", "$top": 1000}}
		if skip != "" {
			body["options"].(map[string]any)["$skipToken"] = skip
		}
		var r struct {
			Data []struct {
				accountInfo
				SubID        string `json:"subscriptionId"`
				TenantID     string `json:"tenantId"`
				HNS          any    `json:"hns"` // Resource Graph writes tobool() as 1: read it either way
				PublicAccess any    `json:"publicAccess"`
				SharedKey    any    `json:"sharedKey"`
				Tags         any    `json:"tags"`
			} `json:"data"`
			Skip string `json:"$skipToken"`
		}
		if err := a.call(ctx, http.MethodPost, armBase+"/providers/Microsoft.ResourceGraph/resources?api-version=2022-10-01", body, &r); err != nil {
			var re *azcore.ResponseError
			var je *json.UnmarshalTypeError
			var se *json.SyntaxError
			// Resource Graph said no, or answered in a shape this doesn't read: list
			// subscription by subscription. A sign-in problem would fail the same way there.
			if len(out) == 0 && (errors.As(err, &re) || errors.As(err, &je) || errors.As(err, &se)) {
				return a.listAccountsBySubscription(ctx)
			}
			return out, err
		}
		for _, d := range r.Data {
			acc := d.accountInfo
			acc.Subscription, acc.owner = d.SubID, d.TenantID
			if b := optBool(d.HNS); b != nil {
				acc.HNS = *b
			}
			acc.PublicAccess, acc.SharedKey = optBool(d.PublicAccess), optBool(d.SharedKey)
			if m, ok := d.Tags.(map[string]any); ok {
				acc.Tags = map[string]string{}
				for k, v := range m {
					acc.Tags[k] = fmt.Sprint(v)
				}
			}
			out = append(out, acc)
		}
		if skip = r.Skip; skip == "" {
			return out, nil
		}
	}
}

// optBool reads a JSON boolean, also as Resource Graph sometimes writes one: 1 or 0, "true" or "false".
func optBool(v any) *bool {
	var b bool
	switch x := v.(type) {
	case bool:
		b = x
	case float64:
		b = x != 0
	case string:
		switch strings.ToLower(x) {
		case "true":
			b = true
		case "false":
		default:
			return nil
		}
	default:
		return nil
	}
	return &b
}

func (a *armClient) listAccountsBySubscription(ctx context.Context) ([]accountInfo, error) {
	var subs struct {
		Value []struct {
			ID     string `json:"subscriptionId"`
			Name   string `json:"displayName"`
			Tenant string `json:"tenantId"`
		} `json:"value"`
	}
	if err := a.call(ctx, http.MethodGet, armBase+"/subscriptions?api-version=2022-12-01", nil, &subs); err != nil {
		return nil, err
	}
	var mu sync.Mutex
	var out []accountInfo
	var wg sync.WaitGroup
	for _, s := range subs.Value {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u := armBase + "/subscriptions/" + s.ID + "/providers/Microsoft.Storage/storageAccounts?api-version=2023-05-01"
			for u != "" {
				var r struct {
					Value []struct {
						ID       string                `json:"id"`
						Name     string                `json:"name"`
						Location string                `json:"location"`
						Kind     string                `json:"kind"`
						Tags     map[string]string     `json:"tags"`
						SKU      struct{ Name string } `json:"sku"`
						Props    struct {
							HNS          bool                  `json:"isHnsEnabled"`
							Created      string                `json:"creationTime"`
							AccessTier   string                `json:"accessTier"`
							PublicAccess *bool                 `json:"allowBlobPublicAccess"`
							SharedKey    *bool                 `json:"allowSharedKeyAccess"`
							MinTLS       string                `json:"minimumTlsVersion"`
							Endpoints    struct{ Blob string } `json:"primaryEndpoints"`
							Net          struct {
								Default string `json:"defaultAction"`
							} `json:"networkAcls"`
						} `json:"properties"`
					} `json:"value"`
					Next string `json:"nextLink"`
				}
				if a.call(ctx, http.MethodGet, u, nil, &r) != nil {
					return
				}
				mu.Lock()
				for _, v := range r.Value {
					rg := ""
					if parts := strings.Split(v.ID, "/"); len(parts) > 4 {
						rg = parts[4]
					}
					out = append(out, accountInfo{
						ID: v.ID, Name: v.Name, Location: v.Location, Kind: v.Kind, SKU: v.SKU.Name, ResourceGroup: rg,
						Subscription: s.ID, SubName: s.Name, owner: s.Tenant, HNS: v.Props.HNS, Created: v.Props.Created, AccessTier: v.Props.AccessTier,
						BlobEndpoint: v.Props.Endpoints.Blob, PublicAccess: v.Props.PublicAccess, SharedKey: v.Props.SharedKey,
						MinTLS: v.Props.MinTLS, NetDefault: v.Props.Net.Default, Tags: v.Tags,
					})
				}
				mu.Unlock()
				if u, _ = nextARM(r.Next); u == "" {
					return
				}
			}
		}()
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// blobServiceInfo holds the data-protection settings of an account's blob service.
type blobServiceInfo struct {
	Source              string `json:"source"` // arm: everything known; data: only soft delete
	SoftDelete          bool   `json:"softDelete"`
	SoftDeleteDays      int    `json:"softDeleteDays"`
	ContainerSoftDelete bool   `json:"containerSoftDelete"`
	ContainerDays       int    `json:"containerSoftDeleteDays"`
	Versioning          bool   `json:"versioning"`
	ChangeFeed          bool   `json:"changeFeed"`
	LastAccessTracking  bool   `json:"lastAccessTracking"`
	PointInTimeRestore  bool   `json:"pointInTimeRestore"`
	LifecycleRules      int    `json:"lifecycleRules"` // -1 unknown
}

func (a *armClient) blobService(ctx context.Context, id string) (*blobServiceInfo, error) {
	var r struct {
		Props struct {
			Delete struct {
				Enabled bool `json:"enabled"`
				Days    int  `json:"days"`
			} `json:"deleteRetentionPolicy"`
			ContDelete struct {
				Enabled bool `json:"enabled"`
				Days    int  `json:"days"`
			} `json:"containerDeleteRetentionPolicy"`
			Versioning bool `json:"isVersioningEnabled"`
			ChangeFeed struct {
				Enabled bool `json:"enabled"`
			} `json:"changeFeed"`
			LastAccess struct {
				Enable bool `json:"enable"`
			} `json:"lastAccessTimeTrackingPolicy"`
			Restore struct {
				Enabled bool `json:"enabled"`
			} `json:"restorePolicy"`
		} `json:"properties"`
	}
	if err := a.call(ctx, http.MethodGet, armBase+id+"/blobServices/default?api-version=2023-05-01", nil, &r); err != nil {
		return nil, err
	}
	p := r.Props
	info := &blobServiceInfo{
		Source:     "arm",
		SoftDelete: p.Delete.Enabled, SoftDeleteDays: p.Delete.Days,
		ContainerSoftDelete: p.ContDelete.Enabled, ContainerDays: p.ContDelete.Days,
		Versioning: p.Versioning, ChangeFeed: p.ChangeFeed.Enabled,
		LastAccessTracking: p.LastAccess.Enable, PointInTimeRestore: p.Restore.Enabled, LifecycleRules: -1,
	}
	var lc struct {
		Props struct {
			Policy struct {
				Rules []json.RawMessage `json:"rules"`
			} `json:"policy"`
		} `json:"properties"`
	}
	err := a.call(ctx, http.MethodGet, armBase+id+"/managementPolicies/default?api-version=2023-05-01", nil, &lc)
	switch {
	case err == nil:
		info.LifecycleRules = len(lc.Props.Policy.Rules)
	case statusOf(err) == 404:
		info.LifecycleRules = 0
	}
	return info, nil
}

// capacity reads the blob service's latest capacity and blob count from Azure Monitor.
// monitorCapacity is what Azure Monitor counts for an account's blobs: the
// billed capacity, versions, snapshots and soft-deleted data included.
type monitorCapacity struct {
	Bytes      int64            `json:"bytes"`
	Blobs      int64            `json:"blobs"`
	Containers int64            `json:"containers"`
	At         string           `json:"at,omitempty"`      // time of the latest data point (UTC)
	Changed    string           `json:"changed,omitempty"` // when the capacity last changed: Monitor measures about daily
	Steady     bool             `json:"steady,omitempty"`  // unchanged over the whole window (3 days)
	Tiers      [nTiers]int64    `json:"tiers"`             // bytes by access tier (listing.TierCode order)
	TierBlobs  [nTiers]int64    `json:"tierBlobs"`         // blob count by tier
	Types      map[string]int64 `json:"types,omitempty"`   // bytes by blob type
}

// capacity reads the latest capacity metrics, split by tier and blob type.
func (a *armClient) capacity(ctx context.Context, id string) (*monitorCapacity, error) {
	type series struct {
		Name       struct{ Value string } `json:"name"`
		Timeseries []struct {
			Meta []struct {
				Name  struct{ Value string } `json:"name"`
				Value string                 `json:"value"`
			} `json:"metadatavalues"`
			Data []struct {
				Time    string   `json:"timeStamp"`
				Average *float64 `json:"average"`
			} `json:"data"`
		} `json:"timeseries"`
	}
	var r struct{ Value []series }
	get := func(names, filter string) error {
		q := url.Values{"api-version": {"2023-10-01"}, "metricnames": {names}, "aggregation": {"Average"}, "interval": {"PT1H"}, "timespan": {"P3D"}}
		if filter != "" {
			q.Set("$filter", filter)
		}
		var part struct{ Value []series }
		if err := a.call(ctx, http.MethodGet, armBase+id+"/blobServices/default/providers/microsoft.insights/metrics?"+q.Encode(), nil, &part); err != nil {
			return err
		}
		r.Value = append(r.Value, part.Value...)
		return nil
	}
	if err := get("BlobCapacity,BlobCount", "Tier eq '*' and BlobType eq '*'"); err != nil {
		return nil, err
	}
	if err := get("ContainerCount", ""); err != nil {
		return nil, err
	}
	c := &monitorCapacity{Types: map[string]int64{}}
	totals := map[string]float64{} // capacity summed over tiers and types, by time
	for _, v := range r.Value {
		if v.Name.Value == "BlobCapacity" {
			for _, ts := range v.Timeseries {
				for _, d := range ts.Data {
					if d.Average != nil {
						totals[d.Time] += *d.Average
					}
				}
			}
		}
		for _, ts := range v.Timeseries {
			var last float64
			var at string
			for _, d := range ts.Data {
				if d.Average != nil {
					last, at = *d.Average, d.Time
				}
			}
			if at > c.At {
				c.At = at
			}
			tier, btype := uint8(0), ""
			for _, m := range ts.Meta {
				switch strings.ToLower(m.Name.Value) {
				case "tier":
					tier = monitorTier(m.Value)
				case "blobtype":
					btype = m.Value
				}
			}
			n := int64(last)
			switch v.Name.Value {
			case "BlobCapacity":
				c.Bytes += n
				c.Tiers[tier] += n
				if btype != "" {
					c.Types[btype] += n
				}
			case "BlobCount":
				c.Blobs += n
				c.TierBlobs[tier] += n
			case "ContainerCount":
				c.Containers += n
			}
		}
	}
	times := make([]string, 0, len(totals))
	for t := range totals {
		times = append(times, t)
	}
	sort.Strings(times)
	if len(times) > 0 {
		c.Changed, c.Steady = times[0], true
		for i := 1; i < len(times); i++ {
			if totals[times[i]] != totals[times[i-1]] {
				c.Changed, c.Steady = times[i], false
			}
		}
	}
	return c, nil
}

// monitorTier maps Azure Monitor's tier names to tier codes.
func monitorTier(s string) uint8 {
	switch strings.ToLower(s) {
	case "hot":
		return 1
	case "cool":
		return 2
	case "cold":
		return 3
	case "archive":
		return 4
	case "", "untiered", "standard", "premium":
		return 0
	}
	return 5
}
