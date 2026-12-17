package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// TestScreenshots renders the screenshots in docs/images from a made-up
// company, Contoso: every account, folder, figure and person in them is
// invented. It runs only when asked:
//
//	WASTEGATE_SCREENSHOTS=1 go test -run TestScreenshots ./internal/app
//
// Each image is a 1440×900 window at twice the pixel density, in the dark
// theme (WASTEGATE_SCREENSHOTS=light for the light one).
func TestScreenshots(t *testing.T) {
	mode := os.Getenv("WASTEGATE_SCREENSHOTS")
	if mode == "" {
		t.Skip("set WASTEGATE_SCREENSHOTS=1 to render docs/images")
	}
	theme := "dark"
	if mode == "light" {
		theme = "light"
	}
	out := filepath.Join("..", "..", "docs", "images")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	t.Setenv("WASTEGATE_ACTIONS_DIR", t.TempDir())
	demo := newDemoEstate(t)

	u := startUI(t, newFake(map[string][]*fakeBlob{"c": {blob("a.bin", 1, time.Now())}}))
	ap := u.ac.a
	ap.mu.Lock()
	ap.cred, ap.arm, ap.accounts, ap.accountsAt = demoCred{}, newARM(demoCred{}), demo.accounts, time.Now()
	ap.spec, ap.ident = authSpec{Method: "cli"}, &identity{Name: "Alex Morgan", User: "alex.morgan@contoso.com", Tenant: "contoso"}
	ap.conn, ap.res = nil, nil // no account open yet
	ap.mu.Unlock()
	writeDemoHistory(t, demo)

	u.do(chromedp.EmulateViewport(1440, 900, chromedp.EmulateScale(2)),
		chromedp.Func(func(ctx context.Context, tg *chromedp.Target) error {
			_, err := cdp.Call(ctx, tg, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}}})
			return err
		}),
		chromedp.Navigate(u.ac.base+"/?t="+ap.token), chromedp.WaitVisible(chromedp.CSS("#pickSrc")))
	shot := func(name string) {
		t.Helper()
		time.Sleep(600 * time.Millisecond) // transitions and the treemap settle
		// The fake services run on 127.0.0.1: show the addresses Azure would have.
		u.eval(`(() => { const w = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT); let n;
			while ((n = w.nextNode())) n.nodeValue = n.nodeValue.replace(/http:\/\/127\.0\.0\.1:\d+\/([a-z0-9]+)\/?/g, "https://$1.blob.core.windows.net/");
			return true; })()`)
		buf, err := chromedp.Run(u.ctx, chromedp.CaptureScreenshot())
		if err != nil {
			t.Fatal(err)
		}
		if theme == "light" {
			name = strings.TrimSuffix(name, ".png") + "-light.png"
		}
		if err := os.WriteFile(filepath.Join(out, name), buf, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s (%d KiB)", name, len(buf)>>10)
	}
	waitFor := func(js string) {
		t.Helper()
		for i := 0; i < 400; i++ {
			if ok, _ := u.eval(js).(bool); ok {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", js)
	}

	// The account list.
	u.click(`#pickSrc [data-s="storage"]`)
	waitFor(`document.body.innerText.includes("contosoprodlogs")`)
	time.Sleep(1500 * time.Millisecond) // sizes arrive from Azure Monitor
	shot("accounts.png")

	// The Overview: every account at a glance.
	u.click(`#pickSrc [data-s="estate"]`)
	waitFor(fmt.Sprintf(`document.querySelectorAll(".est-rows tbody tr").length === %d && !document.querySelector(".est-note .spinner")`, len(demo.accounts)))
	shot("overview.png")

	// Fix…: the rule, previewed on every blob, with what reads could cost.
	u.press(`.est-rows tr[data-open$="contosoprodlogs"] [data-fix]`)
	u.do(chromedp.WaitVisible(chromedp.CSS(`#lcSim tr.total`)))
	shot("lifecycle-rule.png")
	u.press(topDialog + ` [data-x]`)

	// An account: the explorer, then Insights.
	u.eval(`(() => { document.querySelector("#acctBtn").click(); return true; })()`)
	u.click(`#pickSrc [data-s="estate"]`)
	waitFor(`document.querySelector('.est-rows tr[data-open$="contosoanalytics"]') !== null`)
	u.eval(`(() => { document.querySelector('.est-rows tr[data-open$="contosoanalytics"] td').click(); return true; })()`)
	waitFor(`document.title.includes("contosoanalytics") && document.querySelector("#map") !== null`)
	u.click(`#tabs [data-tab="explorer"]`)
	for _, name := range []string{"raw", "telemetry"} { // open a few folders, as someone exploring would
		u.eval(fmt.Sprintf(`(() => { const r = [...document.querySelectorAll(".row[data-i]")].find(e => e.querySelector(".tx").textContent === %q); r.querySelector(".tw").click(); return true; })()`, name))
		time.Sleep(200 * time.Millisecond)
	}
	shot("explorer.png")
	u.click(`#tabs [data-tab="insights"]`)
	waitFor(`document.querySelector("#card-cool") !== null && !document.querySelector("#card-cool .spinner")`)
	shot("insights.png")

	// History: every change, with undo.
	u.click(`#tabs [data-tab="activity"]`)
	waitFor(`document.querySelectorAll("#hist .hrow").length > 0`)
	u.eval(`(() => { const s = document.querySelector("#hScope"); s.value = "all"; s.dispatchEvent(new Event("change")); return true; })()`)
	waitFor(`document.querySelectorAll("#hist .hrow").length >= 8`)
	u.eval(`(() => { for (const p of document.querySelectorAll("#hist p.faint")) if (p.textContent.startsWith("Kept in")) p.textContent = "Kept in %APPDATA%\\Wastegate\\actions"; return true; })()`)
	shot("history.png")
}

// demoCred signs in as a made-up person.
type demoCred struct{}

func (demoCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	claims, _ := json.Marshal(map[string]string{"name": "Alex Morgan", "upn": "alex.morgan@contoso.com", "tid": "contoso"})
	tok := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
	return azcore.AccessToken{Token: tok, ExpiresOn: time.Now().Add(time.Hour)}, nil
}

type demoAccount struct {
	name, sub, rg, region string
	hns                   bool
	sku                   string
	tiers                 map[string]float64 // TiB by tier, as Azure Monitor counts it
	before                float64            // TiB 30 days ago
	versioning            bool
	softDays              int
	policy                string
	reads                 [2]float64 // operations (millions) and TiB read in 30 days
	tags                  map[string]string
	scan                  map[string][]*fakeBlob // the newest saved scan, if scanned
}

type demoEstate struct {
	accounts []accountInfo
	specs    []demoAccount
}

const tib = int64(1) << 40

// newDemoEstate builds Contoso's estate: three subscriptions, fourteen
// accounts, a fake Resource Manager and Azure Monitor for them, list prices,
// and saved scans of the accounts Wastegate has looked into.
func newDemoEstate(t *testing.T) *demoEstate {
	t.Helper()
	now := time.Now()
	day := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	rnd := rand.New(rand.NewPCG(7, 42))
	coolRule := `{"rules":[{"enabled":true,"name":"coolDown","type":"Lifecycle","definition":{"filters":{"blobTypes":["blockBlob"]},"actions":{"baseBlob":{"tierToCool":{"daysAfterModificationGreaterThan":30}}}}}]}`
	archiveRule := `{"rules":[{"enabled":true,"name":"archiveBackups","type":"Lifecycle","definition":{"filters":{"blobTypes":["blockBlob"]},"actions":{"baseBlob":{"tierToCool":{"daysAfterModificationGreaterThan":7},"tierToArchive":{"daysAfterModificationGreaterThan":90}},"version":{"delete":{"daysAfterCreationGreaterThan":30}}}}}]}`

	// Logs: one file per service and day, all left in Hot.
	logs := map[string][]*fakeBlob{}
	for _, svc := range []string{"checkout", "payments", "catalog", "identity", "search", "gateway"} {
		for d := 0; d < 420; d++ {
			b := blob(fmt.Sprintf("%s/%s/%s.json.gz", svc, day(d).Format("2006/01"), day(d).Format("2006-01-02")), int64(float64(tib)*(0.025+rnd.Float64()*0.025)), day(d))
			logs["app-logs"] = append(logs["app-logs"], b)
		}
	}

	specs := []demoAccount{
		{name: "contosoprodlogs", sub: "Contoso Production", rg: "rg-observability", region: "westeurope", sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 96}, before: 82, softDays: 7, reads: [2]float64{3, 2}, scan: logs,
			tags: map[string]string{"env": "prod", "owner": "platform"}},
		{name: "contosobackups", sub: "Contoso Production", rg: "rg-backup", region: "northeurope", sku: "Standard_GRS",
			tiers: map[string]float64{"Cool": 60, "Archive": 140}, before: 196, versioning: true, softDays: 14, policy: archiveRule,
			tags: map[string]string{"env": "prod", "owner": "infrastructure"}},
		{name: "contosoarchive", sub: "Contoso Production", rg: "rg-backup", region: "northeurope", sku: "Standard_GRS",
			tiers: map[string]float64{"Archive": 210}, before: 208, policy: archiveRule, tags: map[string]string{"env": "prod", "retention": "7y"}},
		{name: "contosoiotraw", sub: "Contoso Analytics", rg: "rg-iot", region: "westeurope", hns: true, sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 38, "Cool": 6}, before: 39, softDays: 7, reads: [2]float64{6, 4},
			scan: demoFolders(rnd, "telemetry", 38, 0.78, now), tags: map[string]string{"env": "prod", "owner": "iot"}},
		{name: "contosomedia", sub: "Contoso Production", rg: "rg-web", region: "westeurope", sku: "Standard_ZRS",
			tiers: map[string]float64{"Hot": 22}, before: 21, versioning: true, softDays: 7, reads: [2]float64{140, 180},
			scan: demoFolders(rnd, "images", 22, 0.7, now), tags: map[string]string{"env": "prod", "owner": "web"}},
		{name: "contosoml", sub: "Contoso Analytics", rg: "rg-ml", region: "eastus2", hns: true, sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 14}, before: 10.5, softDays: 7, tags: map[string]string{"env": "prod", "owner": "data-science"}},
		{name: "contosolegacyftp", sub: "Contoso Production", rg: "rg-legacy", region: "northeurope", sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 7.8}, before: 7.8, scan: demoFolders(rnd, "ftp", 7.8, 0.97, now),
			tags: map[string]string{"env": "prod", "owner": "finance"}},
		{name: "contosoexports", sub: "Contoso Analytics", rg: "rg-reporting", region: "westeurope", sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 0.9, "Cool": 2.3}, before: 3, softDays: 7, policy: coolRule, tags: map[string]string{"env": "prod", "owner": "bi"}},
		{name: "contosodevdata", sub: "Contoso Dev/Test", rg: "rg-dev", region: "westeurope", sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 1.9}, before: 1.8, scan: demoFolders(rnd, "datasets", 1.9, 0.8, now), tags: map[string]string{"env": "dev"}},
		{name: "contosoweb", sub: "Contoso Production", rg: "rg-web", region: "westeurope", sku: "Standard_ZRS",
			tiers: map[string]float64{"Hot": 0.28}, before: 0.27, versioning: true, softDays: 7, reads: [2]float64{30, 6},
			tags: map[string]string{"env": "prod", "owner": "web"}},
		{name: "contosotestfiles", sub: "Contoso Dev/Test", rg: "rg-test", region: "westeurope", sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 0.046}, before: 0.046, tags: map[string]string{"env": "test"}},
		{name: "contosofuncprod", sub: "Contoso Production", rg: "rg-functions", region: "westeurope", sku: "Standard_LRS",
			tiers: map[string]float64{"Hot": 0.002}, before: 0.002, softDays: 7, tags: map[string]string{"env": "prod"}},
		{name: "contosostaging", sub: "Contoso Dev/Test", rg: "rg-dev", region: "westeurope", sku: "Standard_LRS",
			tiers: map[string]float64{}, before: 0, tags: map[string]string{"env": "staging"}},
	}
	// The account to open: a lake of raw, curated and archived data.
	lake := demoLake(rnd, now)
	lakeTiers := map[string]float64{}
	var lakeBytes int64
	for _, bs := range lake {
		for _, b := range bs {
			lakeTiers[b.tier] += float64(b.size) / float64(tib)
			lakeBytes += b.size
		}
	}
	specs = append([]demoAccount{{name: "contosoanalytics", sub: "Contoso Analytics", rg: "rg-data-platform", region: "westeurope", sku: "Standard_LRS",
		tiers: lakeTiers, before: float64(lakeBytes) / float64(tib) * 0.94, softDays: 14, reads: [2]float64{9, 6}, scan: lake,
		tags: map[string]string{"env": "prod", "owner": "data-platform", "cost-center": "CC-4410"}}}, specs...)

	fake := &estateFake{cap: map[string]map[string]int64{}, hist: map[string][2]int64{}, pageBlob: map[string]int64{},
		svc: map[string]string{}, policy: map[string]string{}, reads: map[string][2]int64{}, blobs: map[string]int64{},
		costs: demoCosts(now)}
	d := &demoEstate{specs: specs}
	for _, s := range specs {
		capa, total := map[string]int64{}, int64(0)
		for tier, tb := range s.tiers {
			capa[tier] = int64(tb * float64(tib))
			total += capa[tier]
		}
		fake.cap[s.name], fake.hist[s.name] = capa, [2]int64{int64(s.before * float64(tib)), total}
		fake.svc[s.name], fake.policy[s.name] = svcJSON(s.versioning, s.softDays), s.policy
		fake.reads[s.name] = [2]int64{int64(s.reads[0] * 1e6), int64(s.reads[1] * float64(tib))}
		fake.blobs[s.name] = int64(float64(total) / (24 << 20)) // about 24 MiB a blob
		if s.scan != nil {
			fake.blobs[s.name] = 0
			for _, bs := range s.scan {
				fake.blobs[s.name] += int64(len(bs))
			}
		}
		sub := map[string]string{"Contoso Production": "1f6e0c52", "Contoso Analytics": "8a31d7b4", "Contoso Dev/Test": "c09e24aa"}[s.sub]
		d.accounts = append(d.accounts, accountInfo{
			ID:   "/subscriptions/" + sub + "/resourceGroups/" + s.rg + "/providers/Microsoft.Storage/storageAccounts/" + s.name,
			Name: s.name, Location: s.region, Kind: "StorageV2", SKU: s.sku, ResourceGroup: s.rg, Subscription: sub, SubName: s.sub,
			HNS: s.hns, AccessTier: "Hot", Created: now.AddDate(-2, -int(rnd.IntN(30)), 0).Format(time.RFC3339), Tags: s.tags, Tenant: "contoso",
		})
		for _, red := range []string{"LRS", "ZRS", "GRS"} {
			seedDemoPrices(t, s.region, s.hns, red)
		}
	}
	srv := httptest.NewTLSServer(fake)
	t.Cleanup(srv.Close)
	b, tr := armBase, armTransport
	t.Cleanup(func() { armBase, armTransport = b, tr })
	armBase, armTransport = srv.URL, srv.Client()

	// Saved scans, and a blob service for each scanned account that answers
	// with the same blobs.
	for i, s := range specs {
		if s.scan == nil {
			blobSrv := httptest.NewServer(newFake(map[string][]*fakeBlob{"data": {blob("readme.txt", 1, now)}}))
			t.Cleanup(blobSrv.Close)
			d.accounts[i].BlobEndpoint = blobSrv.URL + "/" + s.name + "/"
			continue
		}
		if s.name == "contosoanalytics" { // a month ago too, for What changed
			older := map[string][]*fakeBlob{}
			for c, bs := range s.scan {
				for _, b := range bs {
					if b.mod.Before(now.AddDate(0, 0, -30)) {
						older[c] = append(older[c], b)
					}
				}
			}
			saveDemoScan(t, s.name, older, now.AddDate(0, 0, -30))
		}
		saveDemoScan(t, s.name, s.scan, now.Add(-3*time.Hour))
		blobSrv := httptest.NewServer(newFake(s.scan))
		t.Cleanup(blobSrv.Close)
		d.accounts[i].BlobEndpoint = blobSrv.URL + "/" + s.name + "/"
	}
	return d
}

// demoCosts is what Cost Management bills contosoanalytics: last month and
// this month so far, by meter.
func demoCosts(now time.Time) string {
	this := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := this.AddDate(0, -1, 0)
	var rows []string
	for _, m := range []struct {
		when    time.Time
		sub, me string
		unit    string
		qty     float64
		cost    float64
	}{
		{last, "General Block Blob v2", "Hot LRS Data Stored", "1 GB/Month", 26100, 535.20},
		{last, "General Block Blob v2", "Cool LRS Data Stored", "1 GB/Month", 4300, 65.36},
		{last, "General Block Blob v2", "Archive LRS Data Stored", "1 GB/Month", 3570, 3.53},
		{last, "General Block Blob v2", "Hot Read Operations", "10K", 860, 4.47},
		{last, "General Block Blob v2", "Hot LRS Write Operations", "10K", 410, 26.65},
		{last, "General Block Blob v2", "Cool Data Retrieval", "1 GB", 1210, 12.10},
		{last, "Bandwidth", "Standard Data Transfer Out", "1 GB", 2240, 182.30},
		{this, "General Block Blob v2", "Hot LRS Data Stored", "1 GB/Month", 14700, 301.40},
		{this, "General Block Blob v2", "Cool LRS Data Stored", "1 GB/Month", 2390, 36.33},
		{this, "General Block Blob v2", "Hot LRS Write Operations", "10K", 220, 14.30},
		{this, "Bandwidth", "Standard Data Transfer Out", "1 GB", 1190, 96.85},
	} {
		rows = append(rows, fmt.Sprintf(`[%g,%g,%q,%q,%q,%q,"USD"]`, m.cost, m.qty, m.when.Format("2006-01-02T15:04:05"), m.sub, m.me, m.unit))
	}
	return `{"properties":{"columns":[{"name":"Cost"},{"name":"UsageQuantity"},{"name":"BillingMonth"},{"name":"MeterSubCategory"},{"name":"Meter"},{"name":"UnitOfMeasure"},{"name":"Currency"}],"rows":[` +
		strings.Join(rows, ",") + `]}}`
}

// demoLake is contosoanalytics: raw data by source and day, curated tables,
// models, and an archive.
func demoLake(rnd *rand.Rand, now time.Time) map[string][]*fakeBlob {
	data := map[string][]*fakeBlob{}
	gib := float64(int64(1) << 30)
	add := func(cont, name string, gb float64, mod time.Time, tier string) {
		b := blob(name, int64(gb*gib), mod)
		b.tier = tier
		data[cont] = append(data[cont], b)
	}
	day := func(n int) time.Time { return now.AddDate(0, 0, -n).Add(-time.Duration(rnd.IntN(20)) * time.Hour) }
	for d := 0; d < 760; d++ {
		t := day(d)
		p := t.Format("year=2006/month=01/day=02")
		add("raw", "sales/"+p+"/orders.parquet", 2+rnd.Float64()*3, t, "Hot")
		add("raw", "sales/"+p+"/returns.parquet", 0.2+rnd.Float64()*0.4, t, "Hot")
		for h := 0; h < 24; h += 6 {
			add("raw", fmt.Sprintf("telemetry/%s/hour=%02d/events.parquet", p, h), 4+rnd.Float64()*6, t, "Hot")
		}
		add("raw", "crm/"+t.Format("2006/01/02")+"/contacts.json.gz", 0.05+rnd.Float64()*0.1, t, "Hot")
		add("raw", "web/"+t.Format("2006/01/02")+"/clickstream.json.gz", 1+rnd.Float64()*2, t, "Hot")
		if d%7 == 0 {
			tier := "Hot"
			if d > 120 {
				tier = "Cool"
			}
			add("curated", "sales_daily/"+t.Format("2006-01-02")+".parquet", 3+rnd.Float64()*2, t, tier)
			add("curated", "customers/snapshot="+t.Format("2006-01-02")+"/part-0.parquet", 1.5+rnd.Float64(), t, tier)
			add("curated", "inventory/"+t.Format("2006-01-02")+".parquet", 0.8+rnd.Float64(), t, tier)
		}
	}
	for i := 0; i < 60; i++ {
		t := day(rnd.IntN(300))
		add("ml", fmt.Sprintf("models/demand-forecast/v%d/model.onnx", i+1), 0.4+rnd.Float64()*0.8, t, "Hot")
		add("ml", fmt.Sprintf("features/run-%03d/features.parquet", i+1), 6+rnd.Float64()*10, t, "Hot")
	}
	for y := 2019; y <= 2023; y++ {
		for m := 1; m <= 12; m++ {
			t := time.Date(y, time.Month(m), 28, 0, 0, 0, 0, time.UTC)
			add("archive", fmt.Sprintf("%d/%02d/sales-%d-%02d.tar.zst", y, m, y, m), 40+rnd.Float64()*40, t, "Archive")
		}
	}
	for w := 0; w < 52; w++ {
		t := day(w * 7)
		add("backups", "sql/contoso-erp/"+t.Format("2006-01-02")+".bak", 60+rnd.Float64()*20, t, "Cool")
	}
	return data
}

// demoFolders is an account of one container: tb TiB in monthly folders,
// share of it older than three months.
func demoFolders(rnd *rand.Rand, cont string, tb, oldShare float64, now time.Time) map[string][]*fakeBlob {
	var bs []*fakeBlob
	n := 400
	for i := 0; i < n; i++ {
		age := 5 + rnd.IntN(85)
		if float64(i) < oldShare*float64(n) {
			age = 95 + rnd.IntN(900)
		}
		t := now.AddDate(0, 0, -age)
		bs = append(bs, blob(fmt.Sprintf("%s/part-%04d.bin", t.Format("2006/01"), i), int64(tb*float64(tib)/float64(n)), t))
	}
	return map[string][]*fakeBlob{cont: bs}
}

// saveDemoScan saves a scan of data as one of account's whole-account scans, taken at when.
func saveDemoScan(t *testing.T, account string, data map[string][]*fakeBlob, when time.Time) {
	t.Helper()
	x := newCmpFake(t, data)
	x.now = when.Add(-time.Hour)
	res := x.scan("")
	res.scope, res.account, res.root.name = account, account, account
	res.seconds, res.reqs = 4.2+float64(res.root.total.count)/2500, 40+res.root.total.count/4000
	if err := saveScan(res); err != nil {
		t.Fatal(err)
	}
}

// seedDemoPrices stores list prices like West Europe's, as fetchPrices keeps them.
func seedDemoPrices(t *testing.T, region string, hns bool, red string) {
	f := map[string]float64{"LRS": 1, "ZRS": 1.25, "GRS": 2}[red]
	pt := &priceTable{Currency: "USD", Region: region, Redundancy: red, Product: productOf("StorageV2", hns, red), PageGB: 0.045 * f,
		PerGB:     [nTiers]float64{0.0208 * f, 0.0208 * f, 0.0152 * f, 0.0036 * f, 0.00099 * f, 0},
		HotBands:  []priceBand{{0, 0.0208 * f}, {51200, 0.02 * f}, {512000, 0.0192 * f}},
		Write10k:  [nTiers]float64{0.065, 0.065, 0.13, 0.234, 0.13},
		Read10k:   [nTiers]float64{0.0052, 0.0052, 0.013, 0.13, 6.5},
		Retrieval: [nTiers]float64{0, 0, 0.01, 0.03, 0.022}}
	key := strings.Join([]string{region, pt.Product, red, "USD"}, "|")
	priceCache.Store(key, pt)
	t.Cleanup(func() { priceCache.Delete(key) })
}

// writeDemoHistory writes a few past changes to the action log.
func writeDemoHistory(t *testing.T, d *demoEstate) {
	t.Helper()
	id := func(name string) string {
		for _, a := range d.accounts {
			if a.Name == name {
				return a.ID
			}
		}
		return ""
	}
	now := time.Now()
	acts := []action{
		{Kind: "delete", Title: "Delete 2 items: tmp-exports/, scratch/", Account: "contosoprodlogs", AccountID: id("contosoprodlogs"), Who: "Jordan Lee",
			Started: now.Add(-41 * 24 * time.Hour), Done: 3_912, Bytes: 1_240 << 30, Changes: 3_912},
		{Kind: "tier", Title: "Change tier to Archive: 2022/", Account: "contosolegacyftp", AccountID: id("contosolegacyftp"), Who: "Alex Morgan",
			Started: now.Add(-33 * 24 * time.Hour), Done: 6_207, Bytes: 2_310 << 30, Tier: "Archive", Changes: 6_207},
		{Kind: "lifecycle", Title: "Lifecycle rules: coolDown", Account: "contosoexports", AccountID: id("contosoexports"), Who: "Alex Morgan",
			Started: now.Add(-26 * 24 * time.Hour), Done: 1, Changes: 1},
		{Kind: "tier", Title: "Change tier to Cool: curated/sales_daily", Account: "contosoanalytics", AccountID: id("contosoanalytics"), Who: "Alex Morgan",
			Started: now.Add(-9 * 24 * time.Hour), Done: 1840, Bytes: 7_400 << 30, Tier: "Cool", Changes: 1840},
		{Kind: "delete", Title: "Delete 3 items: tmp/, exports/old/, scratch.csv", Account: "contosodevdata", AccountID: id("contosodevdata"), Who: "Sam Rivera",
			Started: now.Add(-4 * 24 * time.Hour), Done: 12_408, Bytes: 312 << 30, Changes: 12_408},
		{Kind: "upload", Title: "Upload 24 files to raw/crm/", Account: "contosoanalytics", AccountID: id("contosoanalytics"), Who: "Alex Morgan",
			Started: now.Add(-50 * time.Hour), Done: 24, Bytes: 3 << 30, Changes: 24},
		{Kind: "lifecycle", Title: "Lifecycle rules: archiveBackups", Account: "contosobackups", AccountID: id("contosobackups"), Who: "Jordan Lee",
			Started: now.Add(-30 * time.Hour), Done: 1, Changes: 1},
		{Kind: "edit", Title: "Edit config/pipelines.json", Account: "contosoanalytics", AccountID: id("contosoanalytics"), Who: "Sam Rivera",
			Started: now.Add(-5 * time.Hour), Done: 1, Bytes: 18 << 10, Changes: 1, Kept: true},
		{Kind: "tier", Title: "Change tier to Cool: raw/web/2025/", Account: "contosoanalytics", AccountID: id("contosoanalytics"), Who: "Alex Morgan",
			Started: now.Add(-26 * time.Hour), Done: 365, Bytes: 640 << 30, Tier: "Cool", Changes: 365},
	}
	var b strings.Builder
	for i := range acts {
		a := &acts[i]
		a.Started = a.Started.Add(time.Duration(i*47%180) * time.Minute) // not all on the same minute
		a.ID = a.Started.UTC().Format("20060102-150405") + fmt.Sprintf("-%d", i+1)
		a.Ended, a.Status = a.Started.Add(time.Duration(30+i*40)*time.Second), "done"
		line, _ := json.Marshal(a)
		b.Write(line)
		b.WriteByte('\n')
	}
	dir := actionsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSampleReport writes docs/sample-report.html: the HTML report of one of the
// made-up company's accounts, to show what a report holds.
//
//	WASTEGATE_SAMPLE_REPORT=1 go test -run TestSampleReport ./internal/app
func TestSampleReport(t *testing.T) {
	if os.Getenv("WASTEGATE_SAMPLE_REPORT") == "" {
		t.Skip("set WASTEGATE_SAMPLE_REPORT=1 to write docs/sample-report.html")
	}
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	t.Setenv("WASTEGATE_ACTIONS_DIR", t.TempDir())
	demo := newDemoEstate(t)
	ac := startApp(t)
	ap := ac.a
	ap.mu.Lock()
	ap.cred, ap.arm, ap.accounts, ap.accountsAt = demoCred{}, newARM(demoCred{}), demo.accounts, time.Now()
	ap.spec, ap.ident = authSpec{Method: "cli"}, &identity{Name: "Alex Morgan", User: "alex.morgan@contoso.com", Tenant: "contoso"}
	ap.mu.Unlock()
	var acct accountInfo
	for _, a := range demo.accounts {
		if a.Name == "contosoanalytics" {
			acct = a
		}
	}
	if code := ac.call("POST", "/api/connect", connectReq{Account: acct.Name, ID: acct.ID, Saved: true}, nil); code != 200 { // the saved scan, as the app opens it
		t.Fatalf("connect: %d", code)
	}
	ac.waitScan()
	var rep []byte
	if code := ac.call("GET", "/api/report", nil, &rep); code != 200 {
		t.Fatalf("report: %d", code)
	}
	// The fake services run on 127.0.0.1: show the addresses Azure would have.
	rep = regexp.MustCompile(`http://127\.0\.0\.1:\d+/([a-z0-9]+)/?`).ReplaceAll(rep, []byte("https://$1.blob.core.windows.net/"))
	if bytes.Contains(rep, []byte("127.0.0.1")) {
		t.Fatal("a local address is left in the report")
	}
	out := filepath.Join("..", "..", "docs", "sample-report.html")
	if err := os.WriteFile(out, rep, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d KiB)", out, len(rep)>>10)
}
