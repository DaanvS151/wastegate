package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

// Billed costs from Azure Cost Management: what an account actually cost, by
// meter. List prices only estimate storage; the bill also has operations,
// data transfer, Microsoft Defender and more, often more than storage itself.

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
	Fetched     string      `json:"fetched"`
}

// resourceGroupOf returns the resource group scope of a resource ID: Cost
// Management queries a group and filters it to the one resource.
func resourceGroupOf(id string) (string, error) {
	i := strings.Index(strings.ToLower(id), "/providers/")
	if i < 0 || !strings.Contains(strings.ToLower(id[:i]), "/resourcegroups/") {
		return "", fmt.Errorf("not a resource ID: %s", id)
	}
	return id[:i], nil
}

// costs reads the billed cost of one resource between two dates (inclusive).
func (a *armClient) costs(ctx context.Context, id string, from, to time.Time) (*costPeriod, error) {
	rg, err := resourceGroupOf(id)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"type":       "ActualCost",
		"timeframe":  "Custom",
		"timePeriod": map[string]string{"from": from.Format("2006-01-02") + "T00:00:00Z", "to": to.Format("2006-01-02") + "T23:59:59Z"},
		"dataset": map[string]any{
			"granularity": "None",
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
	var r struct {
		Properties struct {
			Columns []struct{ Name string } `json:"columns"`
			Rows    [][]any                 `json:"rows"`
		} `json:"properties"`
	}
	u := armBase + rg + "/providers/Microsoft.CostManagement/query?api-version=2023-11-01"
	// Cost Management throttles hard (HTTP 429); wait and try again a few times.
	for try := 0; ; try++ {
		err = a.call(ctx, http.MethodPost, u, body, &r)
		var re *azcore.ResponseError
		if err == nil || !errors.As(err, &re) || re.StatusCode != 429 || try >= 4 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(10*(try+1)) * time.Second):
		}
	}
	if err != nil {
		return nil, err
	}
	col := map[string]int{}
	for i, c := range r.Properties.Columns {
		col[c.Name] = i
	}
	p := &costPeriod{From: from.Format("2006-01-02"), To: to.Format("2006-01-02")}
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
	for _, row := range r.Properties.Rows {
		cr := costRow{Category: str(row, "MeterSubCategory"), Meter: str(row, "Meter"), Unit: str(row, "UnitOfMeasure"), Quantity: num(row, "UsageQuantity"), Cost: num(row, "Cost")}
		if c := str(row, "Currency"); c != "" {
			p.Currency = c
		}
		p.Total += cr.Cost
		p.Rows = append(p.Rows, cr)
	}
	return p, nil
}

var costCache sync.Map // id -> costEntry

type costEntry struct {
	r  *costReport
	at time.Time
}

// accountCosts reads last month's and this month's billed cost, one query at a
// time (Cost Management throttles parallel ones), cached for an hour: the
// data itself updates only a few times a day.
func (a *armClient) accountCosts(ctx context.Context, id string, now time.Time) *costReport {
	if v, ok := costCache.Load(id); ok && time.Since(v.(costEntry).at) < time.Hour {
		return v.(costEntry).r
	}
	now = now.UTC()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	rep := &costReport{Fetched: now.Format(time.RFC3339)}
	var err error
	if rep.LastMonth, err = a.costs(ctx, id, first.AddDate(0, -1, 0), first.AddDate(0, 0, -1)); err != nil {
		rep.Error = costError(err)
		return rep // not cached: try again next time
	}
	if rep.MonthToDate, err = a.costs(ctx, id, first, now); err != nil {
		rep.Error = costError(err)
	}
	costCache.Store(id, costEntry{rep, time.Now()})
	return rep
}

func costError(err error) string {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		switch re.StatusCode {
		case 401, 403:
			return "Your sign-in can't read costs for this subscription. Cost Management Reader (or Reader) on the subscription or resource group allows it."
		case 429:
			return "Azure Cost Management is busy (too many requests). Try again in a minute."
		}
	}
	return shortErr(err)
}
