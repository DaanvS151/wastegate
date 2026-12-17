package app

// Settings and the config file: preferences, recent connections, and where
// they are kept.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

func (a *app) apiSettings(w http.ResponseWriter, r *http.Request) {
	var s settings
	if err := readBody(r, &s); err != nil {
		fail(w, 400, err)
		return
	}
	a.cfg.setSettings(s)
	writeJSONResp(w, a.cfg.settings())
}

type settings struct {
	Currency  string `json:"currency"`
	Region    string `json:"region"`
	KeepScans *bool  `json:"keepScans,omitempty"` // save each complete scan on this PC (default on)
}

func (s settings) keepScans() bool { return s.KeepScans == nil || *s.KeepScans }

type recentConn struct {
	Method    string        `json:"method"`
	Account   string        `json:"account"`
	ID        string        `json:"id,omitempty"`
	Container string        `json:"container,omitempty"`
	Prefix    string        `json:"prefix,omitempty"`
	Tenant    string        `json:"tenant,omitempty"`
	ClientID  string        `json:"clientId,omitempty"`
	Used      time.Time     `json:"used"`
	Fabric    *fabricTarget `json:"fabric,omitempty"` // names and IDs only
}

// config keeps settings and recent connections, never secrets.
type config struct {
	path string
	mu   sync.Mutex
	data struct {
		Settings settings     `json:"settings"`
		Recent   []recentConn `json:"recent"`
	}
}

// loadConfig reads settings from wastegate.json next to the exe when that file
// exists (portable use, e.g. from a USB stick), otherwise from the user's
// config folder.
func loadConfig() *config {
	c := &config{}
	if exe, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(exe), "wastegate.json"); fileExists(p) {
			c.path = p
		}
	}
	if c.path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return c
		}
		c.path = filepath.Join(dir, "Wastegate", "config.json")
		if old := filepath.Join(dir, "blobtree", "config.json"); !fileExists(c.path) && fileExists(old) {
			c.path = old // read the pre-rename settings; save() writes the new place
			defer func() { c.path = filepath.Join(dir, "Wastegate", "config.json") }()
		}
	}
	if b, err := os.ReadFile(c.path); err == nil {
		json.Unmarshal(b, &c.data)
	}
	return c
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (c *config) save() {
	if c.path == "" {
		return
	}
	os.MkdirAll(filepath.Dir(c.path), 0o700)
	b, _ := json.MarshalIndent(c.data, "", "  ")
	os.WriteFile(c.path, b, 0o600)
}

func (c *config) settings() settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Settings
}

func (c *config) setSettings(s settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data.Settings = s
	c.save()
}

func (c *config) recent() []recentConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]recentConn(nil), c.data.Recent...)
}

func (c *config) remember(spec authSpec, conn *connection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rc := recentConn{Method: spec.Method, Account: conn.Account, Container: conn.Container, Prefix: strings.TrimSuffix(conn.Prefix, "/"),
		Tenant: spec.Tenant, ClientID: spec.ClientID, Used: time.Now()}
	if f := conn.Fabric; f != nil {
		rc.Fabric = &fabricTarget{WorkspaceID: f.WorkspaceID, Workspace: f.Workspace, ItemID: f.ItemID, Item: f.Item, Type: f.Type, Region: f.Region}
	}
	if conn.Info != nil {
		rc.ID = conn.Info.ID
	}
	list := []recentConn{rc}
	for _, r := range c.data.Recent {
		if r.Account == rc.Account && r.Container == rc.Container && r.Prefix == rc.Prefix && r.Method == rc.Method {
			continue
		}
		list = append(list, r)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Used.After(list[j].Used) })
	if len(list) > 12 {
		list = list[:12]
	}
	c.data.Recent = list
	c.save()
}
