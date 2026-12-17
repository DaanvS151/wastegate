package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The estate: every storage account the sign-in can see, summed up without a
// scan, from what Azure already keeps: Azure Monitor's capacity by tier and its
// 30-day history, the blob service's protection settings, the lifecycle policy,
// and list prices. Each account's answer is cached like Azure Monitor's, so a
// second look costs nothing.

type estateAccount struct {
	ID      string            `json:"id"`
	Bytes   int64             `json:"bytes"`  // what Azure Monitor bills: hidden data included
	Blobs   int64             `json:"blobs"`  //
	Tiers   [nTiers]int64     `json:"tiers"`  // bytes by access tier (listing.TierCode order)
	At      string            `json:"at"`     // Monitor's latest data point
	Growth  *estateGrowth     `json:"growth"` // over 30 days, nil when Monitor has no history
	Svc     *blobServiceInfo  `json:"svc"`
	Rules   *estateRules      `json:"rules"`
	Cost    *estateCost       `json:"cost"`
	Scanned string            `json:"scanned,omitempty"` // when the whole account was last scanned on this PC
	Saving  *estateSaving     `json:"saving,omitempty"`  // from that scan: what moving old Hot data to Cool saves
	Errors  map[string]string `json:"errors,omitempty"`  // what couldn't be read, and why
}

type estateGrowth struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
	Days int   `json:"days"`
}

type estateRules struct {
	Count          int  `json:"count"`          // enabled rules
	VersionCleanup bool `json:"versionCleanup"` // a rule deletes previous versions
	Tiering        bool `json:"tiering"`        // a rule moves current blobs to a cooler tier
	Deletes        bool `json:"deletes"`        // a rule deletes current blobs
}

// estateSaving is what moving old Hot data to Cool saves, from the account's
// newest complete saved scan: Hot data not used for 90 days or more when it was
// scanned. Cool stores for less but charges more per read, so the saving is net
// of reads. Where the scan saw last access times, the data counted wasn't read in
// those 90 days and reads aren't charged. Otherwise which data is read isn't
// known, and the account's last 30 days of reads are charged as if every one
// came from the moved data: the worst case, so a saving shown is one at least.
type estateSaving struct {
	Monthly  float64    `json:"monthly"` // net, a month; under 0.01 when reads could cost as much
	Storage  float64    `json:"storage"` // storage saved, a month
	Reads    float64    `json:"reads"`   // what the reads could cost in Cool, a month, at most
	Read     *readStats `json:"read,omitempty"`
	ReadErr  string     `json:"readErr,omitempty"` // reads couldn't be read: net unknown
	ByAccess bool       `json:"byAccess"`          // aged by last read
	Once     float64    `json:"once"`              // the tier changes, once (blob count estimated from the scan)
	HotOld   int64      `json:"hotOld"`
	Blobs    int64      `json:"blobs"` // estimated
	Scanned  string     `json:"scanned"`
	Currency string     `json:"currency"`
}

type estateCost struct {
	Monthly  float64 `json:"monthly"`
	Currency string  `json:"currency"`
}

// apiEstateAccount measures one account: GET /api/estate/account?id=…
func (a *app) apiEstateAccount(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	info := a.accountByID(id)
	if info == nil {
		fail(w, 404, errors.New("not in the account list"))
		return
	}
	arm := a.armFor(info.ID, info.Tenant)
	if arm == nil {
		fail(w, 400, errors.New("the overview needs a Microsoft Entra ID sign-in"))
		return
	}
	currency := firstNonEmpty(a.cfg.settings().Currency, "USD")
	// A new saved scan changes the saving: it's part of the key.
	stamp := ""
	if list := savedFor(info.Name); len(list) > 0 {
		stamp = list[0].Stamp
	}
	data, err := a.monitorCache().get("estate2|"+currency+"|"+info.ID+"|"+stamp, monitorTTL, r.URL.Query().Get("fresh") != "", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return a.measureAccount(ctx, arm, info, currency), nil
	})
	if err != nil {
		fail(w, 502, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func (a *app) accountByID(id string) *accountInfo {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for i := range a.accounts {
		if strings.EqualFold(a.accounts[i].ID, id) {
			acc := a.accounts[i]
			return &acc
		}
	}
	return nil
}

// measureAccount reads the parts at once; a part that fails is noted, not fatal.
func (a *app) measureAccount(ctx context.Context, arm *armClient, info *accountInfo, currency string) *estateAccount {
	out := &estateAccount{ID: info.ID, Errors: map[string]string{}}
	var mu sync.Mutex
	note := func(part string, err error) {
		mu.Lock()
		out.Errors[part] = shortErr(err)
		mu.Unlock()
	}
	var capa *monitorCapacity
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { // size by tier: shared with the picker's cache
		defer wg.Done()
		data, err := a.monitorCache().get("capacity|"+info.ID, monitorTTL, false, func() (any, error) { return arm.capacity(ctx, info.ID) })
		if err == nil {
			var c monitorCapacity
			if err = json.Unmarshal(data, &c); err == nil {
				capa = &c
			}
		}
		if err != nil {
			note("capacity", err)
		}
	}()
	go func() { // 30 days of capacity: shared with What changed
		defer wg.Done()
		data, err := a.monitorCache().get("history|"+info.ID, monitorTTL, false, func() (any, error) {
			pts, err := arm.capacityHistory(ctx, info.ID, 30)
			if err != nil {
				return nil, err
			}
			return map[string]any{"points": pts}, nil
		})
		if err != nil {
			note("history", err)
			return
		}
		var h struct {
			Points []capPoint `json:"points"`
		}
		if json.Unmarshal(data, &h) == nil && len(h.Points) >= 2 {
			first, last := h.Points[0], h.Points[len(h.Points)-1]
			t0, e0 := time.Parse(time.RFC3339, first.Time)
			t1, e1 := time.Parse(time.RFC3339, last.Time)
			days := 30
			if e0 == nil && e1 == nil {
				days = max(1, int(t1.Sub(t0).Hours()/24+0.5))
			}
			mu.Lock()
			out.Growth = &estateGrowth{From: first.Bytes, To: last.Bytes, Days: days}
			mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		svc, err := arm.blobService(ctx, info.ID)
		if err != nil {
			note("settings", err)
			return
		}
		mu.Lock()
		out.Svc = svc
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		pol, _, err := arm.lifecyclePolicyState(ctx, info.ID)
		if err != nil {
			note("rules", err)
			return
		}
		rules := rulesOf(pol)
		mu.Lock()
		out.Rules = rules
		mu.Unlock()
	}()
	wg.Wait()
	if capa != nil {
		out.Bytes, out.Blobs, out.Tiers, out.At = capa.Bytes, capa.Blobs, capa.Tiers, capa.At
		if pt, err := fetchPrices(ctx, info.Location, info.Kind, firstNonEmpty(info.SKU, "Standard_LRS"), info.HNS, currency); err != nil {
			note("prices", err)
		} else {
			out.Cost = &estateCost{Monthly: monthlyListCost(pt, capa), Currency: pt.Currency}
			if s := savingFromScan(info.Name, pt, capa.Tiers[1]); s != nil {
				if !s.ByAccess && s.Storage >= 0.01 { // reads matter only where there's a saving to weigh them against
					rd, err := a.readsOf(ctx, info)
					s.withReads(pt, rd, err, info.HNS)
				}
				out.Saving = s
			}
		}
	}
	for _, m := range savedFor(info.Name) { // the newest scan of the whole account
		out.Scanned = m.Started.UTC().Format(time.RFC3339)
		break
	}
	if len(out.Errors) == 0 {
		out.Errors = nil
	}
	return out
}

// rulesOf reads what an account's lifecycle policy does.
func rulesOf(pol json.RawMessage) *estateRules {
	var p struct {
		Rules []struct {
			Enabled    *bool `json:"enabled"`
			Definition struct {
				Actions struct {
					BaseBlob map[string]json.RawMessage `json:"baseBlob"`
					Version  map[string]json.RawMessage `json:"version"`
				} `json:"actions"`
			} `json:"definition"`
		} `json:"rules"`
	}
	json.Unmarshal(pol, &p)
	r := &estateRules{}
	for _, rule := range p.Rules {
		if rule.Enabled != nil && !*rule.Enabled {
			continue
		}
		r.Count++
		if _, ok := rule.Definition.Actions.Version["delete"]; ok {
			r.VersionCleanup = true
		}
		for k := range rule.Definition.Actions.BaseBlob {
			switch {
			case strings.HasPrefix(k, "tierTo"):
				r.Tiering = true
			case k == "delete":
				r.Deletes = true
			}
		}
	}
	return r
}

// savingFromScan reads the newest complete saved scan of the whole account:
// Hot bytes not used for 90 days or more then (age buckets 2 and up), moved to
// Cool. Reads aren't charged yet (see withReads). Nil without such a scan, or
// where Cool has no price.
func savingFromScan(scope string, pt *priceTable, hotNow int64) *estateSaving {
	for _, m := range savedFor(scope) {
		if m.Errs > 0 {
			continue // a scan that missed folders undercounts
		}
		root, meta, err := loadSavedTree(scope, m.Stamp)
		if err != nil {
			return nil
		}
		var old int64
		for _, b := range root.total.hot[2:] {
			old += b
		}
		rate := tierRates(pt, hotNow)
		if rate[2] <= 0 || rate[1] <= rate[2] {
			return nil
		}
		var blobs int64
		if t := root.total; t.tiers[1] > 0 {
			blobs = int64(float64(old) / float64(t.tiers[1]) * float64(t.tierCount[1]))
		}
		storage := float64(old) / (1 << 30) * (rate[1] - rate[2])
		return &estateSaving{Monthly: storage, Storage: storage, ByAccess: meta.Access, HotOld: old, Blobs: blobs,
			Once: float64(blobs) / 10000 * pt.Write10k[2], Scanned: m.Started.UTC().Format(time.RFC3339), Currency: pt.Currency}
	}
	return nil
}

// readCost is what rd's reads would cost more if they came from tier `to`
// instead of Hot: retrieval per GB, and the dearer read operations. Data Lake
// bills a read operation per 4 MiB.
func readCost(pt *priceTable, to uint8, rd *readStats, hns bool) float64 {
	ops := float64(rd.Ops)
	if hns {
		ops = max(ops, float64(rd.Bytes)/(4<<20))
	}
	return float64(rd.Bytes)/(1<<30)*pt.Retrieval[to] + ops/10000*max(0, pt.Read10k[to]-pt.Read10k[1])
}

// withReads charges the saving with what the account's reads could cost in
// Cool, unless the scan aged the data by last read.
func (s *estateSaving) withReads(pt *priceTable, rd *readStats, err error, hns bool) {
	if s.ByAccess {
		return
	}
	if err != nil {
		s.ReadErr, s.Monthly = shortErr(err), 0
		return
	}
	s.Read, s.Reads = rd, readCost(pt, 2, rd, hns)
	s.Monthly = s.Storage - s.Reads
}

// tierRates is the price per GiB-month by tier, with Hot at its banded rate
// for hotBytes, as the Insights page prices it.
func tierRates(pt *priceTable, hotBytes int64) [nTiers]float64 {
	const gib = 1 << 30
	rate := pt.PerGB
	if hotGB := float64(hotBytes) / gib; len(pt.HotBands) > 1 && hotGB > 0 {
		cost := 0.0
		for i, b := range pt.HotBands {
			next := 1e18
			if i+1 < len(pt.HotBands) {
				next = pt.HotBands[i+1].FromGB
			}
			cost += max(0, min(hotGB, next)-b.FromGB) * b.Price
		}
		rate[1] = cost / hotGB
	}
	rate[5] = rate[0]
	return rate
}

// monthlyListCost prices what Azure Monitor counts, as the Insights page does:
// Hot by its price bands, page blobs on their own meter, the rest by tier.
func monthlyListCost(pt *priceTable, c *monitorCapacity) float64 {
	const gib = 1 << 30
	rate := tierRates(pt, c.Tiers[1])
	total := 0.0
	for t, b := range c.Tiers {
		if t != 0 {
			total += float64(b) / gib * rate[t]
			continue
		}
		page := int64(0)
		if pt.PageGB > 0 {
			page = min(b, c.Types["PageBlob"])
		}
		total += float64(page)/gib*pt.PageGB + float64(b-page)/gib*rate[0]
	}
	return total
}
