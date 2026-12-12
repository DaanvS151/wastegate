package main

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// Adaptive concurrency. A scan runs as many listings at once as the account
// takes well: it starts at the configured number, halves when Azure answers
// "too busy" (429, 503), and adds one back after every round of successes.
// Throttled requests are retried by the pipeline; the limiter makes sure the
// scan stops adding to the pressure while that happens.

type limiter struct {
	mu        sync.Mutex
	cond      *sync.Cond
	limit     int // listings allowed in flight now
	max, min  int
	inUse     int
	ok        int // successes since the limit last changed
	lastCut   time.Time
	throttles int // times Azure said "too busy", for the scan's record
}

func newLimiter(max int) *limiter {
	if max < 1 {
		max = 1
	}
	l := &limiter{limit: max, max: max, min: min(4, max)}
	l.cond = sync.NewCond(&l.mu)
	return l
}

// acquire waits for a slot; false if ctx ended first.
func (l *limiter) acquire(ctx context.Context) bool {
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

func (l *limiter) release() {
	l.mu.Lock()
	l.inUse--
	l.cond.Signal()
	l.mu.Unlock()
}

// success counts a good answer: a full round of them raises the limit by one.
func (l *limiter) success() {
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

// throttled halves the limit, at most once every two seconds (one burst of
// busy answers is one signal).
func (l *limiter) throttled() {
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

func (l *limiter) state() (limit, max, throttles int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limit, l.max, l.throttles
}

// throttleWatch sees every attempt the pipeline makes, retries included, and
// tells the limiter about busy answers and good ones.
type throttleWatch struct{ l *limiter }

func (t throttleWatch) Do(req *policy.Request) (*http.Response, error) {
	resp, err := req.Next()
	if resp != nil {
		switch {
		case resp.StatusCode == 429 || resp.StatusCode == 503:
			t.l.throttled()
		case resp.StatusCode < 400:
			t.l.success()
		}
	}
	return resp, err
}
