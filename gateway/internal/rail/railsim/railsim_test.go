package railsim

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail"
)

var ctx = context.Background()

// The same vector is pinned in railsim/webhook, so the two sides can't drift.
const (
	vecSecret = "whsec_test_0123456789"
	vecBody   = `{"id":"evt_1","type":"payment.succeeded"}`
	vecHeader = "t=1796300000,v1=089da0479c43d7ffdaca9ae763b0d36ef92d8b97071aea9d9bda0ef2ed93fa5a"
)

func TestVerifyMatchesTheSimulator(t *testing.T) {
	at := time.Unix(1796300000, 0)
	if err := Verify([]byte(vecSecret), vecHeader, []byte(vecBody), at, time.Minute); err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		name, header, body string
		at                 time.Time
	}{
		{"edited body", vecHeader, vecBody + " ", at},
		{"too old", vecHeader, vecBody, at.Add(2 * time.Minute)},
		{"from the future", vecHeader, vecBody, at.Add(-2 * time.Minute)},
		{"no header", "", vecBody, at},
		{"no v1", "t=1796300000", vecBody, at},
	}
	for _, c := range bad {
		if err := Verify([]byte(vecSecret), c.header, []byte(c.body), c.at, time.Minute); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	// A rotated secret: either signature may match.
	two := vecHeader + ",v1=00"
	if err := Verify([]byte(vecSecret), two, []byte(vecBody), at, time.Minute); err != nil {
		t.Errorf("two signatures: %v", err)
	}
}

// fakeSim answers like the simulator's /pay and /txn.
func fakeSim(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /pay", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["payee_vpa"] == "nobody@ybl" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"code":"UNKNOWN_PAYEE","message":"nobody@ybl is not a registered payee"}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "txn_1", "client_ref": req["client_ref"], "payee_vpa": req["payee_vpa"],
			"amount_paise": req["amount_paise"], "status": "PENDING"})
	})
	mux.HandleFunc("GET /txn/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "txn_1":
			_, _ = w.Write([]byte(`{"id":"txn_1","client_ref":"int_1","payee_vpa":"dairy@ybl","amount_paise":12000,"status":"SUCCESS","bank_reference":"123456789012"}`))
		case "txn_boom":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["txn_id"] != "txn_1" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"code":"TXN_NOT_SETTLED","message":"only a successful payment can be refunded"}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "rfd_1", "client_ref": req["client_ref"], "txn_id": req["txn_id"],
			"amount_paise": req["amount_paise"], "status": "PENDING"})
	})
	mux.HandleFunc("GET /refund/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "rfd_1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"rfd_1","client_ref":"int_1-u1","txn_id":"txn_1","amount_paise":12000,"status":"FAILURE","failure_code":"REFUND_DECLINED"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestClient(t *testing.T) {
	c := &Client{BaseURL: fakeSim(t).URL + "/"}
	tx, err := c.Submit(ctx, rail.Payment{ClientRef: "int_1", PayerVPA: "user@piegen", PayeeVPA: "dairy@ybl", Amount: 12000})
	if err != nil || tx.ID != "txn_1" || tx.Status != rail.Pending || tx.Amount != 12000 || tx.ClientRef != "int_1" {
		t.Fatalf("submit: %+v %v", tx, err)
	}
	_, err = c.Submit(ctx, rail.Payment{ClientRef: "int_2", PayerVPA: "user@piegen", PayeeVPA: "nobody@ybl", Amount: 100})
	if r, ok := rail.AsRejected(err); !ok || r.Code != "UNKNOWN_PAYEE" {
		t.Fatalf("rejected: %v", err)
	}
	tx, err = c.Status(ctx, "txn_1")
	if err != nil || tx.Status != rail.Settled || tx.BankReference != "123456789012" {
		t.Fatalf("status: %+v %v", tx, err)
	}
	if _, err := c.Status(ctx, "txn_nope"); !errors.Is(err, rail.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := c.Status(ctx, "txn_boom"); err == nil || errors.Is(err, rail.ErrNotFound) {
		t.Fatalf("server error: %v", err)
	}
	if _, ok := rail.AsRejected(err); ok {
		t.Fatal("a 502 is not a rejection")
	}
	rf, err := c.Refund(ctx, rail.RefundRequest{ClientRef: "int_1-u1", TxnID: "txn_1", Amount: 12000, Reason: "undo"})
	if err != nil || rf.ID != "rfd_1" || rf.Status != rail.Pending || rf.Amount != 12000 || rf.ClientRef != "int_1-u1" {
		t.Fatalf("refund: %+v %v", rf, err)
	}
	if _, err := c.Refund(ctx, rail.RefundRequest{ClientRef: "x", TxnID: "txn_2", Amount: 1}); err == nil {
		t.Fatal("refund of an unsettled payment accepted")
	} else if r, ok := rail.AsRejected(err); !ok || r.Code != "TXN_NOT_SETTLED" {
		t.Fatalf("refund rejection: %v", err)
	}
	rf, err = c.RefundStatus(ctx, "rfd_1")
	if err != nil || rf.Status != rail.Failed || rf.FailureCode != "REFUND_DECLINED" || rf.TxnID != "txn_1" {
		t.Fatalf("refund status: %+v %v", rf, err)
	}
	if _, err := c.RefundStatus(ctx, "rfd_nope"); !errors.Is(err, rail.ErrNotFound) {
		t.Fatalf("missing refund: %v", err)
	}
}

// With PIEGEN_TEST_RAILSIM_URL set (a running simulator), check the client
// against the real thing.
func TestClientAgainstRunningSimulator(t *testing.T) {
	url := os.Getenv("PIEGEN_TEST_RAILSIM_URL")
	if url == "" {
		t.Skip("PIEGEN_TEST_RAILSIM_URL not set")
	}
	c := &Client{BaseURL: url}
	ref := "int_live_" + time.Now().Format("150405.000000")
	p := rail.Payment{ClientRef: ref, PayerVPA: "user@piegen", PayeeVPA: "dairy@ybl", Amount: domain.Rupees(12)}
	first, err := c.Submit(ctx, p)
	if err != nil || first.Status != rail.Pending {
		t.Fatalf("submit: %+v %v", first, err)
	}
	again, err := c.Submit(ctx, p)
	if err != nil || again.ID != first.ID {
		t.Fatalf("retry made a second payment: %s vs %s (%v)", again.ID, first.ID, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		tx, err := c.Status(ctx, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if tx.Status == rail.Settled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still %s", tx.Status)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := c.Submit(ctx, rail.Payment{ClientRef: ref + "x", PayerVPA: "user@piegen", PayeeVPA: "nobody@ybl", Amount: 100}); err == nil {
		t.Fatal("unknown payee accepted")
	} else if r, ok := rail.AsRejected(err); !ok || r.Code != "UNKNOWN_PAYEE" {
		t.Fatalf("rejection: %v", err)
	}
}

func TestWebhook(t *testing.T) {
	secret := []byte(vecSecret)
	var got []rail.Txn
	applyErr := error(nil)
	h := &Webhook{Secret: secret, Apply: func(_ context.Context, tx rail.Txn) error {
		got = append(got, tx)
		return applyErr
	}}
	send := func(typ string, data string, sign bool) int {
		body := `{"id":"evt_9","type":"` + typ + `","created_at":"2026-12-03T12:00:00Z","data":` + data + `}`
		r := httptest.NewRequest(http.MethodPost, "/v1/rails/railsim/webhook", strings.NewReader(body))
		if sign {
			r.Header.Set(SignatureHeader, sign1(secret, time.Now(), []byte(body)))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	settled := `{"id":"txn_1","client_ref":"int_1","payee_vpa":"dairy@ybl","amount_paise":12000,"status":"SUCCESS"}`

	if code := send("payment.succeeded", settled, true); code != http.StatusNoContent || len(got) != 1 || got[0].Status != rail.Settled {
		t.Fatalf("settled: %d %+v", code, got)
	}
	if code := send("payment.succeeded", settled, false); code != http.StatusUnauthorized || len(got) != 1 {
		t.Fatalf("unsigned: %d", code)
	}
	// Without ApplyRefund, refund events are acknowledged and ignored.
	if code := send("refund.succeeded", `{}`, true); code != http.StatusNoContent || len(got) != 1 {
		t.Fatalf("refund: %d", code)
	}
	var refunds []rail.Refund
	h.ApplyRefund = func(_ context.Context, r rail.Refund) error {
		refunds = append(refunds, r)
		return nil
	}
	refund := `{"id":"rfd_1","client_ref":"int_1-u1","txn_id":"txn_1","amount_paise":12000,"status":"SUCCESS","bank_reference":"999988887777"}`
	if code := send("refund.succeeded", refund, true); code != http.StatusNoContent || len(refunds) != 1 ||
		refunds[0].Status != rail.Settled || refunds[0].TxnID != "txn_1" || refunds[0].BankReference != "999988887777" {
		t.Fatalf("refund with ApplyRefund: %d %+v", code, refunds)
	}
	failed := strings.Replace(strings.Replace(refund, "SUCCESS", "FAILURE", 1), `"bank_reference":"999988887777"`, `"failure_code":"REFUND_DECLINED"`, 1)
	if code := send("refund.failed", failed, true); code != http.StatusNoContent || len(refunds) != 2 ||
		refunds[1].Status != rail.Failed || refunds[1].FailureCode != "REFUND_DECLINED" {
		t.Fatalf("refund failed: %d %+v", code, refunds)
	}
	if code := send("refund.succeeded", `{"status":"WEIRD"}`, true); code != http.StatusBadRequest {
		t.Fatalf("bad refund: %d", code)
	}
	if code := send("mandate.blocked", `{}`, true); code != http.StatusNoContent || len(got) != 1 || len(refunds) != 2 {
		t.Fatalf("unknown type: %d", code)
	}
	applyErr = rail.ErrRetryLater
	if code := send("payment.failed", strings.Replace(settled, "SUCCESS", "FAILURE", 1), true); code != http.StatusServiceUnavailable {
		t.Fatalf("not ready: %d", code)
	}
	applyErr = rail.ErrBadEvent
	if code := send("payment.succeeded", settled, true); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad event: %d", code)
	}
	if code := send("payment.succeeded", `{"status":"WEIRD"}`, true); code != http.StatusBadRequest {
		t.Fatalf("unknown status: %d", code)
	}
}

// sign1 signs like the simulator does.
func sign1(secret []byte, at time.Time, body []byte) string {
	ts := time.Unix(at.Unix(), 0).Unix()
	h := hmacHex(secret, ts, body)
	return "t=" + itoa(ts) + ",v1=" + h
}
