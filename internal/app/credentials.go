package app

// Sign-in: every way Wastegate can reach a storage account, and who is signed in.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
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

// parseSAS accepts a SAS token, or a full SAS URL to an account or container.
// parseSAS reads a SAS URL or token: the account, its endpoint, the token, and
// the container and folder a SAS URL points at (a folder's SAS opens there).
func parseSAS(s, account, endpoint string) (acct, base, sas, cont, prefix string, err error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		u, perr := url.Parse(s)
		if perr != nil {
			return "", "", "", "", "", perr
		}
		t, perr := parseTarget(u.Scheme + "://" + u.Host + u.Path)
		if perr != nil {
			return "", "", "", "", "", perr
		}
		return t.account, t.serviceURL, u.RawQuery, t.container, t.prefix, nil
	}
	if account == "" && endpoint == "" {
		return "", "", "", "", "", errors.New("enter the storage account name for this SAS token")
	}
	if endpoint != "" {
		t, perr := parseTarget(endpoint)
		if perr != nil {
			return "", "", "", "", "", perr
		}
		return t.account, t.serviceURL, strings.TrimPrefix(s, "?"), t.container, t.prefix, nil
	}
	return account, "https://" + account + ".blob.core.windows.net/", strings.TrimPrefix(s, "?"), "", "", nil
}
