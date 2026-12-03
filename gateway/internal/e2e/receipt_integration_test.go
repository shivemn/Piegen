//go:build integration

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/receipt"
)

// raw does a signed GET and returns the body as is.
func (e *env) raw(path string, signed bool) (int, []byte) {
	e.t.Helper()
	r, _ := http.NewRequest(http.MethodGet, e.gateway.URL+path, nil)
	if signed {
		auth.SignRequest(r, e.agentID, e.key, time.Now(), "e2e-nonce-"+strconv.FormatInt(1e6+e.nonce.Add(1), 10))
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestReceiptVerifiesWithThePublishedKey(t *testing.T) {
	e := setup(t)
	_, out := e.pay("dairy@ybl", 12000, "order-1")
	e.waitFor(out.ID, "settled")

	code, keyDoc := e.raw("/v1/receipts/key", false) // no signature needed: it's public
	var key struct {
		KeyID     string `json:"key_id"`
		PublicKey string `json:"public_key"`
	}
	json.Unmarshal(keyDoc, &key)
	pub, _ := base64.StdEncoding.DecodeString(key.PublicKey)
	if code != http.StatusOK || len(pub) != 32 {
		t.Fatalf("key: %d %s", code, keyDoc)
	}

	code, doc := e.raw("/v1/intents/"+out.ID+"/receipt", true)
	if code != http.StatusOK {
		t.Fatalf("receipt: %d %s", code, doc)
	}
	r, err := receipt.Verify(pub, doc)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "settled" || r.AmountPaise != 12000 || r.Decision == nil || r.Decision.Verdict != "allow" ||
		len(r.Ledger) != 1 || r.Ledger[0].Event != "settled" || r.RailTxnID == "" {
		t.Fatalf("receipt %+v", r)
	}

	// Someone else's receipt is not found, as with the payment itself.
	if code, _ := e.raw("/v1/intents/int_nope/receipt", true); code != http.StatusNotFound {
		t.Fatalf("unknown: %d", code)
	}
	// A denied payment gets a receipt too, with its "denied" ledger row.
	_, scam := e.pay("refund@scam", 100, "order-2")
	_, doc = e.raw("/v1/intents/"+scam.ID+"/receipt", true)
	if r, err := receipt.Verify(pub, doc); err != nil || r.Ledger[0].Event != "denied" {
		t.Fatalf("denied receipt: %+v %v", r, err)
	}
}

func TestLedgerVerifyFindsTampering(t *testing.T) {
	e := setup(t)
	for i, payee := range []string{"dairy@ybl", "refund@scam", "dairy@ybl"} {
		_, out := e.pay(payee, 100, "order-"+strconv.Itoa(i))
		if payee == "dairy@ybl" {
			e.waitFor(out.ID, "settled")
		}
	}
	var st ledgerStatus
	_, body := e.raw("/v1/ledger/verify", false)
	json.Unmarshal(body, &st)
	if !st.OK || st.Rows != 3 || st.HeadSeq != 3 || len(st.HeadHash) != 64 {
		t.Fatalf("clean ledger: %s", body)
	}

	// The table refuses edits; an operator with owner rights can switch that
	// off. The chain still gives them away.
	exec(t, e.db, `ALTER TABLE ledger DISABLE TRIGGER USER`)
	exec(t, e.db, `UPDATE ledger SET event = 'reversed' WHERE seq = 2`)
	exec(t, e.db, `ALTER TABLE ledger ENABLE TRIGGER USER`)
	_, body = e.raw("/v1/ledger/verify", false)
	st = ledgerStatus{}
	json.Unmarshal(body, &st)
	if st.OK || st.Broken != 2 {
		t.Fatalf("tampered ledger: %s", body)
	}
}

type ledgerStatus struct {
	OK       bool   `json:"ok"`
	Rows     int64  `json:"rows"`
	HeadSeq  int64  `json:"head_seq"`
	HeadHash string `json:"head_hash"`
	Broken   int64  `json:"first_broken_seq"`
}
