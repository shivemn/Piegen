package stepup

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type memStore struct {
	hash     string
	failures int
	locked   time.Time
}

func (m *memStore) PIN(context.Context, string) (string, time.Time, error) {
	return m.hash, m.locked, nil
}
func (m *memStore) SetPIN(_ context.Context, _ string, h string) error {
	m.hash, m.failures, m.locked = h, 0, time.Time{}
	return nil
}
func (m *memStore) Failed(_ context.Context, _ string, max int, until time.Time) (int, bool, error) {
	m.failures++
	if m.failures >= max {
		m.failures, m.locked = 0, until
		return 0, true, nil
	}
	return m.failures, false, nil
}
func (m *memStore) Succeeded(context.Context, string) error { m.failures = 0; return nil }

var ctx = context.Background()

func TestHashFormatAndCheck(t *testing.T) {
	h, err := Hash("482915", 1000)
	if err != nil || !strings.HasPrefix(h, "pbkdf2-sha256$1000$") || strings.Contains(h, "482915") {
		t.Fatalf("hash %q %v", h, err)
	}
	h2, _ := Hash("482915", 1000)
	if h == h2 {
		t.Fatal("same hash twice: salt not random")
	}
	for pin, want := range map[string]bool{"482915": true, "482916": false, "": false, "4829150": false} {
		if ok, err := Check(h, pin); err != nil || ok != want {
			t.Errorf("%q: %v %v", pin, ok, err)
		}
	}
	if _, err := Check("md5$x", "1"); err == nil {
		t.Error("foreign hash accepted")
	}
}

// A hash keeps working after the default iteration count rises.
func TestOldHashesStillVerify(t *testing.T) {
	old, _ := Hash("1234", 500)
	st := &memStore{hash: old}
	s := &Service{Store: st, Iterations: 2000}
	if err := s.Verify(ctx, "u", "1234"); err != nil {
		t.Fatal(err)
	}
}

func TestSet(t *testing.T) {
	st := &memStore{}
	s := &Service{Store: st, Iterations: 1000}
	for _, bad := range []string{"123", "123456789", "12a4", "", "١٢٣٤"} {
		if err := s.Set(ctx, "u", bad, ""); !errors.Is(err, ErrFormat) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := s.Set(ctx, "u", "4829", ""); err != nil {
		t.Fatal(err)
	}
	var wrong *WrongError
	if err := s.Set(ctx, "u", "1111", "0000"); !errors.As(err, &wrong) {
		t.Fatalf("change without the current PIN: %v", err)
	}
	if err := s.Set(ctx, "u", "1111", "4829"); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(ctx, "u", "1111"); err != nil {
		t.Fatal(err)
	}
}

func TestLockout(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	st := &memStore{}
	s := &Service{Store: st, Iterations: 1000, Now: func() time.Time { return now }}
	if err := s.Verify(ctx, "u", "1234"); !errors.Is(err, ErrNotSet) {
		t.Fatalf("no PIN: %v", err)
	}
	s.Set(ctx, "u", "4829", "")

	for left := 4; left >= 1; left-- {
		var w *WrongError
		if err := s.Verify(ctx, "u", "0000"); !errors.As(err, &w) || w.Left != left {
			t.Fatalf("want %d left: %v", left, err)
		}
	}
	var l *LockedError
	if err := s.Verify(ctx, "u", "0000"); !errors.As(err, &l) || !l.Until.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("fifth wrong PIN: %v", err)
	}
	if err := s.Verify(ctx, "u", "4829"); !errors.As(err, &l) {
		t.Fatalf("right PIN while locked: %v", err)
	}
	now = now.Add(15 * time.Minute)
	if err := s.Verify(ctx, "u", "4829"); err != nil {
		t.Fatalf("after the lock: %v", err)
	}
	// A right PIN clears earlier wrong tries.
	s.Verify(ctx, "u", "0000")
	s.Verify(ctx, "u", "4829")
	var w *WrongError
	if err := s.Verify(ctx, "u", "0000"); !errors.As(err, &w) || w.Left != 4 {
		t.Fatalf("count not reset: %v", err)
	}
}

func BenchmarkDefaultCost(b *testing.B) {
	h, _ := Hash("482915", DefaultIterations)
	for b.Loop() {
		Check(h, "482915")
	}
}
