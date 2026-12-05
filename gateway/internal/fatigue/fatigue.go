// Package fatigue guards against approval fatigue: an agent (looping, or
// steered by an attacker) that floods its user with approval requests until
// one is tapped through. Each agent may ask for at most Limit approvals in
// any Window; the next request is refused and the agent is suspended
// (store.Decisions does that, in the same transaction as the decision).
package fatigue

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// A sliding window of approval requests per agent. The payment's own id is
// the member, so deciding the same payment twice counts it once.
var allowScript = redis.NewScript(`
-- KEYS: 1 approvals:{agent}
-- ARGV: 1 now_ms  2 window_ms  3 limit  4 intent_id
local now, window, limit = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - window)
if redis.call('ZSCORE', KEYS[1], ARGV[4]) then
  return {1, redis.call('ZCARD', KEYS[1])}
end
local n = redis.call('ZCARD', KEYS[1])
if n >= limit then
  return {0, n}
end
redis.call('ZADD', KEYS[1], now, ARGV[4])
redis.call('PEXPIRE', KEYS[1], window)
return {1, n + 1}
`)

// Guard counts approval requests.
type Guard struct {
	Client redis.UniversalClient
	Limit  int           // approvals per agent per window (default 5)
	Window time.Duration // default 1 hour
}

func key(agentID string) string { return "approvals:{" + agentID + "}" }

// Allow records an approval request for intentID and reports whether the
// agent is still within its limit. A refused request is not recorded.
func (g Guard) Allow(ctx context.Context, agentID, intentID string, now time.Time) (bool, error) {
	limit, window := g.Limit, g.Window
	if limit <= 0 {
		limit = 5
	}
	if window <= 0 {
		window = time.Hour
	}
	v, err := allowScript.Run(ctx, g.Client, []string{key(agentID)},
		now.UnixMilli(), window.Milliseconds(), limit, intentID).Slice()
	if err != nil {
		return false, fmt.Errorf("fatigue: %w", err)
	}
	ok, _ := v[0].(int64)
	return ok == 1, nil
}

// Reset clears an agent's count, when its user reinstates it.
func (g Guard) Reset(ctx context.Context, agentID string) error {
	return g.Client.Del(ctx, key(agentID)).Err()
}
