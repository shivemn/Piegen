package razorpay_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay/razorpaytest"
)

func client(f *razorpaytest.Server) *razorpay.Client {
	return &razorpay.Client{KeyID: razorpaytest.Key, KeySecret: razorpaytest.Secret, BaseURL: f.URL,
		Merchants: []rail.Payee{{VPA: "grocer@okaxis", Name: "Kirana Mart", Category: "groceries"}},
		Wait:      time.Second, Poll: 10 * time.Millisecond}
}

func pay(ref string, paise int64) rail.Payment {
	return rail.Payment{ClientRef: ref, PayerVPA: "user@piegen", PayeeVPA: "grocer@okaxis", Amount: domain.Money(paise), Note: "milk"}
}

func TestPaymentSettles(t *testing.T) {
	f := razorpaytest.New(t)
	c := client(f)
	tx, err := c.Submit(context.Background(), pay("int_1", 16400))
	if err != nil {
		t.Fatal(err)
	}
	if tx.Status != rail.Settled || tx.ClientRef != "int_1" || tx.PayeeVPA != "grocer@okaxis" || tx.Amount != 16400 {
		t.Fatalf("got %+v", tx)
	}
	if !strings.HasPrefix(tx.ID, "pay_") || tx.BankReference == "" || !c.Owns(tx.ID) {
		t.Fatalf("id %q, rrn %q", tx.ID, tx.BankReference)
	}
}

func TestAuthorisedPaymentIsCaptured(t *testing.T) {
	f := razorpaytest.New(t)
	f.AutoCapture.Store(false)
	tx, err := client(f).Submit(context.Background(), pay("int_1", 16400))
	if err != nil || tx.Status != rail.Settled {
		t.Fatalf("got %+v, %v", tx, err)
	}
	if f.Payment(tx.ID)["status"] != "captured" {
		t.Fatalf("payment on Razorpay is %v", f.Payment(tx.ID)["status"])
	}
}

func TestRetriedSubmitPaysOnce(t *testing.T) {
	f := razorpaytest.New(t)
	c := client(f)
	ctx := context.Background()
	first, err := c.Submit(ctx, pay("int_1", 16400))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			again, err := c.Submit(ctx, pay("int_1", 16400))
			if err != nil || again.ID != first.ID {
				t.Errorf("retry got %+v, %v; want %s", again, err, first.ID)
			}
		}()
	}
	wg.Wait()
	if n := f.Created(); n != 1 {
		t.Fatalf("%d payments created, want 1", n)
	}
}

func TestReservedAmountFails(t *testing.T) {
	f := razorpaytest.New(t)
	tx, err := client(f).Submit(context.Background(), pay("int_1", 302))
	if err != nil {
		t.Fatal(err)
	}
	if tx.Status != rail.Failed || tx.FailureCode != "PAYMENT_CANCELLED" {
		t.Fatalf("got %+v", tx)
	}
}

func TestUnknownPayeeIsRejected(t *testing.T) {
	f := razorpaytest.New(t)
	p := pay("int_1", 16400)
	p.PayeeVPA = "refund@scam"
	_, err := client(f).Submit(context.Background(), p)
	if rj, ok := rail.AsRejected(err); !ok || rj.Code != "UNKNOWN_PAYEE" {
		t.Fatalf("got %v", err)
	}
	if f.Created() != 0 {
		t.Fatal("a payment was created")
	}
}

func TestBadKeysAreNotARejection(t *testing.T) {
	f := razorpaytest.New(t)
	c := client(f)
	c.KeySecret = "wrong"
	_, err := c.Submit(context.Background(), pay("int_1", 16400))
	if err == nil || errors.Is(err, rail.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, ok := rail.AsRejected(err); ok {
		t.Fatal("bad keys must not fail the payment for good")
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Fatal("the error carries the secret")
	}
}

func TestRefundOnceAndStatus(t *testing.T) {
	f := razorpaytest.New(t)
	f.PendingRefunds.Store(true) // processed on the first status read, as polling sees it
	c := client(f)
	ctx := context.Background()
	tx, _ := c.Submit(ctx, pay("int_1", 16400))
	req := rail.RefundRequest{ClientRef: "int_1-u1", TxnID: tx.ID, Amount: 16400, Reason: "undo"}
	rf, err := c.Refund(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if rf.Status != rail.Settled || rf.ClientRef != "int_1-u1" || rf.TxnID != tx.ID || rf.Amount != 16400 || !c.Owns(rf.ID) {
		t.Fatalf("got %+v", rf)
	}
	again, err := c.Refund(ctx, req)
	if err != nil || again.ID != rf.ID {
		t.Fatalf("repeat got %+v, %v", again, err)
	}
	if got, _ := c.Status(ctx, tx.ID); got.Status != rail.Settled {
		t.Fatalf("a refunded payment still settled, got %s", got.Status)
	}
	if st, err := c.RefundStatus(ctx, rf.ID); err != nil || st.Status != rail.Settled {
		t.Fatalf("status %+v, %v", st, err)
	}
	if _, err := c.Status(ctx, "pay_nope"); !errors.Is(err, rail.ErrNotFound) {
		t.Fatalf("unknown payment: %v", err)
	}
}

func TestWebhook(t *testing.T) {
	f := razorpaytest.New(t)
	f.AutoCapture.Store(false) // payment.authorized first; whoever reads it next captures it
	c := client(f)
	c.Wait = -1
	var mu sync.Mutex
	var txns []rail.Txn
	var refunds []rail.Refund
	h := &razorpay.Webhook{Secret: []byte(f.WebhookSecret), Client: c,
		Apply: func(_ context.Context, t rail.Txn) error {
			mu.Lock()
			defer mu.Unlock()
			txns = append(txns, t)
			return nil
		},
		ApplyRefund: func(_ context.Context, r rail.Refund) error {
			mu.Lock()
			defer mu.Unlock()
			refunds = append(refunds, r)
			return nil
		}}
	srv := httptest.NewServer(h)
	defer srv.Close()
	f.WebhookURL = func() string { return srv.URL }

	ctx := context.Background()
	tx, err := c.Submit(ctx, pay("int_1", 16400))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, x := range txns {
			if x.ID == tx.ID && x.Status == rail.Settled && x.ClientRef == "int_1" {
				return true
			}
		}
		return false
	})
	if _, err := c.Refund(ctx, rail.RefundRequest{ClientRef: "int_1-u1", TxnID: tx.ID, Amount: 16400}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(refunds) == 1 && refunds[0].Status == rail.Settled && refunds[0].ClientRef == "int_1-u1"
	})

	// A forged event is refused.
	body := []byte(`{"event":"payment.captured","payload":{"payment":{"entity":{"id":"pay_x","status":"captured"}}}}`)
	m := hmac.New(sha256.New, []byte("not the secret"))
	m.Write(body)
	req, _ := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(body))
	req.Header.Set(razorpay.SignatureHeader, hex.EncodeToString(m.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged webhook: %d", resp.StatusCode)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func checkoutClient(f *razorpaytest.Server) *razorpay.Client {
	c := client(f)
	c.Checkout = razorpaytest.Payer{}
	return c
}

func TestCheckoutPaysALinkOnce(t *testing.T) {
	f := razorpaytest.New(t)
	f.AutoCapture.Store(false)
	c := checkoutClient(f)
	ctx := context.Background()
	tx, err := c.Submit(ctx, pay("int_1", 16400))
	if err != nil {
		t.Fatal(err)
	}
	if tx.Status != rail.Settled || !strings.HasPrefix(tx.ID, "plink_") || tx.ClientRef != "int_1" ||
		tx.PayeeVPA != "grocer@okaxis" || tx.BankReference == "" || !c.Owns(tx.ID) {
		t.Fatalf("got %+v", tx)
	}
	again, err := c.Submit(ctx, pay("int_1", 16400))
	if err != nil || again.ID != tx.ID || f.Created() != 1 {
		t.Fatalf("retry: %+v %v, %d payments", again, err, f.Created())
	}

	rf, err := c.Refund(ctx, rail.RefundRequest{ClientRef: "int_1-u1", TxnID: tx.ID, Amount: 16400})
	if err != nil || rf.Status != rail.Settled || rf.TxnID != tx.ID || rf.ClientRef != "int_1-u1" {
		t.Fatalf("refund %+v, %v", rf, err)
	}
	if st, err := c.RefundStatus(ctx, rf.ID); err != nil || st.TxnID != tx.ID {
		t.Fatalf("refund status %+v, %v: the refund must name the link, as the gateway knows it", st, err)
	}
}

func TestCheckoutDeclineClosesTheLink(t *testing.T) {
	f := razorpaytest.New(t)
	c := checkoutClient(f)
	tx, err := c.Submit(context.Background(), pay("int_1", 302))
	if err != nil {
		t.Fatal(err)
	}
	if tx.Status != rail.Failed || tx.FailureCode != "PAYMENT_CANCELLED" {
		t.Fatalf("got %+v", tx)
	}
}

func TestCheckoutWebhook(t *testing.T) {
	f := razorpaytest.New(t)
	c := checkoutClient(f)
	c.Wait = -1
	got := make(chan rail.Txn, 10)
	h := &razorpay.Webhook{Secret: []byte(f.WebhookSecret), Client: c,
		Apply: func(_ context.Context, t rail.Txn) error { got <- t; return nil }}
	srv := httptest.NewServer(h)
	defer srv.Close()
	f.WebhookURL = func() string { return srv.URL }
	tx, err := c.Submit(context.Background(), pay("int_1", 16400))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case x := <-got:
			if x.ID == tx.ID && x.Status == rail.Settled && x.ClientRef == "int_1" {
				return
			}
		case <-deadline:
			t.Fatal("no settled link event")
		}
	}
}
