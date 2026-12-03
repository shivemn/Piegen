package auth

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisNonces(t *testing.T) {
	m := miniredis.RunT(t)
	n := RedisNonces{Client: redis.NewClient(&redis.Options{Addr: m.Addr()})}
	ctx := context.Background()
	for i, want := range []bool{true, false} {
		if fresh, err := n.Remember(ctx, "agt_a", "abc", time.Minute); err != nil || fresh != want {
			t.Fatalf("call %d: fresh %v err %v", i, fresh, err)
		}
	}
	if fresh, _ := n.Remember(ctx, "agt_b", "abc", time.Minute); !fresh {
		t.Fatal("nonces are per key")
	}
	m.FastForward(time.Minute)
	if fresh, _ := n.Remember(ctx, "agt_a", "abc", time.Minute); !fresh {
		t.Fatal("an expired nonce is forgotten")
	}
}
