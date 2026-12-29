//go:build integration

package store

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestITHuman(t *testing.T) {
	s, db := itStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	day := now.Format(time.DateOnly)
	user, err := s.CreateUser(ctx, "viewer@example.org", "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveHumanWatch(ctx, user, "skin", "sat"); err != nil {
		t.Fatal(err)
	}
	audience := func(n int) {
		t.Helper()
		got, err := s.HumanAudience(ctx, false, now, day)
		if err != nil || len(got) != n {
			t.Fatal("audience", len(got), err)
		}
	}
	audience(1)
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			won, err := s.ClaimHumanScan(ctx)
			if err != nil {
				t.Error(err)
			}
			if won {
				winners.Add(1)
			}
		})
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatal("polling replicas", winners.Load())
	}
	if err = s.FinishHumanScan(ctx, []byte("{}"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishHumanScan(ctx, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	raw, n, err := s.HumanFeed(ctx)
	if err != nil || string(raw) != "{}" || n != 1 {
		t.Fatal("lost last good snapshot", string(raw), n, err)
	}
	if won, err := s.ClaimHumanScan(ctx); err != nil || won {
		t.Fatal("breaker failed", err)
	}
	rules, err := s.HumanWatches(ctx, user)
	if err != nil || len(rules) != 1 {
		t.Fatal(err)
	}
	claim := func(key byte, bucket string, ordinal int, want bool) {
		t.Helper()
		ok, err := s.ClaimHumanMail(ctx, rules[0], [32]byte{key}, bucket, ordinal)
		if err != nil || ok != want {
			t.Fatal("claim", key, bucket, ordinal, ok, err)
		}
	}
	claim(1, "free", 1, true)
	claim(2, "free", 1, false)
	audience(0)
	if err = s.OpenHumanCheckout(ctx, user, false, "cs", "product", now); err != nil {
		t.Fatal(err)
	}
	if err = s.OpenHumanCheckout(ctx, user, false, "cs2", "product", now); err == nil {
		t.Fatal("two live checkouts")
	}
	if err = s.PayHuman(ctx, "cs", "pay", now.Add(336*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err = s.PayHuman(ctx, "cs", "pay", now.Add(672*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if end, err := s.HumanExpiry(ctx, user, false); err != nil || !end.Equal(now.Add(336*time.Hour)) {
		t.Fatal("replay", end, err)
	}
	audience(1)
	claim(1, day, 1, false)
	for i := 1; i <= 10; i++ {
		claim(byte(i+1), day, i, true)
	}
	audience(0)
	if ok, err := s.RevokeHuman(ctx, "pay", false); err != nil || !ok {
		t.Fatal(err)
	}
	if _, err = db.Exec("DELETE FROM users WHERE id=?", user); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"human_deliveries", "human_passes", "human_watches"} {
		if n := itCount(t, db, "SELECT COUNT(*) FROM "+name); n != 0 {
			t.Fatal("personal data remains", name)
		}
	}
}
