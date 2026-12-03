package risk

import (
	"context"
	"embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

//go:embed lua/*.lua
var scripts embed.FS

var (
	featuresScript = redis.NewScript(mustRead("lua/features.lua"))
	observeScript  = redis.NewScript(mustRead("lua/observe.lua"))
)

func mustRead(name string) string {
	b, err := scripts.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// RedisFeatures keeps agent histories in Redis: feat:{agent} (count, mean,
// variance), payees:{agent} (a set) and recent:{agent} (attempt times).
// One round trip per payment scored.
type RedisFeatures struct {
	Client      redis.Scripter
	BurstWindow time.Duration // default 10 minutes; match RulesConfig.BurstWindow
	TTL         time.Duration // history kept this long after the last payment (default 90 days)
}

func keys(agentID string) (feat, payees, recent string) {
	tag := "{" + agentID + "}"
	return "feat:" + tag, "payees:" + tag, "recent:" + tag
}

// Features implements FeatureStore.
func (s RedisFeatures) Features(ctx context.Context, agentID, intentID, payee string, now time.Time) (Features, error) {
	feat, payees, recent := keys(agentID)
	w := s.BurstWindow
	if w <= 0 {
		w = 10 * time.Minute
	}
	v, err := featuresScript.Run(ctx, s.Client, []string{feat, payees, recent},
		now.UnixMilli(), w.Milliseconds(), strings.ToLower(payee), intentID).Slice()
	if err != nil {
		return Features{}, err
	}
	if len(v) != 5 {
		return Features{}, fmt.Errorf("features returned %d values", len(v))
	}
	n, _ := v[0].(int64)
	mean, err1 := strconv.ParseFloat(fmt.Sprint(v[1]), 64)
	m2, err2 := strconv.ParseFloat(fmt.Sprint(v[2]), 64)
	if err1 != nil || err2 != nil {
		return Features{}, fmt.Errorf("bad stored features for %s", agentID)
	}
	known, _ := v[3].(int64)
	attempts, _ := v[4].(int64)
	return Features{Payments: int(n), Mean: mean, M2: m2, KnownPayee: known == 1, Attempts: int(attempts)}, nil
}

// Observe implements FeatureStore.
func (s RedisFeatures) Observe(ctx context.Context, agentID, payee string, amount domain.Money) error {
	feat, payees, _ := keys(agentID)
	ttl := s.TTL
	if ttl <= 0 {
		ttl = 90 * 24 * time.Hour
	}
	return observeScript.Run(ctx, s.Client, []string{feat, payees}, int64(amount), strings.ToLower(payee), ttl.Milliseconds()).Err()
}
