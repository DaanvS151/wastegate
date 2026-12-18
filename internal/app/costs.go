package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
)

// Billed costs from Azure Cost Management: what an account actually cost, by
// meter. List prices only estimate storage; the bill also has operations,
// data transfer, Microsoft Defender and more, often more than storage itself.
//
// Cost Management throttles by query units, per tenant and user, and its data
// updates only a few times a day. So Wastegate asks as little as it can:
//   - one query per account, for last month and this month together;
//   - kept on disk for costTTL, across restarts, and shared by concurrent callers;
//   - never retried automatically: when Cost Management says to wait, nothing
//     is sent to that directory until then, and the last known figures are
//     shown with their time. Its limits are per directory, so one directory's
//     wait doesn't hold up another's. Waiting again doubles the wait, up to an hour.

const costTTL = 6 * time.Hour

type costRow struct {
	Category string  `json:"category"` // the meter's sub-category, e.g. "Blob Storage"
	Meter    string  `json:"meter"`    // e.g. "Hot LRS Data Stored"
	Unit     string  `json:"unit"`     // e.g. "1 GB/Month", "10K"
	Quantity float64 `json:"quantity"`
	Cost     float64 `json:"cost"`
}

type costPeriod struct {
	From     string    `json:"from"` // dates, inclusive
	To       string    `json:"to"`
	Currency string    `json:"currency"`
	Total    float64   `json:"total"`
	Rows     []costRow `json:"rows"`
}

type costReport struct {
	LastMonth   *costPeriod `json:"lastMonth,omitempty"`
	MonthToDate *costPeriod `json:"monthToDate,omitempty"`
	Error       string      `json:"error,omitempty"`
	Fetched     string      `json:"fetched"`           // when these figures came from Cost Management
	Stale       bool        `json:"stale,omitempty"`   // older figures, shown while Cost Management is busy
	RetryAt     string      `json:"retryAt,omitempty"` // when Cost Management said to ask again
}

// resourceGroupOf returns the resource group scope of a resource ID: Cost
// Management queries a group and filters it to the one resource.
func resourceGroupOf(id string) (string, error) {
	l := strings.ToLower(id)
	i := strings.Index(l, "/providers/")
	if !strings.HasPrefix(l, "/subscriptions/") || i < 0 || !strings.Contains(l[:i], "/resourcegroups/") {
		return "", fmt.Errorf("not a resource ID: %s", id)
	}
	return id[:i], nil
}

// newCostClient talks to Resource Manager without automatic retries: retrying
// a throttled Cost Management query only spends more of the same quota.
func newCostClient(cred azcore.TokenCredential) *armClient {
	auth := runtime.NewBearerTokenPolicy(cred, []string{armScope}, nil)
	return &armClient{pl: runtime.NewPipeline("wastegate", version, runtime.PipelineOptions{PerRetry: []policy.Policy{auth}},
		&azcore.ClientOptions{Telemetry: policy.TelemetryOptions{ApplicationID: "wastegate/" + version}, Transport: armTransport,
			Retry: policy.RetryOptions{MaxRetries: -1}})}
}

// maxCostPages bounds how many pages one cost query may take. A storage
// account's meters fit on the first; a total is never shown from part of them.
const maxCostPages = 50

// queryCosts asks once for a resource's cost by month, from the first of last
// month to now, and splits the answer into the two months. An answer on more
// than one page is read to its last page: a total from part of the rows would
// look complete and be wrong, so any page that fails fails the whole.
func (a *armClient) queryCosts(ctx context.Context, id string, now time.Time) (*costReport, error) {
	rg, err := resourceGroupOf(id)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	prev := first.AddDate(0, -1, 0)
	body := map[string]any{
		"type":       "ActualCost",
		"timeframe":  "Custom",
		"timePeriod": map[string]string{"from": prev.Format("2006-01-02") + "T00:00:00Z", "to": now.Format("2006-01-02") + "T23:59:59Z"},
		"dataset": map[string]any{
			"granularity": "Monthly",
			"aggregation": map[string]any{
				"cost": map[string]string{"name": "Cost", "function": "Sum"},
				"qty":  map[string]string{"name": "UsageQuantity", "function": "Sum"},
			},
			"grouping": []map[string]string{
				{"type": "Dimension", "name": "MeterSubCategory"},
				{"type": "Dimension", "name": "Meter"},
				{"type": "Dimension", "name": "UnitOfMeasure"},
			},
			"filter": map[string]any{"dimensions": map[string]any{"name": "ResourceId", "operator": "In", "values": []string{strings.ToLower(id)}}},
		},
	}
	col := map[string]int{}
	var rows [][]any
	u := armBase + rg + "/providers/Microsoft.CostManagement/query?api-version=2023-11-01"
	for page := 0; u != ""; page++ {
		if page == maxCostPages {
			return nil, fmt.Errorf("Cost Management's answer ran past %d pages, so no total is shown rather than part of one", maxCostPages)
		}
		var r struct {
			Properties struct {
				NextLink string                  `json:"nextLink"`
				Columns  []struct{ Name string } `json:"columns"`
				Rows     [][]any                 `json:"rows"`
			} `json:"properties"`
		}
		// A next page is asked for with the same query.
		if err := a.call(ctx, http.MethodPost, u, body, &r); err != nil {
			return nil, err
		}
		if page == 0 {
			for i, c := range r.Properties.Columns {
				col[c.Name] = i
			}
		}
		rows = append(rows, r.Properties.Rows...)
		var err error
		if u, err = nextARM(r.Properties.NextLink); err != nil {
			return nil, err
		}
	}
	str := func(row []any, name string) string {
		if i, ok := col[name]; ok && i < len(row) {
			s, _ := row[i].(string)
			return s
		}
		return ""
	}
	num := func(row []any, name string) float64 {
		if i, ok := col[name]; ok && i < len(row) {
			f, _ := row[i].(float64)
			return f
		}
		return 0
	}
	// The month of a row: BillingMonth ("2026-11-01T00:00:00") or UsageDate (20261101).
	monthOf := func(row []any) (time.Time, bool) {
		if s := str(row, "BillingMonth"); len(s) >= 7 {
			t, err := time.Parse("2006-01", s[:7])
			return t, err == nil
		}
		if d := int(num(row, "UsageDate")); d > 0 {
			return time.Date(d/10000, time.Month(d/100%100), 1, 0, 0, 0, 0, time.UTC), true
		}
		return time.Time{}, false
	}
	rep := &costReport{
		LastMonth:   &costPeriod{From: prev.Format("2006-01-02"), To: first.AddDate(0, 0, -1).Format("2006-01-02"), Rows: []costRow{}},
		MonthToDate: &costPeriod{From: first.Format("2006-01-02"), To: now.Format("2006-01-02"), Rows: []costRow{}},
		Fetched:     now.Format(time.RFC3339),
	}
	for _, row := range rows {
		m, ok := monthOf(row)
		if !ok {
			return nil, errors.New("Cost Management's answer had no month column")
		}
		p := rep.LastMonth
		if !m.Before(first) {
			p = rep.MonthToDate
		}
		cr := costRow{Category: str(row, "MeterSubCategory"), Meter: str(row, "Meter"), Unit: str(row, "UnitOfMeasure"), Quantity: num(row, "UsageQuantity"), Cost: num(row, "Cost")}
		if c := str(row, "Currency"); c != "" {
			p.Currency = c
		}
		p.Total += cr.Cost
		p.Rows = append(p.Rows, cr)
	}
	if rep.MonthToDate.Currency == "" {
		rep.MonthToDate.Currency = rep.LastMonth.Currency
	}
	return rep, nil
}

// costService keeps billed costs: on disk for costTTL, one query at a time per
// account, and nothing to a directory while Cost Management has asked it to wait.
type costService struct {
	mu       sync.Mutex
	path     string // "" keeps figures in memory only
	cache    map[string]costEntry
	inflight map[string]*costCall
	waits    map[string]costWait // per directory ("" for the signed-in one)
	loaded   bool
}

// costWait is how long Cost Management asked a directory to wait, and how
// many times in a row it has: each time doubles the wait, up to an hour.
type costWait struct {
	until  time.Time
	streak int
}

type costEntry struct {
	Report *costReport `json:"report"`
	At     time.Time   `json:"at"`
	Month  string      `json:"month"` // the month the figures were asked in: a new month asks again
	Failed bool        `json:"failed,omitempty"`
}

type costCall struct {
	done chan struct{}
	r    *costReport
}

func newCostService(path string) *costService {
	return &costService{path: path, cache: map[string]costEntry{}, inflight: map[string]*costCall{}, waits: map[string]costWait{}}
}

func (s *costService) load() {
	if s.loaded || s.path == "" {
		s.loaded = true
		return
	}
	s.loaded = true
	if b, err := os.ReadFile(s.path); err == nil {
		json.Unmarshal(b, &s.cache)
		if s.cache == nil {
			s.cache = map[string]costEntry{}
		}
	}
}

func (s *costService) save() {
	if s.path == "" {
		return
	}
	keep := map[string]costEntry{}
	for k, e := range s.cache {
		if !e.Failed && time.Since(e.At) < 7*24*time.Hour {
			keep[k] = e
		}
	}
	if b, err := json.Marshal(keep); err == nil {
		os.MkdirAll(filepath.Dir(s.path), 0o755)
		tmp := s.path + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			os.Rename(tmp, s.path)
		}
	}
}

// get returns an account's billed costs, asking Cost Management only when the
// kept figures are older than costTTL, and never while it has asked the
// account's directory (dir, "" for the signed-in one) to wait.
func (s *costService) get(ctx context.Context, client *armClient, id, dir string, now time.Time) *costReport {
	dir = strings.ToLower(dir)
	month := now.UTC().Format("2006-01")
	s.mu.Lock()
	s.load()
	e, have := s.cache[id]
	have = have && e.Month == month
	ttl := costTTL
	if e.Failed {
		ttl = time.Hour // a refusal (no permission) isn't asked again for an hour
	}
	if have && now.Sub(e.At) < ttl {
		s.mu.Unlock()
		return e.Report
	}
	if now.Before(s.waits[dir].until) {
		r := s.waitReport(e, have, s.waits[dir].until)
		s.mu.Unlock()
		return r
	}
	if c, ok := s.inflight[id]; ok { // someone is asking already: wait for that answer
		s.mu.Unlock()
		select {
		case <-c.done:
			return c.r
		case <-ctx.Done():
			return &costReport{Error: "Stopped waiting for Cost Management."}
		}
	}
	c := &costCall{done: make(chan struct{})}
	s.inflight[id] = c
	s.mu.Unlock()

	rep, err := client.queryCosts(ctx, id, now)

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, id)
	switch {
	case err == nil:
		s.cache[id] = costEntry{Report: rep, At: now, Month: month}
		delete(s.waits, dir)
		s.save()
	case statusOf(err) == 429:
		w := s.waits[dir]
		w.streak++
		d := max(retryAfter(err), time.Minute<<min(w.streak-1, 6))
		w.until = now.Add(min(d, time.Hour))
		s.waits[dir] = w
		rep = s.waitReport(e, have, w.until)
	default:
		rep = &costReport{Error: costError(err), Fetched: now.UTC().Format(time.RFC3339)}
		s.cache[id] = costEntry{Report: rep, At: now, Month: month, Failed: true}
	}
	c.r = rep
	close(c.done)
	return rep
}

// waitReport is what to show while Cost Management has asked to wait: the last
// figures if there are any, and when it can be asked again.
func (s *costService) waitReport(e costEntry, have bool, until time.Time) *costReport {
	msg := "Azure Cost Management is busy and asked Wastegate to wait. It asks again at " + until.Local().Format("15:04") + "."
	if have && !e.Failed && e.Report != nil {
		r := *e.Report
		r.Stale, r.RetryAt, r.Error = true, until.UTC().Format(time.RFC3339), msg
		return &r
	}
	return &costReport{Error: msg, RetryAt: until.UTC().Format(time.RFC3339)}
}

// retryAfter reads how long Cost Management asked to wait, from whichever of
// its limits said so (query units, scope, directory, client, client type...)
// or Retry-After; at least a minute.
func retryAfter(err error) time.Duration {
	d := time.Minute
	var re *azcore.ResponseError
	if errors.As(err, &re) && re.RawResponse != nil {
		for k, v := range re.RawResponse.Header {
			k = strings.ToLower(k)
			if k != "retry-after" && !(strings.HasPrefix(k, "x-ms-ratelimit-microsoft.costmanagement-") && strings.HasSuffix(k, "-retry-after")) {
				continue
			}
			for _, s := range v {
				if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && time.Duration(n)*time.Second > d {
					d = time.Duration(n) * time.Second
				}
			}
		}
	}
	return min(d, time.Hour)
}

func costError(err error) string {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		switch re.StatusCode {
		case 401, 403:
			return "Your sign-in can't read costs for this subscription. Cost Management Reader (or Reader) on the subscription or resource group allows it."
		case 429:
			return "Azure Cost Management is busy (too many requests)."
		}
	}
	return shortErr(err)
}
