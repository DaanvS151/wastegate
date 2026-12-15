package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Traffic and IO, from Azure Monitor: requests, data in and out, latency and
// availability over time, and totals by operation, result and sign-in type.
// These are management calls, not storage transactions, and are cached. Who
// made the requests (IP, app, identity) is only in the account's resource
// logs; diagLogs says whether they go anywhere.

type trafficPoint struct {
	T        string  `json:"t"`
	Requests int64   `json:"requests"`
	In       int64   `json:"in"`
	Out      int64   `json:"out"`
	Latency  float64 `json:"latency"` // average end-to-end, ms
	Avail    float64 `json:"avail"`   // %
}

type trafficSplit struct {
	Name     string `json:"name"`
	Requests int64  `json:"requests"`
	In       int64  `json:"in,omitempty"`
	Out      int64  `json:"out,omitempty"`
}

type logStatus struct {
	Configured bool     `json:"configured"`
	Workspace  string   `json:"workspace,omitempty"` // Log Analytics workspace resource ID
	Storage    string   `json:"storage,omitempty"`   // or a storage account the logs go to
	Categories []string `json:"categories,omitempty"`
	Error      string   `json:"error,omitempty"`
}

type trafficReport struct {
	Range    string         `json:"range"`
	Grain    string         `json:"grain"`
	Points   []trafficPoint `json:"points"`
	Requests int64          `json:"requests"`
	In       int64          `json:"in"`
	Out      int64          `json:"out"`
	ByAPI    []trafficSplit `json:"byApi"`
	ByResult []trafficSplit `json:"byResult"`
	ByAuth   []trafficSplit `json:"byAuth"`
	Logs     logStatus      `json:"logs"`
	Error    string         `json:"error,omitempty"`
}

type metricResp struct {
	Value []struct {
		Name       struct{ Value string } `json:"name"`
		Timeseries []struct {
			Meta []struct {
				Name  struct{ Value string } `json:"name"`
				Value string                 `json:"value"`
			} `json:"metadatavalues"`
			Data []struct {
				Time    string   `json:"timeStamp"`
				Total   *float64 `json:"total"`
				Average *float64 `json:"average"`
			} `json:"data"`
		} `json:"timeseries"`
	} `json:"value"`
}

func (a *armClient) metrics(ctx context.Context, id string, q url.Values) (*metricResp, error) {
	q.Set("api-version", "2023-10-01")
	var r metricResp
	err := a.call(ctx, http.MethodGet, armBase+id+"/blobServices/default/providers/microsoft.insights/metrics?"+q.Encode(), nil, &r)
	return &r, err
}

var trafficCache sync.Map // id|range -> trafficEntry

type trafficEntry struct {
	r  *trafficReport
	at time.Time
}

// traffic reads an account's blob traffic for the last day, week or month.
func (a *armClient) traffic(ctx context.Context, id, rng string) *trafficReport {
	key := id + "|" + rng
	if v, ok := trafficCache.Load(key); ok && time.Since(v.(trafficEntry).at) < 5*time.Minute {
		return v.(trafficEntry).r
	}
	span, grain := "P1D", "PT1H"
	switch rng {
	case "7d":
		span, grain = "P7D", "PT6H"
	case "30d":
		span, grain = "P30D", "P1D"
	default:
		rng = "24h"
	}
	rep := &trafficReport{Range: rng, Grain: grain, Points: []trafficPoint{}, ByAPI: []trafficSplit{}, ByResult: []trafficSplit{}, ByAuth: []trafficSplit{}}
	var wg sync.WaitGroup
	var mu sync.Mutex
	fail := func(err error) {
		mu.Lock()
		if rep.Error == "" {
			rep.Error = shortErr(err)
		}
		mu.Unlock()
	}
	wg.Add(4)
	go func() { // over time
		defer wg.Done()
		r, err := a.metrics(ctx, id, url.Values{"metricnames": {"Transactions,Ingress,Egress,SuccessE2ELatency,Availability"},
			"aggregation": {"Total,Average"}, "interval": {grain}, "timespan": {span}})
		if err != nil {
			fail(err)
			return
		}
		byTime := map[string]*trafficPoint{}
		for _, v := range r.Value {
			for _, ts := range v.Timeseries {
				for _, d := range ts.Data {
					p := byTime[d.Time]
					if p == nil {
						p = &trafficPoint{T: d.Time}
						byTime[d.Time] = p
					}
					tot := func() int64 {
						if d.Total != nil {
							return int64(*d.Total)
						}
						return 0
					}
					switch v.Name.Value {
					case "Transactions":
						p.Requests = tot()
					case "Ingress":
						p.In = tot()
					case "Egress":
						p.Out = tot()
					case "SuccessE2ELatency":
						if d.Average != nil {
							p.Latency = *d.Average
						}
					case "Availability":
						if d.Average != nil {
							p.Avail = *d.Average
						}
					}
				}
			}
		}
		mu.Lock()
		for _, p := range byTime {
			rep.Points = append(rep.Points, *p)
			rep.Requests += p.Requests
			rep.In += p.In
			rep.Out += p.Out
		}
		sort.Slice(rep.Points, func(i, j int) bool { return rep.Points[i].T < rep.Points[j].T })
		mu.Unlock()
	}()
	go func() { // by operation
		defer wg.Done()
		r, err := a.metrics(ctx, id, url.Values{"metricnames": {"Transactions,Ingress,Egress"}, "aggregation": {"Total"}, "interval": {"FULL"},
			"timespan": {span}, "top": {"50"}, "orderby": {"Total desc"}, "$filter": {"ApiName eq '*'"}})
		if err != nil {
			fail(err)
			return
		}
		by := map[string]*trafficSplit{}
		for _, v := range r.Value {
			for _, ts := range v.Timeseries {
				name := ""
				if len(ts.Meta) > 0 {
					name = ts.Meta[0].Value
				}
				s := by[name]
				if s == nil {
					s = &trafficSplit{Name: name}
					by[name] = s
				}
				for _, d := range ts.Data {
					if d.Total == nil {
						continue
					}
					switch v.Name.Value {
					case "Transactions":
						s.Requests += int64(*d.Total)
					case "Ingress":
						s.In += int64(*d.Total)
					case "Egress":
						s.Out += int64(*d.Total)
					}
				}
			}
		}
		mu.Lock()
		for _, s := range by {
			rep.ByAPI = append(rep.ByAPI, *s)
		}
		sort.Slice(rep.ByAPI, func(i, j int) bool { return rep.ByAPI[i].Requests > rep.ByAPI[j].Requests })
		mu.Unlock()
	}()
	go func() { // by result and sign-in type, from one query split both ways
		defer wg.Done()
		r, err := a.metrics(ctx, id, url.Values{"metricnames": {"Transactions"}, "aggregation": {"Total"}, "interval": {"FULL"}, "timespan": {span},
			"top": {"100"}, "$filter": {"ResponseType eq '*' and Authentication eq '*'"}})
		if err != nil {
			fail(err)
			return
		}
		res, auth := map[string]int64{}, map[string]int64{}
		for _, v := range r.Value {
			for _, ts := range v.Timeseries {
				var n int64
				for _, d := range ts.Data {
					if d.Total != nil {
						n += int64(*d.Total)
					}
				}
				for _, m := range ts.Meta {
					switch strings.ToLower(m.Name.Value) {
					case "responsetype":
						res[m.Value] += n
					case "authentication":
						auth[m.Value] += n
					}
				}
			}
		}
		mu.Lock()
		for k, v := range res {
			rep.ByResult = append(rep.ByResult, trafficSplit{Name: k, Requests: v})
		}
		for k, v := range auth {
			rep.ByAuth = append(rep.ByAuth, trafficSplit{Name: k, Requests: v})
		}
		sort.Slice(rep.ByResult, func(i, j int) bool { return rep.ByResult[i].Requests > rep.ByResult[j].Requests })
		sort.Slice(rep.ByAuth, func(i, j int) bool { return rep.ByAuth[i].Requests > rep.ByAuth[j].Requests })
		mu.Unlock()
	}()
	go func() { // where the resource logs go, if anywhere
		defer wg.Done()
		var r struct {
			Value []struct {
				Properties struct {
					WorkspaceID      string `json:"workspaceId"`
					StorageAccountID string `json:"storageAccountId"`
					Logs             []struct {
						Category string `json:"category"`
						Enabled  bool   `json:"enabled"`
					} `json:"logs"`
				} `json:"properties"`
			} `json:"value"`
		}
		err := a.call(ctx, http.MethodGet, armBase+id+"/blobServices/default/providers/Microsoft.Insights/diagnosticSettings?api-version=2021-05-01-preview", nil, &r)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			rep.Logs.Error = shortErr(err)
			return
		}
		for _, s := range r.Value {
			for _, l := range s.Properties.Logs {
				if l.Enabled {
					rep.Logs.Categories = append(rep.Logs.Categories, l.Category)
				}
			}
			if len(rep.Logs.Categories) > 0 {
				rep.Logs.Configured = true
				rep.Logs.Workspace, rep.Logs.Storage = s.Properties.WorkspaceID, s.Properties.StorageAccountID
			}
		}
	}()
	wg.Wait()
	if rep.Error == "" {
		trafficCache.Store(key, trafficEntry{rep, time.Now()})
	}
	return rep
}

func (a *app) apiTraffic(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	arm := a.armFor(id, "")
	if arm == nil || id == "" {
		writeJSONResp(w, trafficReport{Error: "Traffic comes from Azure Monitor, which needs a Microsoft Entra ID sign-in."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	writeJSONResp(w, arm.traffic(ctx, id, r.URL.Query().Get("range")))
}

// readStats is 30 days of reads from an account's blobs, as Azure Monitor
// counts them: Get Blob calls (and Data Lake file reads) and the bytes they
// returned.
type readStats struct {
	Ops   int64 `json:"ops"`
	Bytes int64 `json:"bytes"`
}

// reads asks Azure Monitor for the account's reads over the last 30 days: one
// query, totals only.
func (a *armClient) reads(ctx context.Context, id string) (*readStats, error) {
	r, err := a.metrics(ctx, id, url.Values{"metricnames": {"Transactions,Egress"}, "aggregation": {"Total"}, "interval": {"FULL"},
		"timespan": {"P30D"}, "$filter": {"ApiName eq 'GetBlob' or ApiName eq 'ReadFile'"}})
	if err != nil {
		return nil, err
	}
	out := &readStats{}
	for _, v := range r.Value {
		for _, ts := range v.Timeseries {
			for _, d := range ts.Data {
				if d.Total == nil {
					continue
				}
				switch v.Name.Value {
				case "Transactions":
					out.Ops += int64(*d.Total)
				case "Egress":
					out.Bytes += int64(*d.Total)
				}
			}
		}
	}
	return out, nil
}

// readsOf is an account's reads, kept for an hour like Azure Monitor's other figures.
func (a *app) readsOf(ctx context.Context, info *accountInfo) (*readStats, error) {
	arm := a.armFor(info.ID, info.Tenant)
	if arm == nil {
		return nil, errors.New("needs a Microsoft Entra ID sign-in")
	}
	data, err := a.monitorCache().get("reads|"+info.ID, monitorTTL, false, func() (any, error) { return arm.reads(ctx, info.ID) })
	if err != nil {
		return nil, err
	}
	var rd readStats
	if err := json.Unmarshal(data, &rd); err != nil {
		return nil, err
	}
	return &rd, nil
}

// apiReads is the open account's reads: GET /api/reads?id=…
func (a *app) apiReads(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	info := a.accountByID(id)
	if info == nil { // opened some other way: the connection knows it
		a.mu.RLock()
		if c := a.conn; c != nil && c.Info != nil && strings.EqualFold(c.Info.ID, id) {
			acc := *c.Info
			info = &acc
		}
		a.mu.RUnlock()
	}
	if info == nil {
		writeJSONResp(w, map[string]string{"error": "the account isn't known here"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	rd, err := a.readsOf(ctx, info)
	if err != nil { // the page says so where reads would be: not a failed request
		writeJSONResp(w, map[string]string{"error": shortErr(err)})
		return
	}
	writeJSONResp(w, rd)
}
