package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeCostManagement answers Cost Management queries by month, and counts them.
// throttle makes it answer 429 with a QPU retry-after, as the real one does.
type fakeCostManagement struct {
	calls    atomic.Int64
	throttle atomic.Bool
	forbid   atomic.Bool
	usage    bool // answer with UsageDate (yyyymmdd) instead of BillingMonth
}

func (f *fakeCostManagement) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	if !strings.HasSuffix(r.URL.Path, "/providers/Microsoft.CostManagement/query") || r.Header.Get("Authorization") != "Bearer fake-token" {
		http.Error(w, "unexpected", 400)
		return
	}
	if f.forbid.Load() {
		http.Error(w, `{"error":{"code":"AuthorizationFailed"}}`, 403)
		return
	}
	if f.throttle.Load() {
		w.Header().Set("x-ms-ratelimit-microsoft.costmanagement-qpu-retry-after", "120")
		http.Error(w, `{"error":{"code":"429","message":"Too many requests"}}`, 429)
		return
	}
	var q struct {
		Dataset struct{ Granularity string } `json:"dataset"`
	}
	json.NewDecoder(r.Body).Decode(&q)
	if q.Dataset.Granularity != "Monthly" {
		http.Error(w, "want monthly", 400)
		return
	}
	month := func(m string) any {
		if f.usage {
			return map[string]float64{"2026-11": 20261101, "2026-12": 20261201}[m]
		}
		return m + "-01T00:00:00"
	}
	dateCol := "BillingMonth"
	if f.usage {
		dateCol = "UsageDate"
	}
	json.NewEncoder(w).Encode(map[string]any{"properties": map[string]any{
		"columns": []map[string]string{{"name": "Cost"}, {"name": "UsageQuantity"}, {"name": dateCol}, {"name": "MeterSubCategory"}, {"name": "Meter"}, {"name": "UnitOfMeasure"}, {"name": "Currency"}},
		"rows": [][]any{
			{22.86, 1043.99, month("2026-11"), "General Block Blob v2", "Hot LRS Data Stored", "1 GB/Month", "USD"},
			{41.84, 437.8, month("2026-11"), "Bandwidth", "Standard Data Transfer Out", "1 GB", "USD"},
			{9.5, 410.2, month("2026-12"), "General Block Blob v2", "Hot LRS Data Stored", "1 GB/Month", "USD"},
		},
	}})
}

func startFakeCosts(t *testing.T, f *fakeCostManagement) *armClient {
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	old, oldTr := armBase, armTransport
	armBase, armTransport = srv.URL, srv.Client()
	t.Cleanup(func() { armBase, armTransport = old, oldTr })
	return newCostClient(&fakeCred{})
}

const testAcct = "/subscriptions/s/resourceGroups/g/providers/Microsoft.Storage/storageAccounts/x"

// TestCostsAskSparingly: one query covers both months; the answer is kept,
// on disk too, and shared; a throttled query isn't retried and stops all
// queries until the time Cost Management gave.
func TestCostsAskSparingly(t *testing.T) {
	f := &fakeCostManagement{}
	client := startFakeCosts(t, f)
	path := filepath.Join(t.TempDir(), "costs.json")
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()

	s := newCostService(path)
	r := s.get(ctx, client, testAcct, now)
	if r.Error != "" || f.calls.Load() != 1 {
		t.Fatalf("first read: %q, %d queries (want 1)", r.Error, f.calls.Load())
	}
	if r.LastMonth.Total != 22.86+41.84 || len(r.LastMonth.Rows) != 2 || r.MonthToDate.Total != 9.5 || r.LastMonth.Currency != "USD" || r.LastMonth.From != "2026-11-01" || r.LastMonth.To != "2026-11-30" {
		t.Errorf("months: last %+v, this %+v", r.LastMonth, r.MonthToDate)
	}
	// Kept: no query within the time to keep, in this run or the next.
	s.get(ctx, client, testAcct, now.Add(5*time.Hour))
	if newCostService(path).get(ctx, client, testAcct, now.Add(time.Hour)); f.calls.Load() != 1 {
		t.Errorf("kept figures were asked for again: %d queries", f.calls.Load())
	}
	// Shared: many callers at once, one query.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.get(ctx, client, testAcct+"2", now) }()
	}
	wg.Wait()
	if f.calls.Load() != 2 {
		t.Errorf("20 callers at once made %d queries (want 1 more)", f.calls.Load()-1)
	}
	// Throttled: one try, no retries; then nothing until the time given.
	f.throttle.Store(true)
	later := now.Add(7 * time.Hour)
	r = s.get(ctx, client, testAcct, later)
	if f.calls.Load() != 3 {
		t.Errorf("a throttled query was retried: %d queries (want 3)", f.calls.Load())
	}
	if !r.Stale || r.LastMonth == nil || r.RetryAt == "" || !strings.Contains(r.Error, "wait") {
		t.Errorf("throttled: want the last figures, marked stale with a retry time: %+v", r)
	}
	for _, id := range []string{testAcct, testAcct + "3", testAcct + "4"} {
		s.get(ctx, client, id, later.Add(90*time.Second))
	}
	if f.calls.Load() != 3 {
		t.Errorf("queries sent while Cost Management asked to wait: %d", f.calls.Load()-3)
	}
	// After the time given (120 s), it asks again.
	f.throttle.Store(false)
	if r = s.get(ctx, client, testAcct, later.Add(121*time.Second)); r.Stale || f.calls.Load() != 4 {
		t.Errorf("after the wait: stale %v, %d queries (want 4)", r.Stale, f.calls.Load())
	}
	// A new month asks again: last month has changed.
	s.get(ctx, client, testAcct, time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC))
	if f.calls.Load() != 5 {
		t.Errorf("a new month didn't ask again: %d queries", f.calls.Load())
	}
	// A refusal (no permission) isn't asked again for an hour.
	f.forbid.Store(true)
	s2 := newCostService("")
	for i := 0; i < 5; i++ {
		r = s2.get(ctx, client, testAcct, now.Add(time.Duration(i)*time.Minute))
	}
	if f.calls.Load() != 6 || !strings.Contains(r.Error, "Cost Management Reader") {
		t.Errorf("a refusal: %d queries (want 6), %q", f.calls.Load(), r.Error)
	}
}

func TestCostsByUsageDate(t *testing.T) {
	f := &fakeCostManagement{usage: true}
	client := startFakeCosts(t, f)
	r := newCostService("").get(context.Background(), client, testAcct, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC))
	if r.Error != "" || r.LastMonth.Total != 22.86+41.84 || r.MonthToDate.Total != 9.5 {
		t.Errorf("by UsageDate: %+v", r)
	}
}

// The cost client must not retry on its own: the pipeline's retries would
// multiply every throttled query.
func TestCostClientDoesNotRetry(t *testing.T) {
	f := &fakeCostManagement{}
	f.throttle.Store(true)
	client := startFakeCosts(t, f)
	_, err := client.queryCosts(context.Background(), testAcct, time.Now())
	if statusOf(err) != 429 || f.calls.Load() != 1 {
		t.Errorf("throttled query: %v after %d tries (want one)", err, f.calls.Load())
	}
}

// TestMonitorCache: Azure Monitor answers are asked once and kept, on disk
// too, shared by callers asking at once; a failure is kept for a while.
func TestMonitorCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.json")
	var calls atomic.Int64
	fetch := func() (any, error) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return map[string]int{"bytes": 42}, nil
	}
	c := newAzureCache(path)
	c.delay = time.Hour // the test saves when it wants: no timer writing after it ends
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.get("capacity|a", monitorTTL, false, fetch) }()
	}
	wg.Wait()
	if d, err := c.get("capacity|a", monitorTTL, false, fetch); err != nil || string(d) != `{"bytes":42}` || calls.Load() != 1 {
		t.Fatalf("20 callers and a repeat: %d requests (want 1), %s %v", calls.Load(), d, err)
	}
	c.saveNow()
	if newAzureCache(path).get("capacity|a", monitorTTL, false, fetch); calls.Load() != 1 {
		t.Errorf("after a restart the kept answer was asked for again")
	}
	if c.get("capacity|a", monitorTTL, true, fetch); calls.Load() != 2 {
		t.Errorf("fresh should ask again")
	}
	failing := func() (any, error) { calls.Add(1); return nil, errors.New("AuthorizationFailed") }
	for i := 0; i < 5; i++ {
		if _, err := c.get("capacity|b", monitorTTL, false, failing); err == nil {
			t.Fatal("want the failure")
		}
	}
	if calls.Load() != 3 {
		t.Errorf("a failure was asked again at once: %d requests (want 3)", calls.Load())
	}
}
