package auth

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisNonces is a NonceStore shared by every gateway instance: a nonce
// seen by one is refused by all. Keys are nonce:{key_id}:<nonce> and expire
// on their own.
type RedisNonces struct{ Client redis.Cmdable }

// Remember records the nonce and reports whether it was new.
func (r RedisNonces) Remember(ctx context.Context, keyID, nonce string, ttl time.Duration) (bool, error) {
	return r.Client.SetNX(ctx, "nonce:{"+keyID+"}:"+nonce, 1, ttl).Result()
}
