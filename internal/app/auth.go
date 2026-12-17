package app

// Sign-in: every way wastegate can reach a storage account, and the Azure
// Resource Manager calls that list accounts and read their settings.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DaanvS151/wastegate/internal/listing"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

const (
	storageScope = "https://storage.azure.com/.default"
	armScope     = "https://management.azure.com/.default"
)

// armBase is Azure Resource Manager; tests point it, and armTransport, at a fake.
var (
	armBase      = "https://management.azure.com"
	armTransport policy.Transporter
)

// authSpec says how to sign in. Entra ID methods reach every account the
// identity can see; key, SAS and connection string reach one account.
type authSpec struct {
	Method   string `json:"method"` // cli, browser, device, sp, cert, mi, powershell, azd, env, default, key, sas, conn
	Tenant   string `json:"tenant,omitempty"`
	ClientID string `json:"clientId,omitempty"`
	Secret   string `json:"secret,omitempty"`
	CertPath string `json:"certPath,omitempty"`
	Account  string `json:"account,omitempty"` // for key and SAS
	Key      string `json:"key,omitempty"`
	SAS      string `json:"sas,omitempty"`
	Conn     string `json:"conn,omitempty"`
	Endpoint string `json:"endpoint,omitempty"` // custom blob endpoint, e.g. Azurite
	URL      string `json:"url,omitempty"`      // a public container's address, for anonymous access
}

func (s authSpec) entra() bool {
	switch s.Method {
	case "key", "sas", "conn", "anon":
		return false
	}
	return true
}

var methodNames = map[string]string{
	"cli": "Azure CLI", "browser": "Browser sign-in", "device": "Device code",
	"sp": "Service principal (secret)", "cert": "Service principal (certificate)",
	"mi": "Managed identity", "powershell": "Azure PowerShell", "azd": "Azure Developer CLI",
	"env": "Environment variables", "default": "Automatic (DefaultAzureCredential)",
	"key": "Account key", "sas": "SAS token", "conn": "Connection string", "anon": "Public container (anonymous)",
}

// newCredential builds the Entra ID credential for a spec. prompt shows a device code.
func newCredential(s authSpec, prompt func(msg, url, code string)) (azcore.TokenCredential, error) {
	var cred azcore.TokenCredential
	var err error
	switch s.Method {
	case "cli":
		cred, err = azidentity.NewAzureCLICredential(&azidentity.AzureCLICredentialOptions{TenantID: s.Tenant})
	case "powershell":
		cred, err = azidentity.NewAzurePowerShellCredential(&azidentity.AzurePowerShellCredentialOptions{TenantID: s.Tenant})
	case "azd":
		cred, err = azidentity.NewAzureDeveloperCLICredential(&azidentity.AzureDeveloperCLICredentialOptions{TenantID: s.Tenant})
	case "browser":
		cred, err = azidentity.NewInteractiveBrowserCredential(&azidentity.InteractiveBrowserCredentialOptions{TenantID: s.Tenant, ClientID: s.ClientID, DisableAutomaticAuthentication: true})
	case "device":
		cred, err = azidentity.NewDeviceCodeCredential(&azidentity.DeviceCodeCredentialOptions{
			TenantID: s.Tenant, ClientID: s.ClientID, DisableAutomaticAuthentication: true,
			UserPrompt: func(_ context.Context, m azidentity.DeviceCodeMessage) error {
				prompt(m.Message, m.VerificationURL, m.UserCode)
				return nil
			},
		})
	case "sp":
		if s.Tenant == "" || s.ClientID == "" || s.Secret == "" {
			return nil, errors.New("a service principal needs a tenant ID, client ID and secret")
		}
		cred, err = azidentity.NewClientSecretCredential(s.Tenant, s.ClientID, s.Secret, nil)
	case "cert":
		if s.Tenant == "" || s.ClientID == "" || s.CertPath == "" {
			return nil, errors.New("a certificate sign-in needs a tenant ID, client ID and certificate file")
		}
		data, rerr := os.ReadFile(s.CertPath)
		if rerr != nil {
			return nil, rerr
		}
		certs, key, perr := azidentity.ParseCertificates(data, nil)
		if perr != nil {
			return nil, fmt.Errorf("certificate: %w", perr)
		}
		cred, err = azidentity.NewClientCertificateCredential(s.Tenant, s.ClientID, certs, key, nil)
	case "mi":
		opts := &azidentity.ManagedIdentityCredentialOptions{}
		if s.ClientID != "" {
			opts.ID = azidentity.ClientID(s.ClientID)
		}
		cred, err = azidentity.NewManagedIdentityCredential(opts)
	case "env":
		cred, err = azidentity.NewEnvironmentCredential(nil)
	case "default", "":
		cred, err = azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{TenantID: s.Tenant})
	default:
		return nil, fmt.Errorf("unknown sign-in method %q", s.Method)
	}
	if err != nil {
		return nil, err
	}
	return &cachedCred{TokenCredential: cred, toks: map[string]azcore.AccessToken{}}, nil
}

// cachedCred keeps one token per scope and directory: getting one through the
// Azure CLI takes seconds, and every pipeline would otherwise fetch its own.
// Different tokens are fetched at once, the same token once.
//
// A token that needs the person (a browser or device-code sign-in) is asked for
// one at a time, and never for a quiet context: background work, such as
// listing every directory, reports that a directory wants a sign-in instead of
// opening windows.
type cachedCred struct {
	azcore.TokenCredential
	mu       sync.Mutex
	toks     map[string]azcore.AccessToken
	fetching map[string]*sync.Mutex
	interact sync.Mutex
}

// authenticator is a credential that can ask the person to sign in.
type authenticator interface {
	Authenticate(context.Context, *policy.TokenRequestOptions) (azidentity.AuthenticationRecord, error)
}

func (c *cachedCred) GetToken(ctx context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	// Always the same kind of token: the SDK keeps tokens with and without
	// continuous access evaluation in separate caches, so a sign-in for one
	// kind would leave the other empty, and the browser would open again an
	// hour later when the first token ran out.
	o.EnableCAE = true
	key := strings.Join(o.Scopes, " ") + "|" + strings.ToLower(o.TenantID)
	fresh := func() (azcore.AccessToken, bool) {
		t, ok := c.toks[key]
		return t, ok && o.Claims == "" && time.Until(t.ExpiresOn) > 5*time.Minute
	}
	c.mu.Lock()
	if t, ok := fresh(); ok {
		c.mu.Unlock()
		return t, nil
	}
	if c.fetching == nil {
		c.fetching = map[string]*sync.Mutex{}
	}
	f := c.fetching[key]
	if f == nil {
		f = &sync.Mutex{}
		c.fetching[key] = f
	}
	c.mu.Unlock()
	f.Lock()
	defer f.Unlock()
	c.mu.Lock()
	t, ok := fresh()
	c.mu.Unlock()
	if ok {
		return t, nil
	}
	t, err := c.TokenCredential.GetToken(ctx, o)
	if a, ok := c.TokenCredential.(authenticator); ok && needsPerson(err) && !isQuiet(ctx) {
		c.interact.Lock()
		// Someone may have signed in while this waited.
		if t, err = c.TokenCredential.GetToken(ctx, o); needsPerson(err) {
			if _, err = a.Authenticate(ctx, &o); err == nil {
				t, err = c.TokenCredential.GetToken(ctx, o)
			}
		}
		c.interact.Unlock()
	}
	if err == nil {
		c.mu.Lock()
		c.toks[key] = t
		c.mu.Unlock()
	}
	return t, err
}

// identity describes who a token belongs to, from its (unverified) claims.
type identity struct {
	Name   string `json:"name"`
	User   string `json:"user"`
	Tenant string `json:"tenant"`
	App    bool   `json:"app"`
}

func tokenIdentity(tok string) identity {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return identity{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return identity{}
	}
	var c map[string]any
	if json.Unmarshal(raw, &c) != nil {
		return identity{}
	}
	str := func(k string) string { s, _ := c[k].(string); return s }
	id := identity{Name: str("name"), Tenant: str("tid")}
	for _, k := range []string{"upn", "unique_name", "preferred_username", "email"} {
		if id.User = str(k); id.User != "" {
			break
		}
	}
	if id.User == "" {
		id.App = true
		id.User = str("appid")
		if id.Name == "" {
			id.Name = "App " + id.User
		}
	}
	if id.Name == "" {
		id.Name = id.User
	}
	return id
}

// ---------- Azure Resource Manager ----------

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
				u = r.Next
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

// findAccount looks an account up by name in Resource Graph.
func (a *armClient) findAccount(ctx context.Context, name string, all []accountInfo) *accountInfo {
	for i := range all {
		if strings.EqualFold(all[i].Name, name) {
			return &all[i]
		}
	}
	return nil
}

// ---------- prices ----------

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

// fetchPrices reads list prices from the public Azure Retail Prices API.
// pagePrice is the list price per GB-month of standard page blobs, 0 if unknown.
func pagePrice(ctx context.Context, client *http.Client, region, kind, red, currency string) float64 {
	prod := "Standard Page Blob v2"
	if kind == "Storage" {
		prod = "Standard Page Blob"
	}
	filter := fmt.Sprintf("serviceName eq 'Storage' and armRegionName eq '%s' and priceType eq 'Consumption' and productName eq '%s' and meterName eq '%s Data Stored'", region, prod, red)
	u := "https://prices.azure.com/api/retail/prices?currencyCode=" + url.QueryEscape("'"+currency+"'") + "&$filter=" + url.QueryEscape(filter)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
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
	u := "https://prices.azure.com/api/retail/prices?currencyCode=" + url.QueryEscape("'"+currency+"'") + "&$filter=" + url.QueryEscape(filter)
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
		u = r.Next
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
