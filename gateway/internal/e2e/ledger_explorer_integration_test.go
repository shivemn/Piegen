//go:build integration

package e2e

import (
	"net/http"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/receipt"
)

func TestLedgerExplorer(t *testing.T) {
	e := setup(t)
	first := e.settled("dairy@ybl", 12000, "order-1")
	e.settled("dairy@ybl", 13000, "order-2")

	var page struct{ Rows []api.LedgerRowJSON }
	if code := e.as("usr_1", http.MethodGet, "/v1/ledger", &page); code != http.StatusOK || len(page.Rows) != 2 {
		t.Fatalf("ledger: %d %+v", code, page)
	}
	for _, r := range page.Rows {
		if !r.HashOK || !r.LinkOK || len(r.Hash) != 64 || r.PayeeVPA != "dairy@ybl" {
			t.Fatalf("clean row %+v", r)
		}
	}
	if page.Rows[0].Seq != 2 || page.Rows[1].Seq != 1 || page.Rows[0].PrevHash != page.Rows[1].Hash {
		t.Fatalf("order or links: %+v", page.Rows)
	}
	var older struct{ Rows []api.LedgerRowJSON }
	if code := e.as("usr_1", http.MethodGet, "/v1/ledger?before=2", &older); code != http.StatusOK || len(older.Rows) != 1 || older.Rows[0].Seq != 1 {
		t.Fatalf("before=2: %d %+v", code, older)
	}
	var theirs struct{ Rows []api.LedgerRowJSON }
	if code := e.as("usr_2", http.MethodGet, "/v1/ledger", &theirs); code != http.StatusOK || len(theirs.Rows) != 0 {
		t.Fatalf("usr_2 sees %d rows", len(theirs.Rows))
	}

	// The user can download the same signed receipt the agent gets.
	var signed receipt.Signed
	if code := e.as("usr_1", http.MethodGet, "/v1/payments/"+first.ID+"/receipt", &signed); code != http.StatusOK || signed.Signature == "" {
		t.Fatalf("receipt: %d %+v", code, signed)
	}
	var none struct{ Error string }
	if code := e.as("usr_2", http.MethodGet, "/v1/payments/"+first.ID+"/receipt", &none); code != http.StatusNotFound {
		t.Fatalf("usr_2 got someone else's receipt: %d", code)
	}

	// Tamper with row 1: it no longer matches its hash, and row 2 still points
	// at the hash row 1 used to have, so only row 1 shows as broken.
	exec(t, e.db, `ALTER TABLE ledger DISABLE TRIGGER USER`)
	exec(t, e.db, `UPDATE ledger SET event = 'reversed' WHERE seq = 1`)
	exec(t, e.db, `ALTER TABLE ledger ENABLE TRIGGER USER`)
	if code := e.as("usr_1", http.MethodGet, "/v1/ledger", &page); code != http.StatusOK {
		t.Fatalf("ledger after tampering: %d", code)
	}
	if r := page.Rows[1]; r.Seq != 1 || r.HashOK || !r.LinkOK || r.Event != "reversed" {
		t.Fatalf("tampered row %+v", r)
	}
	if r := page.Rows[0]; !r.HashOK || !r.LinkOK {
		t.Fatalf("row after the tampered one %+v", r)
	}

	// Rewriting row 1's hash to match hides that, but then row 2's link breaks.
	exec(t, e.db, `ALTER TABLE ledger DISABLE TRIGGER USER`)
	exec(t, e.db, `UPDATE ledger SET hash = ledger_row_hash(prev_hash, seq, intent_id, event, payload_hash) WHERE seq = 1`)
	exec(t, e.db, `ALTER TABLE ledger ENABLE TRIGGER USER`)
	e.as("usr_1", http.MethodGet, "/v1/ledger", &page)
	if !page.Rows[1].HashOK || page.Rows[0].LinkOK {
		t.Fatalf("rehashed row 1, then rows %+v", page.Rows)
	}
}
