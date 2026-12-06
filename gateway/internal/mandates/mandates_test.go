package mandates

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

type world struct {
	svc      *Service
	store    *MemStore
	shiKey   ed25519.PrivateKey
	otherKey ed25519.PrivateKey
}

func newWorld(t *testing.T) *world {
	t.Helper()
	shiPub, shiKey, _ := ed25519.GenerateKey(nil)
	otherPub, otherKey, _ := ed25519.GenerateKey(nil)
	st := NewMemStore()
	st.Users["usr_shi"], st.Users["usr_other"] = shiPub, otherPub
	st.Agents["agt_shopper"], st.Agents["agt_theirs"] = "usr_shi", "usr_other"
	return &world{svc: &Service{Store: st, Now: func() time.Time { return now }}, store: st, shiKey: shiKey, otherKey: otherKey}
}

func terms(version int) domain.Mandate {
	return domain.Mandate{
		ID: "man_weekly01", Version: version, AgentID: "agt_shopper", Purpose: "weekly groceries",
		TotalCap: domain.Rupees(2000), PerTxnCap: domain.Rupees(800), ApprovalThreshold: domain.Rupees(500),
		AllowedPayees: []string{"grocer@okaxis"}, AllowedCategories: []string{"groceries"},
		ValidFrom: now, ValidUntil: now.Add(7 * 24 * time.Hour),
	}
}

func sign(m domain.Mandate, userID string, key ed25519.PrivateKey) domain.Mandate {
	m.Signature = ed25519.Sign(key, SigningBytes(userID, m))
	return m
}

func TestCreateSignedMandate(t *testing.T) {
	w := newWorld(t)
	m, err := w.svc.Create(context.Background(), "usr_shi", sign(terms(1), "usr_shi", w.shiKey))
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != domain.MandateActive || m.UserID != "usr_shi" {
		t.Fatalf("got %+v", m)
	}
	got, err := w.svc.Get(context.Background(), "usr_shi", "man_weekly01")
	if err != nil || got.TotalCap != domain.Rupees(2000) {
		t.Fatalf("Get = %+v %v", got, err)
	}
}

// Task 14's done-criterion: an edited mandate fails verification.
func TestEditedMandateIsRefused(t *testing.T) {
	edits := map[string]func(*domain.Mandate){
		"raised total cap":     func(m *domain.Mandate) { m.TotalCap = domain.Rupees(20000) },
		"added a payee":        func(m *domain.Mandate) { m.AllowedPayees = append(m.AllowedPayees, "refund@scam") },
		"added a category":     func(m *domain.Mandate) { m.AllowedCategories = append(m.AllowedCategories, "electronics") },
		"extended the window":  func(m *domain.Mandate) { m.ValidUntil = m.ValidUntil.Add(24 * time.Hour) },
		"raised approval line": func(m *domain.Mandate) { m.ApprovalThreshold = domain.Rupees(800) },
		"new purpose":          func(m *domain.Mandate) { m.Purpose = "anything" },
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			m := sign(terms(1), "usr_shi", w.shiKey)
			edit(&m) // edited after signing, as a compromised agent or client would
			if _, err := w.svc.Create(context.Background(), "usr_shi", m); !errors.Is(err, ErrBadSignature) {
				t.Fatalf("err = %v, want ErrBadSignature", err)
			}
			if _, err := w.store.Latest(context.Background(), "man_weekly01"); !errors.Is(err, ErrNotFound) {
				t.Fatal("nothing may be stored for a refused mandate")
			}
		})
	}
}

func TestCreateRefusals(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)

	// Signed by someone else, then sent as Shi.
	if _, err := w.svc.Create(ctx, "usr_shi", sign(terms(1), "usr_shi", w.otherKey)); !errors.Is(err, ErrBadSignature) {
		t.Errorf("other user's key: %v", err)
	}
	// Signed by Shi for himself, then replayed by another user: the signature names the signer.
	if _, err := w.svc.Create(ctx, "usr_other", sign(terms(1), "usr_shi", w.shiKey)); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("replayed by another user: %v", err)
	}
	theirAgent := terms(1)
	theirAgent.AgentID = "agt_theirs"
	if _, err := w.svc.Create(ctx, "usr_shi", sign(theirAgent, "usr_shi", w.shiKey)); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("someone else's agent: %v", err)
	}
	v2 := terms(2)
	if _, err := w.svc.Create(ctx, "usr_shi", sign(v2, "usr_shi", w.shiKey)); !errors.Is(err, ErrVersion) {
		t.Errorf("starting at v2: %v", err)
	}
	expired := terms(1)
	expired.ValidFrom, expired.ValidUntil = now.Add(-48*time.Hour), now.Add(-time.Hour)
	if _, err := w.svc.Create(ctx, "usr_shi", sign(expired, "usr_shi", w.shiKey)); !errors.Is(err, domain.ErrInvalidMandate) {
		t.Errorf("already expired: %v", err)
	}
	badID := terms(1)
	badID.ID = "weekly"
	if _, err := w.svc.Create(ctx, "usr_shi", sign(badID, "usr_shi", w.shiKey)); !errors.Is(err, domain.ErrInvalidMandate) {
		t.Errorf("bad id: %v", err)
	}
	invalid := terms(1)
	invalid.PerTxnCap = domain.Rupees(5000)
	if _, err := w.svc.Create(ctx, "usr_shi", sign(invalid, "usr_shi", w.shiKey)); !errors.Is(err, domain.ErrInvalidMandate) {
		t.Errorf("per-payment cap above total: %v", err)
	}

	if _, err := w.svc.Create(ctx, "usr_shi", sign(terms(1), "usr_shi", w.shiKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Create(ctx, "usr_shi", sign(terms(1), "usr_shi", w.shiKey)); !errors.Is(err, ErrVersion) {
		t.Errorf("same id twice: %v", err)
	}
}

func TestNewVersionSupersedes(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	if _, err := w.svc.Create(ctx, "usr_shi", sign(terms(1), "usr_shi", w.shiKey)); err != nil {
		t.Fatal(err)
	}

	v2 := terms(2)
	v2.TotalCap = domain.Rupees(3000)
	got, err := w.svc.NewVersion(ctx, "usr_shi", sign(v2, "usr_shi", w.shiKey))
	if err != nil || got.Version != 2 || got.Status != domain.MandateActive {
		t.Fatalf("NewVersion = %+v %v", got, err)
	}
	latest, _ := w.svc.Get(ctx, "usr_shi", "man_weekly01")
	if latest.Version != 2 || latest.TotalCap != domain.Rupees(3000) {
		t.Fatalf("latest = %+v", latest)
	}
	if v1 := w.store.versions["man_weekly01"][0]; v1.Status != domain.MandateSuperseded {
		t.Fatalf("v1 is %s, want superseded", v1.Status)
	}

	// Skipping, repeating, editing after signing, and changing the agent are refused.
	if _, err := w.svc.NewVersion(ctx, "usr_shi", sign(terms(4), "usr_shi", w.shiKey)); !errors.Is(err, ErrVersion) {
		t.Errorf("skipped a version: %v", err)
	}
	if _, err := w.svc.NewVersion(ctx, "usr_shi", sign(terms(2), "usr_shi", w.shiKey)); !errors.Is(err, ErrVersion) {
		t.Errorf("repeated v2: %v", err)
	}
	v3 := sign(terms(3), "usr_shi", w.shiKey)
	v3.PerTxnCap = domain.Rupees(1000)
	if _, err := w.svc.NewVersion(ctx, "usr_shi", v3); !errors.Is(err, ErrBadSignature) {
		t.Errorf("edited v3: %v", err)
	}
	moved := terms(3)
	moved.AgentID = "agt_theirs"
	if _, err := w.svc.NewVersion(ctx, "usr_shi", sign(moved, "usr_shi", w.shiKey)); !errors.Is(err, domain.ErrInvalidMandate) {
		t.Errorf("changed agent: %v", err)
	}
	if _, err := w.svc.NewVersion(ctx, "usr_other", sign(terms(3), "usr_other", w.otherKey)); !errors.Is(err, ErrNotFound) {
		t.Errorf("another user's mandate: %v", err)
	}
}

// Two clients racing to publish v2: exactly one wins.
func TestConcurrentNewVersionsOneWins(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	_, _ = w.svc.Create(ctx, "usr_shi", sign(terms(1), "usr_shi", w.shiKey))

	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.svc.NewVersion(ctx, "usr_shi", sign(terms(2), "usr_shi", w.shiKey)); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 || len(w.store.versions["man_weekly01"]) != 2 {
		t.Fatalf("%d winners, %d versions; want 1 and 2", wins, len(w.store.versions["man_weekly01"]))
	}
}

func TestRevoke(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	_, _ = w.svc.Create(ctx, "usr_shi", sign(terms(1), "usr_shi", w.shiKey))

	if _, err := w.svc.Revoke(ctx, "usr_other", "man_weekly01"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another user revoking: %v", err)
	}
	got, err := w.svc.Revoke(ctx, "usr_shi", "man_weekly01")
	if err != nil || got.Status != domain.MandateRevoked {
		t.Fatalf("Revoke = %+v %v", got, err)
	}
	if _, err := w.svc.Revoke(ctx, "usr_shi", "man_weekly01"); !errors.Is(err, ErrNotActive) {
		t.Fatalf("revoking twice: %v", err)
	}
	if _, err := w.svc.Get(ctx, "usr_other", "man_weekly01"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another user reading: %v", err)
	}
}

// The dashboard builds these bytes itself, in the browser, so the user signs
// what they see; dashboard/src/lib/mandate.test.ts pins the same vector.
func TestSigningBytesVectorMatchesTheDashboard(t *testing.T) {
	m := domain.Mandate{ID: "man_weekly", Version: 2, AgentID: "agt_shopper", Purpose: "Milk & eggs <weekly> \u2028 ₹ \"quoted\"",
		TotalCap: 200000, PerTxnCap: 80000, ApprovalThreshold: 50000,
		AllowedPayees: []string{"Grocer@OKAXIS", "dairy@ybl"}, AllowedCategories: []string{"pharmacy", "groceries"},
		ValidFrom: time.Unix(1764720000, 0).UTC(), ValidUntil: time.Unix(1765324800, 0).UTC()}
	const want = `{"kind":"piegen.mandate.v1","id":"man_weekly","version":2,"user":"usr_demo","agent":"agt_shopper",` +
		`"purpose":"Milk \u0026 eggs \u003cweekly\u003e \u2028 ₹ \"quoted\"","total_paise":200000,"per_txn_paise":80000,` +
		`"approval_paise":50000,"payees":["dairy@ybl","grocer@okaxis"],"categories":["groceries","pharmacy"],` +
		`"valid_from":1764720000,"valid_until":1765324800}`
	if got := string(SigningBytes("usr_demo", m)); got != want {
		t.Fatalf("signing bytes\n got %s\nwant %s", got, want)
	}
}
