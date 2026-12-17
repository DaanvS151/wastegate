// Package limiter adapts how many requests run at once to how busy the server
// says it is.
//
// A scan runs as many listings at once as the account takes well: it starts at
// the configured number, halves when Azure answers "too busy" (429, 503), and
// adds one back after every round of successes. Throttled requests are retried
// by the Azure SDK's pipeline; the limiter makes sure the scan stops adding to
// the pressure while that happens.
package limiter

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// Limiter hands out slots for requests. Its zero value is not usable: make one
// with New.
type Limiter struct {
	mu        sync.Mutex
	cond      *sync.Cond
	limit     int // requests allowed in flight now
	max, min  int
	inUse     int
	ok        int // successes since the limit last changed
	lastCut   time.Time
	throttles int // times the server said "too busy"
}

// New returns a limiter that allows up to max requests at once, and never
// fewer than four (or max, if that's lower) however busy the server gets.
func New(max int) *Limiter {
	if max < 1 {
		max = 1
	}
	l := &Limiter{limit: max, max: max, min: min(4, max)}
	l.cond = sync.NewCond(&l.mu)
	return l
}

// Acquire waits for a slot; false if ctx ended first. Every true needs a Release.
func (l *Limiter) Acquire(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() {
		l.mu.Lock()
		l.cond.Broadcast()
		l.mu.Unlock()
	})
	defer stop()
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.inUse >= l.limit {
		if ctx.Err() != nil {
			return false
		}
		l.cond.Wait()
	}
	l.inUse++
	return true
}

// Release gives back a slot.
func (l *Limiter) Release() {
	l.mu.Lock()
	l.inUse--
	l.cond.Signal()
	l.mu.Unlock()
}

// Success counts a good answer: a full round of them raises the limit by one.
func (l *Limiter) Success() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limit >= l.max {
		return
	}
	if l.ok++; l.ok >= l.limit {
		l.limit++
		l.ok = 0
		l.cond.Broadcast()
	}
}

// Throttled halves the limit, at most once every two seconds (one burst of
// busy answers is one signal).
func (l *Limiter) Throttled() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.throttles++
	if time.Since(l.lastCut) < 2*time.Second {
		return
	}
	l.lastCut = time.Now()
	l.limit = max(l.min, l.limit/2)
	l.ok = 0
}

// State reports the limit now, the most it can be, and how many busy answers
// came back so far.
func (l *Limiter) State() (limit, max, throttles int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limit, l.max, l.throttles
}

// Policy is an Azure SDK pipeline policy, for its per-retry stage: it sees
// every attempt, retries included, and tells the limiter about busy answers
// and good ones.
func (l *Limiter) Policy() policy.Policy { return watch{l} }

type watch struct{ l *Limiter }

func (w watch) Do(req *policy.Request) (*http.Response, error) {
	resp, err := req.Next()
	if resp != nil {
		switch {
		case resp.StatusCode == 429 || resp.StatusCode == 503:
			w.l.Throttled()
		case resp.StatusCode < 400:
			w.l.Success()
		}
	}
	return resp, err
}
