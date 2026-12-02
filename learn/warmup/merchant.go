package warmup

import (
	"context"
	"time"
)

// FakeMerchant answers after a fixed delay from a fixed price list.
type FakeMerchant struct {
	ID     string
	Delay  time.Duration
	Prices map[string]int64 // item -> paise
}

func (f FakeMerchant) Name() string { return f.ID }

// Price waits for Delay, unless ctx ends first.
func (f FakeMerchant) Price(ctx context.Context, item string) (int64, error) {
	t := time.NewTimer(f.Delay)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-t.C:
	}

	p, ok := f.Prices[item]
	if !ok {
		return 0, ErrNotStocked
	}
	return p, nil
}
