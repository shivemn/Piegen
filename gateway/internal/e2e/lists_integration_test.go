//go:build integration

package e2e

import (
	"net/http"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/api"
)

func TestUserLists(t *testing.T) {
	e := setup(t)
	paid := e.settled("dairy@ybl", 12000, "order-1")
	e.park("order-2") // ₹600 held

	var ms struct{ Mandates []api.MandateSummary }
	if code := e.as("usr_1", http.MethodGet, "/v1/mandates", &ms); code != http.StatusOK || len(ms.Mandates) != 1 {
		t.Fatalf("mandates: %d %+v", code, ms)
	}
	m := ms.Mandates[0]
	if m.ID != "man_weekly01" || !m.Usable || m.SpentPaise != 12000 || m.HeldPaise != 60000 || m.RemainingPaise != 200000-72000 || m.Signature != "" {
		t.Fatalf("mandate %+v", m)
	}
	var none struct{ Mandates []api.MandateSummary }
	if code := e.as("usr_2", http.MethodGet, "/v1/mandates", &none); code != http.StatusOK || len(none.Mandates) != 0 {
		t.Fatalf("usr_2 sees %d mandates", len(none.Mandates))
	}

	var as struct{ Agents []api.AgentJSON }
	if code := e.as("usr_1", http.MethodGet, "/v1/agents", &as); code != http.StatusOK || len(as.Agents) != 1 ||
		as.Agents[0].ID != "agt_shopper" || as.Agents[0].Status != "active" || as.Agents[0].PublicKey == "" {
		t.Fatalf("agents: %d %+v", code, as)
	}

	var ps struct{ Payments []api.IntentJSON }
	if code := e.as("usr_1", http.MethodGet, "/v1/mandates/man_weekly01/payments", &ps); code != http.StatusOK || len(ps.Payments) != 2 ||
		ps.Payments[0].ID != paid.ID || ps.Payments[0].State != "settled" || ps.Payments[1].State != "pending_approval" {
		t.Fatalf("payments: %d %+v", code, ps)
	}
	var theirs struct{ Payments []api.IntentJSON }
	if code := e.as("usr_2", http.MethodGet, "/v1/mandates/man_weekly01/payments", &theirs); code != http.StatusOK || len(theirs.Payments) != 0 {
		t.Fatalf("usr_2 sees %d payments", len(theirs.Payments))
	}
	var x struct{ Error string }
	if code := e.signed(e.agentID, e.key, http.MethodGet, "/v1/mandates", nil, &x); code != http.StatusForbidden {
		t.Fatalf("agent listed mandates: %d", code)
	}
}
