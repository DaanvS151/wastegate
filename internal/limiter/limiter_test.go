package limiter

import (
	"context"
	"testing"
	"time"
)

func TestBacksOffAndRecovers(t *testing.T) {
	l := New(32)
	l.Throttled()
	if limit, _, n := l.State(); limit != 16 || n != 1 {
		t.Fatalf("after a busy answer: limit %d, %d busy", limit, n)
	}
	l.Throttled() // the same burst: no second cut
	if limit, _, n := l.State(); limit != 16 || n != 2 {
		t.Fatalf("one burst is one signal: limit %d, %d busy", limit, n)
	}
	l.lastCut = time.Time{}
	for range 5 {
		l.Throttled()
		l.lastCut = time.Time{}
	}
	if limit, _, _ := l.State(); limit != 4 {
		t.Fatalf("never below four: %d", limit)
	}
	for range 4 { // a full round of good answers adds one
		l.Success()
	}
	if limit, _, _ := l.State(); limit != 5 {
		t.Fatalf("after a round of successes: %d", limit)
	}
}

func TestAcquireHonoursLimitAndContext(t *testing.T) {
	l := New(1)
	if !l.Acquire(context.Background()) {
		t.Fatal("first slot refused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if l.Acquire(ctx) {
		t.Fatal("a second slot while the only one is taken")
	}
	l.Release()
	if !l.Acquire(context.Background()) {
		t.Fatal("slot not given back")
	}
}
