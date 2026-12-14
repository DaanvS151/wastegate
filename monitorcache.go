package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Azure Monitor measures an account's capacity about once a day, but the
// picker asks for every account at once and the app asks again on every
// launch. azureCache keeps such answers on disk (with saved scans) for a
// while, shares one request among callers asking at the same time, and keeps
// failures briefly so they aren't asked again at once.

const (
	monitorTTL    = time.Hour
	monitorErrTTL = 10 * time.Minute
)

type azureCache struct {
	mu       sync.Mutex
	path     string // "" keeps answers in memory only
	m        map[string]cacheEntry
	inflight map[string]*cacheCall
	loaded   bool
	saving   bool
	delay    time.Duration // how long a burst of answers may gather before a save
}

type cacheEntry struct {
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data,omitempty"`
	Err  string          `json:"err,omitempty"`
}

type cacheCall struct {
	done chan struct{}
	e    cacheEntry
}

func newAzureCache(path string) *azureCache {
	return &azureCache{path: path, m: map[string]cacheEntry{}, inflight: map[string]*cacheCall{}, delay: 2 * time.Second}
}

// get returns the kept answer for key when it is fresh enough (ttl, or
// monitorErrTTL for a failure), and otherwise asks fetch once, whoever else
// is waiting for the same key. fresh skips the kept answer.
func (c *azureCache) get(key string, ttl time.Duration, fresh bool, fetch func() (any, error)) (json.RawMessage, error) {
	c.mu.Lock()
	c.load()
	if e, ok := c.m[key]; ok && !fresh {
		limit := ttl
		if e.Err != "" {
			limit = monitorErrTTL
		}
		if time.Since(e.At) < limit {
			c.mu.Unlock()
			return e.result()
		}
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.e.result()
	}
	call := &cacheCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	v, err := fetch()
	e := cacheEntry{At: time.Now()}
	if err != nil {
		e.Err = shortErr(err)
	} else if e.Data, err = json.Marshal(v); err != nil {
		e.Data, e.Err = nil, err.Error()
	}

	c.mu.Lock()
	delete(c.inflight, key)
	c.m[key] = e
	c.scheduleSave()
	c.mu.Unlock()
	call.e = e
	close(call.done)
	return e.result()
}

func (e cacheEntry) result() (json.RawMessage, error) {
	if e.Err != "" {
		return nil, errors.New(e.Err)
	}
	return e.Data, nil
}

func (c *azureCache) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.path == "" {
		return
	}
	if b, err := os.ReadFile(c.path); err == nil {
		var m map[string]cacheEntry
		if json.Unmarshal(b, &m) == nil {
			for k, e := range m {
				if e.Err == "" && time.Since(e.At) < 24*time.Hour {
					c.m[k] = e
				}
			}
		}
	}
}

// scheduleSave writes the kept answers a moment later, once for a burst of
// answers (the picker's). Must be called with c.mu held.
func (c *azureCache) scheduleSave() {
	if c.path == "" || c.saving {
		return
	}
	c.saving = true
	time.AfterFunc(c.delay, c.saveNow)
}

// saveNow writes the kept answers (failures aren't kept across runs).
func (c *azureCache) saveNow() {
	c.mu.Lock()
	keep := map[string]cacheEntry{}
	for k, e := range c.m {
		if e.Err == "" {
			keep[k] = e
		}
	}
	c.saving = false
	path := c.path
	c.mu.Unlock()
	if path == "" {
		return
	}
	if b, err := json.Marshal(keep); err == nil {
		os.MkdirAll(filepath.Dir(path), 0o755)
		tmp := path + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			os.Rename(tmp, path)
		}
	}
}
