package warmup

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBestOffer(t *testing.T) {
	fast := func(id string, prices map[string]int64) Merchant {
		return FakeMerchant{ID: id, Delay: 5 * time.Millisecond, Prices: prices}
	}
	slow := FakeMerchant{ID: "slow", Delay: time.Second, Prices: map[string]int64{"rice": 1}}

	tests := []struct {
		name         string
		item         string
		merchants    []Merchant
		wantBest     string
		wantPaise    int64
		wantErr      error
		wantFailures map[string]error
	}{
		{
			name:      "cheapest wins",
			item:      "rice",
			merchants: []Merchant{fast("a", map[string]int64{"rice": 6200}), fast("b", map[string]int64{"rice": 5900})},
			wantBest:  "b", wantPaise: 5900,
		},
		{
			name:      "tie broken by merchant name",
			item:      "rice",
			merchants: []Merchant{fast("zeta", map[string]int64{"rice": 5000}), fast("alpha", map[string]int64{"rice": 5000})},
			wantBest:  "alpha", wantPaise: 5000,
		},
		{
			name:         "slow merchant times out, even though it is cheapest",
			item:         "rice",
			merchants:    []Merchant{fast("a", map[string]int64{"rice": 6200}), slow},
			wantBest:     "a",
			wantPaise:    6200,
			wantFailures: map[string]error{"slow": context.DeadlineExceeded},
		},
		{
			name:         "merchant without the item is a failure, not an offer",
			item:         "dal",
			merchants:    []Merchant{fast("a", map[string]int64{"dal": 14500}), fast("b", map[string]int64{"rice": 1})},
			wantBest:     "a",
			wantPaise:    14500,
			wantFailures: map[string]error{"b": ErrNotStocked},
		},
		{
			name:         "nobody answers in time",
			item:         "rice",
			merchants:    []Merchant{slow},
			wantErr:      ErrNoOffers,
			wantFailures: map[string]error{"slow": context.DeadlineExceeded},
		},
		{
			name:      "no merchants at all",
			item:      "rice",
			merchants: nil,
			wantErr:   ErrNoOffers,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()

			res, err := BestOffer(ctx, tt.item, tt.merchants)

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil {
				if res.Best == nil || res.Best.Merchant != tt.wantBest || res.Best.Paise != tt.wantPaise {
					t.Fatalf("best = %+v, want %s at %d", res.Best, tt.wantBest, tt.wantPaise)
				}
			}
			if len(res.Failures) != len(tt.wantFailures) {
				t.Fatalf("failures = %v, want %d", res.Failures, len(tt.wantFailures))
			}
			for _, f := range res.Failures {
				want, ok := tt.wantFailures[f.Merchant]
				if !ok || !errors.Is(f, want) {
					t.Errorf("failure %s = %v, want %v", f.Merchant, f.Err, want)
				}
			}
		})
	}
}

// The whole point of goroutines here: ten merchants that each take 50 ms
// should answer together in about 50 ms, not 500 ms.
func TestBestOfferRunsConcurrently(t *testing.T) {
	var ms []Merchant
	for i := range 10 {
		ms = append(ms, FakeMerchant{ID: string(rune('a' + i)), Delay: 50 * time.Millisecond, Prices: map[string]int64{"rice": int64(1000 + i)}})
	}

	start := time.Now()
	res, err := BestOffer(context.Background(), "rice", ms)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatal(err)
	}
	if len(res.Offers) != 10 {
		t.Fatalf("got %d offers, want 10", len(res.Offers))
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("took %v; merchants are being called one after another", elapsed)
	}
}

func TestMerchantErrorUnwraps(t *testing.T) {
	err := error(&MerchantError{Merchant: "m", Err: ErrNotStocked})

	var me *MerchantError
	if !errors.As(err, &me) || me.Merchant != "m" {
		t.Fatalf("errors.As failed: %v", err)
	}
	if !errors.Is(err, ErrNotStocked) {
		t.Fatal("errors.Is should see the wrapped cause")
	}
}
