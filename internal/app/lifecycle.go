package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/DaanvS151/wastegate/internal/listing"
)

// Lifecycle rules: build Azure lifecycle management rules, simulate them
// exactly against the scan's index (every blob, version and snapshot, no API
// calls), and apply them to the account when asked.
//
// Azure's rules, as simulated: a rule matches blobs by prefix ("container/
// path"); base blobs move to a cooler tier or are deleted N days after they
// were last modified (or created); previous versions and snapshots are deleted
// N days after they were created (their IDs are those times). When several
// actions apply to one blob, Azure takes the cheapest: delete, then Archive,
// Cold, Cool. Tiers only move down. Soft-deleted items wait out retention.

// lcRule is one rule as the builder edits it. Days of 0 mean "no such action".
type lcRule struct {
	Name     string   `json:"name"`
	Prefixes []string `json:"prefixes"` // container/path; empty: the whole account
	By       string   `json:"by"`       // base blob age: "modified" (default), "created" or "access" (last access tracking)
	Cool     int      `json:"cool"`
	Cold     int      `json:"cold"`
	Archive  int      `json:"archive"`
	Delete   int      `json:"delete"`
	Versions int      `json:"versions"`  // delete previous versions after
	Snaps    int      `json:"snapshots"` // delete snapshots after
}

type lcAction struct {
	Count   int64         `json:"count"`
	Bytes   int64         `json:"bytes"`
	ByTier  [nTiers]int64 `json:"byTier"` // bytes by the tier they are in now
	Folders []lcFolder    `json:"folders"`
}

type lcFolder struct {
	Cont  string `json:"cont"`
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	Count int64  `json:"count"`
}

type lcSimulation struct {
	Delete       lcAction  `json:"delete"`       // current blobs
	ToCool       lcAction  `json:"toCool"`       // current blobs moving
	ToCold       lcAction  `json:"toCold"`       //
	ToArchive    lcAction  `json:"toArchive"`    //
	DelVersions  lcAction  `json:"delVersions"`  // previous versions
	DelSnapshots lcAction  `json:"delSnapshots"` //
	KeptVersions lcAction  `json:"keptVersions"` // previous versions the rules keep (newer than the limit)
	Unmatched    int64     `json:"unmatched"`    // items no rule matches
	Measured     bool      `json:"measured"`     // the scan listed versions and snapshots
	Indexed      bool      `json:"indexed"`
	Day          time.Time `json:"day"`
	Policy       any       `json:"policy"` // the rules as Azure's policy JSON
}

// lcPolicy turns builder rules into Azure's lifecycle policy rules.
func lcPolicy(rules []lcRule) []map[string]any {
	var out []map[string]any
	for i, r := range rules {
		base := map[string]any{}
		age := "daysAfterModificationGreaterThan"
		switch r.By {
		case "created":
			age = "daysAfterCreationGreaterThan"
		case "access":
			age = "daysAfterLastAccessTimeGreaterThan"
			if r.Cool > 0 { // a blob read again goes back to Hot, so data in use isn't charged Cool's read prices
				base["enableAutoTierToHotFromCool"] = true
			}
		}
		for _, a := range []struct {
			name string
			days int
		}{{"tierToCool", r.Cool}, {"tierToCold", r.Cold}, {"tierToArchive", r.Archive}, {"delete", r.Delete}} {
			if a.days > 0 {
				base[a.name] = map[string]int{age: a.days}
			}
		}
		actions := map[string]any{}
		if len(base) > 0 {
			actions["baseBlob"] = base
		}
		if r.Versions > 0 {
			actions["version"] = map[string]any{"delete": map[string]int{"daysAfterCreationGreaterThan": r.Versions}}
		}
		if r.Snaps > 0 {
			actions["snapshot"] = map[string]any{"delete": map[string]int{"daysAfterCreationGreaterThan": r.Snaps}}
		}
		filters := map[string]any{"blobTypes": []string{"blockBlob"}}
		if len(r.Prefixes) > 0 {
			filters["prefixMatch"] = r.Prefixes
		}
		name := r.Name
		if name == "" {
			name = fmt.Sprintf("wastegate%d", i+1) // rule names are letters and digits only
		}
		out = append(out, map[string]any{"enabled": true, "name": name, "type": "Lifecycle",
			"definition": map[string]any{"filters": filters, "actions": actions}})
	}
	return out
}

// ruleNameOK says whether Azure accepts a lifecycle rule name: letters and digits, up to 256.
func ruleNameOK(s string) bool {
	if len(s) > 256 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// idTime reads the time in a version or snapshot name suffix ("… · version 2024-…Z").
func idTime(name, kind string) (int64, bool) {
	i := strings.LastIndex(name, " · "+kind+" ")
	if i < 0 {
		return 0, false
	}
	s := name[i+len(" · "+kind+" "):]
	if j := strings.Index(s, " "); j >= 0 {
		s = s[:j]
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

// simulateLifecycle applies rules to every item in the index as of now.
func simulateLifecycle(root *node, ix *blobIndex, rules []lcRule, measured bool, now time.Time) (*lcSimulation, error) {
	if ix == nil || ix.bad.Load() {
		return nil, errors.New("the simulation needs the scan's blob index: scan again")
	}
	sim := &lcSimulation{Measured: measured, Indexed: true, Day: now, Policy: map[string]any{"rules": lcPolicy(rules)}}
	nowS := now.Unix()
	days := func(t int64) int64 { return (nowS - t) / 86400 }
	type key struct{ cont, path string }
	folders := map[*lcAction]map[key]*lcFolder{}
	add := func(a *lcAction, n *node, size int64, tier uint8) {
		a.Count++
		a.Bytes += size
		a.ByTier[tier] += size
		m := folders[a]
		if m == nil {
			m = map[key]*lcFolder{}
			folders[a] = m
		}
		k := key{n.cont, n.path()}
		f := m[k]
		if f == nil {
			f = &lcFolder{Cont: n.cont, Path: n.path()}
			m[k] = f
		}
		f.Bytes += size
		f.Count++
	}
	var buf []byte
	var walk func(n *node)
	walk = func(n *node) {
		dir := n.cont + "/"
		if p := n.path(); p != "" {
			dir += p + "/"
		}
		// Rules that can match something in this folder.
		var cand []*lcRule
		for i := range rules {
			r := &rules[i]
			if len(r.Prefixes) == 0 {
				cand = append(cand, r)
				continue
			}
			for _, p := range r.Prefixes {
				if strings.HasPrefix(dir, p) || strings.HasPrefix(p, dir) {
					cand = append(cand, r)
					break
				}
			}
		}
		ix.each(n.idx, &buf, func(rc *record) {
			if rc.btype != listing.BlockBlob { // the policy's blobTypes filter: page and append blobs aren't touched
				return
			}
			name := rc.name
			if i := strings.Index(name, " · "); i >= 0 {
				name = name[:i]
			}
			full := dir + name
			var match []*lcRule
			for _, r := range cand {
				if len(r.Prefixes) == 0 {
					match = append(match, r)
					continue
				}
				for _, p := range r.Prefixes {
					if strings.HasPrefix(full, p) {
						match = append(match, r)
						break
					}
				}
			}
			if len(match) == 0 {
				sim.Unmatched++
				return
			}
			switch {
			case rc.flags&recDeleted != 0: // soft-deleted: retention handles it
			case rc.flags&recVersion != 0:
				t, ok := idTime(rc.name, "version")
				if !ok {
					t = rc.mod
				}
				del := false
				for _, r := range match {
					if r.Versions > 0 && days(t) > int64(r.Versions) {
						del = true
					}
				}
				if del {
					add(&sim.DelVersions, n, rc.size, rc.tier)
				} else {
					add(&sim.KeptVersions, n, rc.size, rc.tier)
				}
			case rc.flags&recSnapshot != 0:
				t, ok := idTime(rc.name, "snapshot")
				if !ok {
					t = rc.mod
				}
				for _, r := range match {
					if r.Snaps > 0 && days(t) > int64(r.Snaps) {
						add(&sim.DelSnapshots, n, rc.size, rc.tier)
						break
					}
				}
			default: // a current blob: the cheapest action of all matching rules
				best := 0 // 4 delete, 3 archive, 2 cold, 1 cool
				for _, r := range match {
					age := days(rc.mod)
					switch {
					case r.By == "created" && rc.created > 0:
						age = days(rc.created)
					case r.By == "access" && rc.accessed > rc.mod: // never read since tracking began: Azure counts from then, at most this
						age = days(rc.accessed)
					}
					for lvl, d := range []int{0, r.Cool, r.Cold, r.Archive, r.Delete} {
						if lvl > best && d > 0 && age > int64(d) {
							best = lvl
						}
					}
				}
				// Tiers only move down; a blob already there (or cooler) stays.
				cur := map[uint8]int{1: 0, 2: 1, 3: 2, 4: 3}[rc.tier]
				if rc.tier == 0 || rc.tier == 5 {
					cur = 0 // no explicit tier: the account default, Hot here
				}
				switch {
				case best == 4:
					add(&sim.Delete, n, rc.size, rc.tier)
				case best == 3 && cur < 3:
					add(&sim.ToArchive, n, rc.size, rc.tier)
				case best == 2 && cur < 2:
					add(&sim.ToCold, n, rc.size, rc.tier)
				case best == 1 && cur < 1:
					add(&sim.ToCool, n, rc.size, rc.tier)
				}
			}
		})
		for _, d := range n.dirs {
			walk(d)
		}
	}
	walk(root)
	for a, m := range folders {
		for _, f := range m {
			a.Folders = append(a.Folders, *f)
		}
		sort.Slice(a.Folders, func(i, j int) bool { return a.Folders[i].Bytes > a.Folders[j].Bytes })
		if len(a.Folders) > 12 {
			a.Folders = a.Folders[:12]
		}
	}
	for _, a := range []*lcAction{&sim.Delete, &sim.ToCool, &sim.ToCold, &sim.ToArchive, &sim.DelVersions, &sim.DelSnapshots, &sim.KeptVersions} {
		if a.Folders == nil {
			a.Folders = []lcFolder{}
		}
	}
	return sim, nil
}

// ---------- the account's policy ----------

func (a *armClient) lifecyclePolicy(ctx context.Context, id string) (json.RawMessage, error) {
	pol, _, err := a.lifecyclePolicyState(ctx, id)
	return pol, err
}

// lifecyclePolicyState reads the account's lifecycle policy and whether it has one.
func (a *armClient) lifecyclePolicyState(ctx context.Context, id string) (json.RawMessage, bool, error) {
	var r struct {
		Properties struct {
			Policy json.RawMessage `json:"policy"`
		} `json:"properties"`
	}
	err := a.call(ctx, http.MethodGet, armBase+id+"/managementPolicies/default?api-version=2023-05-01", nil, &r)
	if err != nil && statusOf(err) == 404 {
		return json.RawMessage(`{"rules":[]}`), false, nil
	}
	return r.Properties.Policy, err == nil, err
}

// putLifecycle writes the account's whole lifecycle policy.
func (a *armClient) putLifecycle(ctx context.Context, id string, policy json.RawMessage) error {
	body := map[string]any{"properties": map[string]any{"policy": policy}}
	return a.call(ctx, http.MethodPut, armBase+id+"/managementPolicies/default?api-version=2023-05-01", body, nil)
}

// deleteLifecycle removes the account's lifecycle policy.
func (a *armClient) deleteLifecycle(ctx context.Context, id string) error {
	err := a.call(ctx, http.MethodDelete, armBase+id+"/managementPolicies/default?api-version=2023-05-01", nil, nil)
	if statusOf(err) == 404 {
		return nil
	}
	return err
}

// applyLifecycle adds rules to the account's policy, keeping the rules it has;
// a rule with the same name is replaced. It returns the policy written, and the
// one before it (and whether there was one), so it can be put back.
func (a *armClient) applyLifecycle(ctx context.Context, id string, rules []lcRule) (after, before json.RawMessage, existed bool, err error) {
	cur, existed, err := a.lifecyclePolicyState(ctx, id)
	if err != nil {
		return nil, nil, false, err
	}
	var pol struct {
		Rules []map[string]any `json:"rules"`
	}
	if len(cur) > 0 {
		if err := json.Unmarshal(cur, &pol); err != nil {
			return nil, nil, false, err
		}
	}
	add := lcPolicy(rules)
	names := map[string]bool{}
	for _, r := range add {
		names[r["name"].(string)] = true
	}
	merged := []map[string]any{}
	for _, r := range pol.Rules {
		if n, _ := r["name"].(string); !names[n] {
			merged = append(merged, r)
		}
	}
	merged = append(merged, add...)
	body := map[string]any{"properties": map[string]any{"policy": map[string]any{"rules": merged}}}
	var out struct {
		Properties struct {
			Policy json.RawMessage `json:"policy"`
		} `json:"properties"`
	}
	if err := a.call(ctx, http.MethodPut, armBase+id+"/managementPolicies/default?api-version=2023-05-01", body, &out); err != nil {
		return nil, nil, false, err
	}
	return out.Properties.Policy, cur, existed, nil
}

// ---------- API ----------

func (a *app) apiLifecycle(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	arm := a.armOf(conn)
	out := map[string]any{}
	if conn != nil {
		out["svc"] = conn.Svc
	}
	if arm == nil || conn == nil || conn.Info == nil {
		out["error"] = "Reading and applying lifecycle rules needs a Microsoft Entra ID sign-in."
		writeJSONResp(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	pol, err := arm.lifecyclePolicy(ctx, conn.Info.ID)
	if err != nil {
		out["error"] = shortErr(err)
	} else {
		out["policy"] = pol
	}
	writeJSONResp(w, out)
}

func (a *app) apiLifecycleSimulate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rules []lcRule `json:"rules"`
	}
	if err := readBody(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.res == nil {
		fail(w, 404, errNoScan)
		return
	}
	sim, err := simulateLifecycle(a.res.root, a.res.idx, req.Rules, hiddenMeasured(a.res.include), time.Now())
	if err != nil {
		fail(w, 400, err)
		return
	}
	writeJSONResp(w, sim)
}

func (a *app) apiLifecycleApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rules []lcRule `json:"rules"`
	}
	if err := readBody(r, &req); err != nil || len(req.Rules) == 0 {
		fail(w, 400, errors.New("no rules to apply"))
		return
	}
	for _, rule := range req.Rules {
		if rule.Name != "" && !ruleNameOK(rule.Name) {
			fail(w, 400, fmt.Errorf("rule name %q: Azure accepts letters and digits only", rule.Name))
			return
		}
	}
	a.mu.RLock()
	conn := a.conn
	a.mu.RUnlock()
	arm := a.armOf(conn)
	if arm == nil || conn == nil || conn.Info == nil {
		fail(w, 400, errors.New("applying lifecycle rules needs a Microsoft Entra ID sign-in"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	base := a.baselineOf(conn) // before the rules: what they save shows over the next days
	names := make([]string, 0, len(req.Rules))
	for _, rule := range req.Rules {
		names = append(names, rule.Name)
	}
	title := fmt.Sprintf("Lifecycle rules applied to %s: %s", conn.Account, strings.Join(names, ", "))
	// The record first: a policy change that couldn't be written down isn't made.
	rec := a.beginAction(conn, action{Kind: "lifecycle", Title: title, Baseline: base})
	if err := rec.ready(); err != nil {
		rec.abandon(err.Error())
		fail(w, 500, err)
		return
	}
	pol, before, existed, err := arm.applyLifecycle(ctx, conn.Info.ID, req.Rules)
	if err != nil {
		rec.abandon("Not applied: " + explain(err).Error())
		fail(w, 502, explain(err))
		return
	}
	rec.record(change{Cont: conn.Account, Kind: "policy", Policy: before, After: pol, NoPolicy: !existed})
	a.jobs.startWith("lifecycle", title, 1, 0, rec, func(ctx context.Context, j *job) error {
		j.add(1, 0)
		return nil
	})
	writeJSONResp(w, map[string]any{"ok": true, "policy": pol})
}
