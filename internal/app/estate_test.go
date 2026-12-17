package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// The overview, from a stand-in Azure Monitor and Resource Manager: each
// account's size by tier, 30-day growth, settings, rules and list price, and
// the page that sums them up.

const gib = int64(1) << 30

type estateFake struct {
	cap      map[string]map[string]int64 // account → tier → bytes now
	hist     map[string][2]int64         // account → bytes 30 days ago, now
	pageBlob map[string]int64            // account → page blob bytes (untiered)
	svc      map[string]string           // account → blobServices answer
	policy   map[string]string           // account → policy JSON, "" for none
	later    bool                        // Monitor has published a newer figure
	reads    map[string][2]int64         // account → 30 days of reads: operations, bytes
	blobs    map[string]int64            // account → blob count
	costs    string                      // Cost Management's answer to any query; "" for none
}

func (e *estateFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.Path
	if strings.HasSuffix(p, "/providers/Microsoft.CostManagement/query") && e.costs != "" {
		fmt.Fprint(w, e.costs)
		return
	}
	acct := p[strings.Index(p, "/storageAccounts/")+len("/storageAccounts/"):]
	acct, _, _ = strings.Cut(acct, "/")
	now := time.Now().UTC().Truncate(time.Hour)
	if e.later {
		now = now.Add(24 * time.Hour)
	}
	point := func(t time.Time, v int64) string {
		return fmt.Sprintf(`{"timeStamp":%q,"average":%d}`, t.Format(time.RFC3339), v)
	}
	switch {
	case strings.HasSuffix(p, "/providers/microsoft.insights/metrics"):
		q := r.URL.Query()
		switch {
		case strings.Contains(q.Get("$filter"), "GetBlob"):
			rd := e.reads[acct]
			fmt.Fprintf(w, `{"value":[{"name":{"value":"Transactions"},"timeseries":[{"data":[{"timeStamp":%q,"total":%d}]}]},{"name":{"value":"Egress"},"timeseries":[{"data":[{"timeStamp":%q,"total":%d}]}]}]}`,
				now.Format(time.RFC3339), rd[0], now.Format(time.RFC3339), rd[1])
		case q.Get("metricnames") == "BlobCapacity" && q.Get("interval") == "P1D":
			h := e.hist[acct]
			fmt.Fprintf(w, `{"value":[{"name":{"value":"BlobCapacity"},"timeseries":[{"data":[%s,%s]}]}]}`, point(now.AddDate(0, 0, -30), h[0]), point(now, h[1]))
		case q.Get("metricnames") == "ContainerCount":
			fmt.Fprintf(w, `{"value":[{"name":{"value":"ContainerCount"},"timeseries":[{"data":[%s]}]}]}`, point(now, 2))
		default:
			var series []string
			for tier, b := range e.cap[acct] {
				bt := "BlockBlob"
				if tier == "" {
					bt = "PageBlob"
					b = e.pageBlob[acct]
				}
				series = append(series, fmt.Sprintf(`{"metadatavalues":[{"name":{"value":"tier"},"value":%q},{"name":{"value":"blobtype"},"value":%q}],"data":[%s]}`, tier, bt, point(now, b)))
			}
			counts := ""
			if n := e.blobs[acct]; n > 0 {
				counts = fmt.Sprintf(`{"metadatavalues":[{"name":{"value":"tier"},"value":"Hot"},{"name":{"value":"blobtype"},"value":"BlockBlob"}],"data":[%s]}`, point(now, n))
			}
			fmt.Fprintf(w, `{"value":[{"name":{"value":"BlobCapacity"},"timeseries":[%s]},{"name":{"value":"BlobCount"},"timeseries":[%s]}]}`, strings.Join(series, ","), counts)
		}
	case strings.HasSuffix(p, "/blobServices/default"):
		fmt.Fprint(w, e.svc[acct])
	case strings.HasSuffix(p, "/managementPolicies/default"):
		if e.policy[acct] == "" {
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"code":"ManagementPolicyNotFound","message":"none"}}`))
			return
		}
		fmt.Fprintf(w, `{"properties":{"policy":%s}}`, e.policy[acct])
	default:
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"NotFound","message":"not in this fake"}}`))
	}
}

func svcJSON(versioning bool, days int) string {
	return fmt.Sprintf(`{"properties":{"deleteRetentionPolicy":{"enabled":%v,"days":%d},"isVersioningEnabled":%v}}`, days > 0, days, versioning)
}

func estateSetup(t *testing.T) (*app, []accountInfo) {
	a, accts, _ := estateSetupFake(t)
	return a, accts
}

func estateSetupFake(t *testing.T) (*app, []accountInfo, *estateFake) {
	t.Helper()
	fake := &estateFake{
		// 30 days of reads: big's would cost $2 a month from Cool, vers's more than moving saves.
		reads: map[string][2]int64{"big": {2_000_000, 100 * gib}, "vers": {1_000_000, 500 * gib}},
		cap: map[string]map[string]int64{
			"big":   {"Hot": 900 * gib, "Cool": 100 * gib},
			"vers":  {"Hot": 50 * gib, "": 10 * gib},
			"empty": {},
		},
		pageBlob: map[string]int64{"vers": 10 * gib},
		hist:     map[string][2]int64{"big": {800 * gib, 1000 * gib}, "vers": {60 * gib, 60 * gib}, "empty": {0, 0}},
		svc:      map[string]string{"big": svcJSON(false, 7), "vers": svcJSON(true, 7), "empty": svcJSON(false, 0)},
		policy: map[string]string{"big": "", "vers": `{"rules":[{"enabled":true,"name":"cool","type":"Lifecycle","definition":{"actions":{"baseBlob":{"tierToCool":{"daysAfterModificationGreaterThan":30}}}}},` +
			`{"enabled":false,"name":"old","type":"Lifecycle","definition":{"actions":{"version":{"delete":{"daysAfterCreationGreaterThan":30}}}}}]}`, "empty": ""},
	}
	srv := httptest.NewTLSServer(fake)
	t.Cleanup(srv.Close)
	b, tr := armBase, armTransport
	t.Cleanup(func() { armBase, armTransport = b, tr })
	armBase, armTransport = srv.URL, srv.Client()
	// Prices, as fetchPrices keeps them: no call to the price service.
	pt := &priceTable{Currency: "USD", Region: "southafricanorth", Redundancy: "LRS", PageGB: 0.06,
		PerGB: [nTiers]float64{0.02, 0.02, 0.01, 0.004, 0.002, 0}, HotBands: []priceBand{{0, 0.02}, {51200, 0.019}},
		Write10k: [nTiers]float64{0.05, 0.05, 0.1, 0.18, 0.1}, Read10k: [nTiers]float64{0.005, 0.005, 0.01, 0.1, 5},
		Retrieval: [nTiers]float64{0, 0, 0.01, 0.03, 0.02}}
	key := strings.Join([]string{"southafricanorth", productOf("StorageV2", false, "LRS"), "LRS", "USD"}, "|")
	priceCache.Store(key, pt)
	t.Cleanup(func() { priceCache.Delete(key) })
	var accts []accountInfo
	for _, n := range []string{"big", "vers", "empty"} {
		accts = append(accts, accountInfo{ID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.Storage/storageAccounts/" + n,
			Name: n, Location: "southafricanorth", Kind: "StorageV2", SKU: "Standard_LRS", Subscription: "s", SubName: "Sub one"})
	}
	a := newApp(&config{}, 4, 1000, 1000)
	a.cred, a.arm, a.accounts = &fakeCred{}, newARM(&fakeCred{}), accts
	return a, accts, fake
}

// saveScanOf saves a scan of blobs as the newest scan of the whole account name.
func saveScanOf(t *testing.T, name string, blobs []*fakeBlob) {
	t.Helper()
	x := newCmpFake(t, map[string][]*fakeBlob{"c": blobs})
	x.now = time.Now().Add(-time.Hour)
	res := x.scan("")
	res.scope, res.account = name, name
	if err := saveScan(res); err != nil {
		t.Fatal(err)
	}
}

// A saved scan gives the account's saving: Hot data unchanged 90 days or more,
// priced at Hot minus Cool.
func TestEstateSavingFromScan(t *testing.T) {
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	a, accts := estateSetup(t)
	measure := func(i int) *estateSaving {
		return a.measureAccount(context.Background(), a.armFor(accts[i].ID, ""), &accts[i], "USD").Saving
	}
	old, recent := time.Now().AddDate(0, 0, -200), time.Now().AddDate(0, 0, -10)
	if v := measure(1); v != nil {
		t.Errorf("an account never scanned has no saving: %+v", v)
	}
	// Without last access times, a month of reads counts as if all came from the
	// moved data: 100 GiB retrieved ($1) and 2M reads at $0.005 more per 10,000 ($1).
	saveScanOf(t, "big", []*fakeBlob{blob("old/a", 300*gib, old), blob("old/b", 100*gib, old), blob("new/c", 50*gib, recent)})
	m := measure(0)
	if m == nil || m.HotOld != 400*gib || m.ByAccess || math.Abs(m.Storage-4) > 1e-9 || math.Abs(m.Reads-2) > 1e-9 || math.Abs(m.Monthly-2) > 1e-9 ||
		m.Read == nil || m.Read.Ops != 2_000_000 || m.Blobs != 2 || m.Scanned == "" {
		t.Fatalf("saving: %+v", m)
	}
	// Reads that would cost more than moving saves: nothing to claim.
	saveScanOf(t, "vers", []*fakeBlob{blob("old/a", 50*gib, old)})
	if v := measure(1); v == nil || math.Abs(v.Storage-0.5) > 1e-9 || v.Monthly >= 0.01 {
		t.Errorf("reads outweigh it: %+v", v)
	}
	// With last access times, data read lately isn't counted, and what's left
	// wasn't read: no reads to charge.
	readLately, readLongAgo := blob("old/a", 300*gib, old), blob("old/b", 100*gib, old)
	readLately.accessed, readLongAgo.accessed = time.Now().AddDate(0, 0, -5), time.Now().AddDate(0, 0, -150)
	saveScanOf(t, "empty", []*fakeBlob{readLately, readLongAgo})
	if v := measure(2); v == nil || !v.ByAccess || v.HotOld != 100*gib || v.Read != nil || math.Abs(v.Monthly-1) > 1e-9 {
		t.Errorf("by last read: %+v", v)
	}
}

// A change records the account just before it; later, the result compares that
// with Azure Monitor's newer figure.
func TestActionResult(t *testing.T) {
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	t.Setenv("WASTEGATE_ACTIONS_DIR", t.TempDir())
	a, accts, fake := estateSetupFake(t)
	b := a.baselineOf(&connection{Info: &accts[0]})
	if b == nil || b.Bytes != 1000*gib || math.Abs(b.Monthly-19) > 1e-9 {
		t.Fatalf("baseline: %+v", b)
	}
	rec := a.actions.begin(action{Kind: "lifecycle", Title: "rule", Account: "big", AccountID: accts[0].ID, Baseline: b})
	rec.record(change{Cont: "big", Kind: "policy"})
	rec.finish(nil, jobEnd{})
	id := rec.id()
	result := func() map[string]any {
		w := httptest.NewRecorder()
		a.apiActionResult(w, httptest.NewRequest("GET", "/api/actions/result?id="+id, nil))
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	if r := result(); r["pending"] != true {
		t.Errorf("before Monitor publishes again: %v", r)
	}
	fake.cap["big"] = map[string]int64{"Hot": 600 * gib, "Cool": 400 * gib}
	fake.later = true
	r := result()
	now, _ := r["now"].(map[string]any)
	if r["pending"] != false || now == nil || math.Abs(now["monthly"].(float64)-16) > 1e-9 {
		t.Errorf("after: %v", r)
	}
}

func TestEstateMeasures(t *testing.T) {
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	a, accts := estateSetup(t)
	ctx := context.Background()
	got := map[string]*estateAccount{}
	for _, info := range accts {
		info := info
		got[info.Name] = a.measureAccount(ctx, a.armFor(info.ID, ""), &info, "USD")
	}
	big, vers, empty := got["big"], got["vers"], got["empty"]
	if big.Bytes != 1000*gib || big.Tiers[1] != 900*gib || big.Tiers[2] != 100*gib || big.Errors != nil {
		t.Errorf("big: %+v", big)
	}
	if big.Growth == nil || big.Growth.From != 800*gib || big.Growth.To != 1000*gib || big.Growth.Days != 30 {
		t.Errorf("growth: %+v", big.Growth)
	}
	if big.Rules == nil || big.Rules.Count != 0 || big.Svc == nil || big.Svc.Versioning {
		t.Errorf("big's rules and settings: %+v %+v", big.Rules, big.Svc)
	}
	// 900 GiB Hot at 0.02, 100 GiB Cool at 0.01: the Hot bands start above 50 TiB.
	if want := 900*0.02 + 100*0.01; big.Cost == nil || math.Abs(big.Cost.Monthly-want) > 1e-9 {
		t.Errorf("big's price: %+v, want %v", big.Cost, want)
	}
	// Page blobs are priced on their own meter; a disabled rule doesn't count.
	if want := 50*0.02 + 10*0.06; vers.Cost == nil || math.Abs(vers.Cost.Monthly-want) > 1e-9 {
		t.Errorf("vers's price: %+v, want %v", vers.Cost, want)
	}
	if vers.Rules == nil || vers.Rules.Count != 1 || !vers.Rules.Tiering || vers.Rules.VersionCleanup || vers.Svc == nil || !vers.Svc.Versioning {
		t.Errorf("vers's rules and settings: %+v %+v", vers.Rules, vers.Svc)
	}
	if empty.Bytes != 0 || empty.Cost == nil || empty.Cost.Monthly != 0 {
		t.Errorf("empty: %+v", empty)
	}
	// Above the first band, Hot is priced band by band.
	pt := &priceTable{PerGB: [nTiers]float64{0.02, 0.02}, HotBands: []priceBand{{0, 0.02}, {51200, 0.019}}}
	c := &monitorCapacity{Tiers: [nTiers]int64{0, 100 * 1024 * gib}}
	if want := 51200*0.02 + (102400-51200)*0.019; math.Abs(monthlyListCost(pt, c)-want) > 1e-6 {
		t.Errorf("banded: %v, want %v", monthlyListCost(pt, c), want)
	}
}

// The page: four figures, what to look at first, and the accounts by price.
func TestUIEstate(t *testing.T) {
	t.Setenv("WASTEGATE_SCANS_DIR", t.TempDir())
	_, accts := estateSetup(t)
	old := time.Now().AddDate(0, 0, -200)
	saveScanOf(t, "big", []*fakeBlob{blob("old/a", 300*gib, old), blob("old/b", 100*gib, old)})
	saveScanOf(t, "vers", []*fakeBlob{blob("old/a", 50*gib, old)})
	f := newFake(map[string][]*fakeBlob{"c": {blob("a.bin", 1, time.Now())}})
	u := startUI(t, f)
	blobSrv := httptest.NewServer(newFake(map[string][]*fakeBlob{"c": {blob("old/a", 1, old)}}))
	t.Cleanup(blobSrv.Close)
	for i := range accts { // their data, if anything asks, is a fake's: nothing reaches Azure
		accts[i].BlobEndpoint = blobSrv.URL + "/" + accts[i].Name + "/"
	}
	ap := u.ac.a
	ap.mu.Lock()
	ap.cred, ap.arm, ap.accounts, ap.accountsAt = &fakeCred{}, newARM(&fakeCred{}), accts, time.Now()
	ap.spec = authSpec{Method: "cli"} // the Overview is for a Microsoft Entra sign-in
	ap.mu.Unlock()
	u.do(chromedp.Navigate(u.ac.base+"/?t="+ap.token), chromedp.WaitVisible(chromedp.CSS("#tabs")))
	u.eval(`(() => { document.querySelector("#acctBtn").click(); return true; })()`)
	u.click(`#pickSrc [data-s="estate"]`)
	u.do(chromedp.WaitVisible(chromedp.CSS(".est-rows")))
	for i := 0; i < 200; i++ { // until every account is measured
		if n, _ := u.eval(`document.querySelectorAll(".est-rows tbody tr").length`).(float64); n == 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	tiles := u.text(".est-tiles")
	for _, want := range []string{"Stored\n1.04 TiB", "in 3 accounts", "$20.60 / month", "Last 30 days\n+200 GiB", "+23%", "Could save\n$2.00 / month", "net of reads · 2 of 3 accounts scanned"} {
		if !strings.Contains(tiles, want) {
			t.Errorf("tiles lack %q:\n%s", want, tiles)
		}
	}
	look := u.text(".est-look")
	for _, want := range []string{"Savings found in 1 account", "400 GiB to move", "Reads could outweigh the saving in 1 account", "$0.50 on storage", "1 account with no lifecycle rule", "1 account keeps every old version", "1 account grew more than 10% in a month", "1 account holds no data"} {
		if !strings.Contains(look, want) {
			t.Errorf("findings lack %q:\n%s", want, look)
		}
	}
	order := u.eval(`[...document.querySelectorAll(".est-rows tbody tr td:first-child b")].map(b => b.textContent).join(",")`)
	if order != "big,vers,empty" {
		t.Errorf("by price: %v", order)
	}
	// A finding narrows the table to its accounts.
	u.click(`[data-find="versions"]`)
	if order := u.eval(`[...document.querySelectorAll(".est-rows tbody tr td:first-child b")].map(b => b.textContent).join(",")`); order != "vers" {
		t.Errorf("filtered: %v", order)
	}
	u.click(`[data-find="versions"]`) // again: back to every account
	if n := u.eval(`document.querySelectorAll(".est-rows [data-scan]").length`); n != float64(1) {
		t.Errorf("Scan offered on the account never scanned: %v", n)
	}
	if n := u.eval(`[...document.querySelectorAll(".est-rows td")].filter(td => td.textContent.trim() === "unclear").length`); n != float64(1) {
		t.Errorf("unclear where reads outweigh it: %v", n)
	}
	// Fix…: the account opens from its saved scan, with the rule ready in the builder.
	u.press(`.est-rows [data-fix]`)
	u.do(chromedp.WaitVisible(chromedp.CSS(`[data-name="0"]`)))
	name := u.eval(`document.querySelector('[data-name="0"]').value`)
	days := u.eval(`document.querySelector('[data-d="0:cool"]').value`)
	if name != "coolDown" || days != "90" || u.eval(`document.querySelector('#tabs [data-tab="insights"].on') !== null`) != true {
		t.Errorf("the rule waiting: %v, %v days", name, days)
	}
	// The preview charges reads: last access isn't tracked here, so a month of
	// them counts as if all came from what moves.
	u.do(chromedp.WaitVisible(chromedp.CSS(`#lcSim tr.total`)))
	sim := u.text("#lcSim")
	for _, want := range []string{"−$4.00/mo", "Reads, at most\t\t\t+$2.00/mo", "In all\t\t\t−$2.00 / month", "Which data is read isn't known"} {
		if !strings.Contains(sim, want) {
			t.Errorf("preview lacks %q:\n%s", want, sim)
		}
	}
	u.closeTop()
	card := u.text("#card-cool")
	for _, want := range []string{"400 GiB · saves $2.00 / month at the last 30 days' reads", "Storage, Hot → Cool\t−$4.00 / month", "Reads, at most", "2,000,000 reads of 100 GiB in 30 days", "+$2.00 / month", "Last access tracking is off"} {
		if !strings.Contains(card, want) {
			t.Errorf("cool-down card lacks %q:\n%s", want, card)
		}
	}
}
