package pipeline

import (
	"context"
	"sync"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/policy"
)

var (
	engineOnce sync.Once
	engine     *policy.Engine
	engineErr  error
)

// newPolicy returns the real embedded policy, compiled once for all tests.
func newPolicy(t testing.TB) Policy {
	t.Helper()
	engineOnce.Do(func() { engine, engineErr = policy.New(context.Background()) })
	if engineErr != nil {
		t.Fatal(engineErr)
	}
	return engine
}
