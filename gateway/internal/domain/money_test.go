package domain

import (
	"errors"
	"math"
	"testing"
)

func TestParseINR(t *testing.T) {
	tests := []struct {
		in      string
		want    Money
		wantErr error
	}{
		{"0.01", 1, nil},
		{"500", 50000, nil},
		{"₹500", 50000, nil},
		{"Rs 99.5", 9950, nil},
		{"Rs.99.50", 9950, nil},
		{" 1,23,456.78 ", 12345678, nil},
		{"1,000", 100000, nil},
		{"12,34,56,789", 123456789 * 100, nil},
		{"", 0, ErrInvalidAmount},
		{"₹", 0, ErrInvalidAmount},
		{"-5", 0, ErrInvalidAmount},
		{"1.234", 0, ErrInvalidAmount},
		{"1.", 0, ErrInvalidAmount},
		{".5", 0, ErrInvalidAmount},
		{"12,3456", 0, ErrInvalidAmount}, // wrong grouping
		{"1,23,4567", 0, ErrInvalidAmount},
		{"123,456", 0, ErrInvalidAmount}, // western grouping is rejected on purpose
		{"1e5", 0, ErrInvalidAmount},
		{"99999999999999999999", 0, ErrOverflow},
		{"92233720368547758.07", math.MaxInt64, nil}, // the largest amount that fits
		{"92233720368547758.08", 0, ErrOverflow},     // one paisa more
		{"92233720368547758.99", 0, ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseINR(tt.in)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("got %d paise, want %d", got, tt.want)
			}
		})
	}
}

func TestMoneyString(t *testing.T) {
	tests := []struct {
		m    Money
		want string
	}{
		{0, "₹0.00"},
		{5, "₹0.05"},
		{99950, "₹999.50"},
		{100000, "₹1,000.00"},
		{12345678, "₹1,23,456.78"},
		{1234567890, "₹1,23,45,678.90"},
		{-250, "-₹2.50"},
		{math.MinInt64, "-₹92,23,37,20,36,85,47,758.08"},
	}
	for _, tt := range tests {
		if got := tt.m.String(); got != tt.want {
			t.Errorf("%d.String() = %q, want %q", int64(tt.m), got, tt.want)
		}
	}
}

// Formatting then parsing must give back the same amount.
func TestMoneyRoundTrip(t *testing.T) {
	for _, m := range []Money{1, 99, 100, 123456, 9999999, 100000000000} {
		got, err := ParseINR(m.String())
		if err != nil || got != m {
			t.Errorf("round trip of %d: got %d, %v", m, got, err)
		}
	}
}

func TestMoneyOverflow(t *testing.T) {
	if _, err := Money(math.MaxInt64).Add(1); !errors.Is(err, ErrOverflow) {
		t.Error("MaxInt64 + 1 should overflow")
	}
	if _, err := Money(math.MinInt64).Sub(1); !errors.Is(err, ErrOverflow) {
		t.Error("MinInt64 - 1 should overflow")
	}
	if _, err := Money(0).Sub(math.MinInt64); !errors.Is(err, ErrOverflow) {
		t.Error("0 - MinInt64 should overflow")
	}
	if got, err := Rupees(10).Add(Rupees(5)); err != nil || got != Rupees(15) {
		t.Errorf("10 + 5 = %v, %v", got, err)
	}
}
