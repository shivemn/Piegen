// Package domain holds Piegen's core types and rules. It has no I/O and no
// dependencies outside the standard library, so every rule is testable alone.
package domain

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Money is an amount in paise. It is never a float: ₹12.34 is Money(1234).
type Money int64

var (
	ErrInvalidAmount = errors.New("invalid amount")
	ErrOverflow      = errors.New("amount overflow")
)

// Rupees builds Money from whole rupees.
func Rupees(r int64) Money { return Money(r * 100) }

// ParseINR reads a rupee amount such as "1,23,456.78", "₹500", "Rs 99.5" or "0.01".
// It rejects negatives, more than two decimals and malformed grouping.
func ParseINR(s string) (Money, error) {
	raw := s
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "₹")
	s = strings.TrimPrefix(s, "Rs.")
	s = strings.TrimPrefix(s, "Rs")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, raw)
	}

	whole, frac, hasFrac := strings.Cut(s, ".")
	if hasFrac && (len(frac) == 0 || len(frac) > 2) {
		return 0, fmt.Errorf("%w: %q has %d decimals", ErrInvalidAmount, raw, len(frac))
	}
	if strings.Contains(whole, ",") && !validIndianGrouping(whole) {
		return 0, fmt.Errorf("%w: %q has bad digit grouping", ErrInvalidAmount, raw)
	}
	whole = strings.ReplaceAll(whole, ",", "")
	if whole == "" || !allDigits(whole) || !allDigits(frac) {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, raw)
	}

	for len(frac) < 2 {
		frac += "0"
	}
	p, _ := strconv.ParseInt(frac, 10, 64)
	r, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || r > (math.MaxInt64-p)/100 {
		return 0, fmt.Errorf("%w: %q", ErrOverflow, raw)
	}
	return Money(r*100 + p), nil
}

// String formats with the Indian digit grouping: ₹1,23,45,678.90.
func (m Money) String() string {
	sign := ""
	u := uint64(m)
	if m < 0 {
		sign = "-"
		u = uint64(-(m + 1)) + 1 // safe for math.MinInt64
	}
	return fmt.Sprintf("%s₹%s.%02d", sign, groupIndian(strconv.FormatUint(u/100, 10)), u%100)
}

// Add returns m+o, or ErrOverflow.
func (m Money) Add(o Money) (Money, error) {
	if (o > 0 && m > math.MaxInt64-o) || (o < 0 && m < math.MinInt64-o) {
		return 0, ErrOverflow
	}
	return m + o, nil
}

// Sub returns m-o, or ErrOverflow.
func (m Money) Sub(o Money) (Money, error) {
	if o == math.MinInt64 {
		return 0, ErrOverflow
	}
	return m.Add(-o)
}

// groupIndian puts commas after the last three digits, then every two:
// 12345678 -> 1,23,45,678.
func groupIndian(d string) string {
	if len(d) <= 3 {
		return d
	}
	head, tail := d[:len(d)-3], d[len(d)-3:]
	var parts []string
	for len(head) > 2 {
		parts = append([]string{head[len(head)-2:]}, parts...)
		head = head[:len(head)-2]
	}
	if head != "" {
		parts = append([]string{head}, parts...)
	}
	return strings.Join(parts, ",") + "," + tail
}

func validIndianGrouping(s string) bool {
	return groupIndian(strings.ReplaceAll(s, ",", "")) == s
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
