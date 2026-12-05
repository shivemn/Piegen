package fatigue

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestWindow(t *testing.T) {
	ctx := context.Background()
	g := Guard{Client: redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()}), Limit: 3}
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	allow := func(agent, intent string, at time.Time) bool {
		t.Helper()
		ok, err := g.Allow(ctx, agent, intent, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for i := range 3 {
		if !allow("agt_a", fmt.Sprint("int_", i), t0.Add(time.Duration(i)*time.Minute)) {
			t.Fatalf("request %d refused", i)
		}
	}
	if allow("agt_a", "int_3", t0.Add(10*time.Minute)) {
		t.Fatal("fourth request in the hour allowed")
	}
	if !allow("agt_a", "int_1", t0.Add(10*time.Minute)) {
		t.Fatal("a payment already counted must stay allowed (a retried decision)")
	}
	if !allow("agt_b", "int_9", t0.Add(10*time.Minute)) {
		t.Fatal("limits are per agent")
	}
	// An hour after the first, it has left the window.
	if !allow("agt_a", "int_4", t0.Add(time.Hour)) {
		t.Fatal("still refused after the window moved on")
	}
	// The refused request was never counted, and a reset clears the rest.
	if err := g.Reset(ctx, "agt_a"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if !allow("agt_a", fmt.Sprint("int_new", i), t0.Add(61*time.Minute)) {
			t.Fatalf("after reset, request %d refused", i)
		}
	}
}
