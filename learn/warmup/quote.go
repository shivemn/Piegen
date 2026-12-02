// Package warmup is a small practice service for the Go ideas Piegen relies on:
// goroutines, channels, context cancellation, error wrapping and table-driven tests.
//
// It asks several merchants for the price of an item at the same time and
// returns the cheapest offer that arrives before the deadline.
package warmup

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

// ErrNotStocked is returned by a merchant that does not sell the item.
var ErrNotStocked = errors.New("item not stocked")

// ErrNoOffers is returned when no merchant produced a price in time.
var ErrNoOffers = errors.New("no offers")

// Merchant quotes a price, in paise, for an item.
// Implementations must return promptly once ctx is done.
type Merchant interface {
	Name() string
	Price(ctx context.Context, item string) (int64, error)
}

// Offer is one merchant's price.
type Offer struct {
	Merchant string `json:"merchant"`
	Paise    int64  `json:"paise"`
}

// MerchantError records why one merchant failed. It wraps the cause, so
// callers can use errors.Is(err, context.DeadlineExceeded) or ErrNotStocked.
type MerchantError struct {
	Merchant string
	Err      error
}

func (e *MerchantError) Error() string { return e.Merchant + ": " + e.Err.Error() }
func (e *MerchantError) Unwrap() error { return e.Err }

// Result holds the best offer and every failure, sorted by merchant name.
type Result struct {
	Best     *Offer
	Offers   []Offer
	Failures []*MerchantError
}

// BestOffer asks every merchant concurrently and waits for all of them,
// bounded by ctx. The total time is roughly the slowest merchant (or the
// deadline), not the sum of all merchants.
func BestOffer(ctx context.Context, item string, merchants []Merchant) (Result, error) {
	type reply struct {
		name  string
		paise int64
		err   error
	}

	// Buffered to len(merchants) so no goroutine blocks on send, even if we
	// stopped reading. That is what prevents goroutine leaks here.
	replies := make(chan reply, len(merchants))
	for _, m := range merchants {
		go func(m Merchant) {
			p, err := m.Price(ctx, item)
			replies <- reply{name: m.Name(), paise: p, err: err}
		}(m)
	}

	var res Result
	for range merchants {
		r := <-replies
		if r.err != nil {
			res.Failures = append(res.Failures, &MerchantError{Merchant: r.name, Err: r.err})
			continue
		}
		res.Offers = append(res.Offers, Offer{Merchant: r.name, Paise: r.paise})
	}

	sort.Slice(res.Offers, func(i, j int) bool {
		if res.Offers[i].Paise != res.Offers[j].Paise {
			return res.Offers[i].Paise < res.Offers[j].Paise
		}
		return res.Offers[i].Merchant < res.Offers[j].Merchant
	})
	sort.Slice(res.Failures, func(i, j int) bool { return res.Failures[i].Merchant < res.Failures[j].Merchant })

	if len(res.Offers) == 0 {
		return res, fmt.Errorf("%w for %q", ErrNoOffers, item)
	}
	best := res.Offers[0]
	res.Best = &best
	return res, nil
}
