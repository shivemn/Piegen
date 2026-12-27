// Package razorpaytest is an in-memory stand-in for the parts of
// Razorpay's API the rail uses, behaving as Razorpay's test mode does:
// success@razorpay pays, failure@razorpay with a reserved amount fails, and
// a signed webhook follows each payment and refund.
package razorpaytest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Key and Secret are the fake's API keys.
const (
	Key    = "rzp_test_fake"
	Secret = "fake-secret"
)

// Server is a running fake.
type Server struct {
	*httptest.Server
	WebhookSecret string
	WebhookURL    func() string // where to post events; nil: no webhooks

	// AutoCapture captures payments at once (an order with
	// payment_capture); otherwise they wait, authorised, for a capture.
	AutoCapture atomic.Bool
	// PendingRefunds keeps refunds pending until a status read.
	PendingRefunds atomic.Bool
	// DropWebhooks stops events, as if Razorpay couldn't reach the gateway.
	DropWebhooks atomic.Bool

	mu       sync.Mutex
	seq      int
	orders   map[string]map[string]any
	payments map[string]map[string]any
	refunds  map[string]map[string]any
	links    map[string]map[string]any
	creates  int // payments created
	pending  [][]byte
	wg       sync.WaitGroup
}

var failures = map[int64][2]string{
	104: {"GATEWAY_ERROR", "bank_technical_error"},
	201: {"GATEWAY_ERROR", "insufficient_funds"},
	204: {"BAD_REQUEST_ERROR", "incorrect_pin"},
	301: {"BAD_REQUEST_ERROR", "payment_collect_request_expired"},
	302: {"BAD_REQUEST_ERROR", "payment_cancelled"},
	404: {"BAD_REQUEST_ERROR", "payment_risk_check_failed"},
}

// New starts a fake and stops it when the test ends.
func New(t testing.TB) *Server {
	s := &Server{WebhookSecret: "fake-webhook-secret",
		orders: map[string]map[string]any{}, payments: map[string]map[string]any{}, refunds: map[string]map[string]any{},
		links: map[string]map[string]any{}}
	s.AutoCapture.Store(true)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/orders", s.createOrder)
	mux.HandleFunc("GET /v1/orders", s.listOrders)
	mux.HandleFunc("GET /v1/orders/{id}/payments", s.orderPayments)
	mux.HandleFunc("POST /v1/payments/create/upi", s.createPayment)
	mux.HandleFunc("GET /v1/payments/{id}", s.getPayment)
	mux.HandleFunc("POST /v1/payments/{id}/capture", s.capture)
	mux.HandleFunc("POST /v1/payments/{id}/refund", s.createRefund)
	mux.HandleFunc("GET /v1/payments/{id}/refunds", s.paymentRefunds)
	mux.HandleFunc("GET /v1/refunds/{id}", s.getRefund)
	mux.HandleFunc("POST /v1/payment_links", s.createLink)
	mux.HandleFunc("GET /v1/payment_links", s.listLinks)
	mux.HandleFunc("GET /v1/payment_links/{id}", s.getLink)
	mux.HandleFunc("POST /v1/payment_links/{id}/cancel", s.cancelLink)
	s.Server = httptest.NewServer(s.auth(mux))
	t.Cleanup(func() { s.wg.Wait(); s.Close() })
	return s
}

// Created reports how many payments were created.
func (s *Server) Created() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creates
}

// Payment returns a copy of a payment entity.
func (s *Server) Payment(id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.payments[id])
}

func (s *Server) auth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/l/") { // the hosted payment page: no API keys
			s.checkout(w, r)
			return
		}
		if k, sec, ok := r.BasicAuth(); !ok || k != Key || sec != Secret {
			fail(w, http.StatusUnauthorized, "BAD_REQUEST_ERROR", "Authentication failed", "NA")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) id(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s_Fake%010d", prefix, s.seq)
}

func (s *Server) createOrder(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	amt, _ := in["amount"].(float64)
	if amt < 100 {
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The amount must be atleast INR 1.00", "NA")
		return
	}
	s.mu.Lock()
	o := map[string]any{"id": s.id("order"), "entity": "order", "amount": int64(amt), "currency": "INR",
		"receipt": in["receipt"], "notes": in["notes"], "status": "created", "created_at": time.Now().Unix()}
	s.orders[o["id"].(string)] = o
	out := clone(o)
	s.mu.Unlock()
	writeJSON(w, out)
}

func (s *Server) listOrders(w http.ResponseWriter, r *http.Request) {
	receipt := r.URL.Query().Get("receipt")
	s.mu.Lock()
	var items []map[string]any
	for _, o := range s.orders {
		if receipt == "" || o["receipt"] == receipt {
			items = append(items, clone(o))
		}
	}
	s.mu.Unlock()
	writeJSON(w, collection(items))
}

func (s *Server) orderPayments(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	var items []map[string]any
	for _, p := range s.payments {
		if p["order_id"] == r.PathValue("id") {
			items = append(items, clone(p))
		}
	}
	s.mu.Unlock()
	writeJSON(w, collection(items))
}

func (s *Server) createPayment(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Amount  int64          `json:"amount"`
		OrderID string         `json:"order_id"`
		Notes   map[string]any `json:"notes"`
		Email   string         `json:"email"`
		Contact string         `json:"contact"`
		IP      string         `json:"ip"`
		UPI     struct {
			Flow, VPA string
		} `json:"upi"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.Email == "" || in.Contact == "" || in.IP == "" || in.UPI.VPA == "" {
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "a required field is missing", "input_validation_failed")
		return
	}
	s.mu.Lock()
	o, ok := s.orders[in.OrderID]
	if !ok {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The id provided does not exist", "NA")
		return
	}
	if o["amount"] != in.Amount {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "Payment amount must match the order amount", "NA")
		return
	}
	if o["status"] == "paid" {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "Order has already been paid", "NA")
		return
	}
	p, ev := s.payLocked(in.OrderID, in.Amount, in.UPI.VPA, in.Notes)
	s.mu.Unlock()
	s.post(ev)
	writeJSON(w, map[string]any{"razorpay_payment_id": p["id"]})
}

// payLocked makes a UPI payment against an order, as Razorpay's test mode
// would for this payer, and returns its event.
func (s *Server) payLocked(orderID string, amount int64, vpa string, nt map[string]any) (map[string]any, []byte) {
	s.creates++
	p := map[string]any{"id": s.id("pay"), "entity": "payment", "amount": amount, "currency": "INR",
		"status": "authorized", "order_id": orderID, "method": "upi", "vpa": vpa, "captured": false,
		"notes": nt, "created_at": time.Now().Unix(), "acquirer_data": map[string]any{"rrn": ""}}
	event := "payment.authorized"
	if f, ok := failures[amount]; ok && vpa == "failure@razorpay" {
		p["status"], p["error_code"], p["error_reason"], p["error_description"] = "failed", f[0], f[1], "test failure"
		event = "payment.failed"
	} else if vpa != "success@razorpay" && vpa != "failure@razorpay" {
		p["status"], p["error_code"], p["error_reason"] = "failed", "BAD_REQUEST_ERROR", "invalid_vpa"
		event = "payment.failed"
	} else if s.AutoCapture.Load() {
		s.captureLocked(p)
		event = "payment.captured"
	}
	s.payments[p["id"].(string)] = p
	return p, s.eventLocked(event, p, nil)
}

func (s *Server) captureLocked(p map[string]any) {
	p["status"], p["captured"] = "captured", true
	p["acquirer_data"] = map[string]any{"rrn": fmt.Sprintf("4%011d", s.seq)}
	if o, ok := s.orders[p["order_id"].(string)]; ok {
		o["status"] = "paid"
	}
	for _, l := range s.links {
		if l["order_id"] == p["order_id"] && l["status"] == "created" {
			l["status"], l["amount_paid"] = "paid", p["amount"]
			l["payments"] = []map[string]any{{"payment_id": p["id"], "plink_id": l["id"], "status": "captured",
				"amount": p["amount"], "method": "upi"}}
			b, _ := json.Marshal(map[string]any{"entity": "event", "event": "payment_link.paid",
				"contains": []string{"payment_link", "payment"}, "created_at": time.Now().Unix(),
				"payload": map[string]any{"payment_link": map[string]any{"entity": clone(l)},
					"payment": map[string]any{"entity": clone(p)}}})
			s.pending = append(s.pending, b)
		}
	}
}

func (s *Server) getPayment(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	p, ok := s.payments[r.PathValue("id")]
	out := clone(p)
	s.mu.Unlock()
	if !ok {
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The id provided does not exist", "NA")
		return
	}
	writeJSON(w, out)
}

func (s *Server) capture(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	p, ok := s.payments[r.PathValue("id")]
	if !ok || p["status"] != "authorized" {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "This payment has already been captured", "NA")
		return
	}
	s.captureLocked(p)
	out := clone(p)
	evs := append([][]byte{s.eventLocked("payment.captured", p, nil)}, s.pending...)
	s.pending = nil
	s.mu.Unlock()
	for _, ev := range evs {
		s.post(ev)
	}
	writeJSON(w, out)
}

func (s *Server) createRefund(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Amount  int64          `json:"amount"`
		Receipt string         `json:"receipt"`
		Notes   map[string]any `json:"notes"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	p, ok := s.payments[r.PathValue("id")]
	if !ok || (p["status"] != "captured" && p["status"] != "refunded") {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The payment has not been captured", "NA")
		return
	}
	var done int64
	for _, rf := range s.refunds {
		if rf["payment_id"] == p["id"] && rf["status"] != "failed" {
			done += rf["amount"].(int64)
		}
	}
	if done+in.Amount > p["amount"].(int64) {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The refund amount is more than the amount left to refund", "NA")
		return
	}
	rf := map[string]any{"id": s.id("rfnd"), "entity": "refund", "amount": in.Amount, "currency": "INR",
		"payment_id": p["id"], "receipt": in.Receipt, "notes": in.Notes, "status": "processed",
		"created_at": time.Now().Unix(), "acquirer_data": map[string]any{"arn": fmt.Sprintf("ARN%09d", s.seq)}}
	var ev []byte
	if s.PendingRefunds.Load() {
		rf["status"] = "pending"
	} else {
		ev = s.refundDoneLocked(rf)
	}
	s.refunds[rf["id"].(string)] = rf
	out := clone(rf)
	s.mu.Unlock()
	s.post(ev)
	writeJSON(w, out)
}

func (s *Server) refundDoneLocked(rf map[string]any) []byte {
	rf["status"] = "processed"
	p := s.payments[rf["payment_id"].(string)]
	var done int64
	for _, x := range s.refunds {
		if x["payment_id"] == p["id"] && x["status"] == "processed" && x["id"] != rf["id"] {
			done += x["amount"].(int64)
		}
	}
	if done+rf["amount"].(int64) >= p["amount"].(int64) {
		p["status"] = "refunded"
	}
	return s.eventLocked("refund.processed", p, rf)
}

func (s *Server) paymentRefunds(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	var items []map[string]any
	for _, rf := range s.refunds {
		if rf["payment_id"] == r.PathValue("id") {
			items = append(items, clone(rf))
		}
	}
	s.mu.Unlock()
	writeJSON(w, collection(items))
}

func (s *Server) getRefund(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	rf, ok := s.refunds[r.PathValue("id")]
	var ev []byte
	if ok && rf["status"] == "pending" {
		ev = s.refundDoneLocked(rf)
	}
	out := clone(rf)
	s.mu.Unlock()
	if !ok {
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The id provided does not exist", "NA")
		return
	}
	s.post(ev)
	writeJSON(w, out)
}

func (s *Server) eventLocked(event string, p, rf map[string]any) []byte {
	payload := map[string]any{"payment": map[string]any{"entity": clone(p)}}
	contains := []string{"payment"}
	if rf != nil {
		payload["refund"] = map[string]any{"entity": clone(rf)}
		contains = []string{"refund", "payment"}
	}
	b, _ := json.Marshal(map[string]any{"entity": "event", "account_id": "acc_Fake", "event": event,
		"contains": contains, "payload": payload, "created_at": time.Now().Unix()})
	return b
}

// post sends an event the way Razorpay does: after the API call, signed.
func (s *Server) post(ev []byte) {
	if ev == nil || s.WebhookURL == nil || s.DropWebhooks.Load() {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		time.Sleep(20 * time.Millisecond)
		m := hmac.New(sha256.New, []byte(s.WebhookSecret))
		m.Write(ev)
		req, _ := http.NewRequest(http.MethodPost, s.WebhookURL(), bytes.NewReader(ev))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Razorpay-Signature", hex.EncodeToString(m.Sum(nil)))
		req.Header.Set("X-Razorpay-Event-Id", fmt.Sprintf("evt_%d", time.Now().UnixNano()))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
}

func collection(items []map[string]any) map[string]any {
	sort.Slice(items, func(i, j int) bool { return items[i]["id"].(string) > items[j]["id"].(string) }) // newest first
	if items == nil {
		items = []map[string]any{}
	}
	return map[string]any{"entity": "collection", "count": len(items), "items": items}
}

func clone(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func fail(w http.ResponseWriter, status int, code, desc, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": code, "description": desc, "source": "business", "step": "payment_initiation", "reason": reason}})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) createLink(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	amt, _ := in["amount"].(float64)
	ref, _ := in["reference_id"].(string)
	s.mu.Lock()
	for _, l := range s.links {
		if ref != "" && l["reference_id"] == ref {
			s.mu.Unlock()
			fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "reference_id already exists", "NA")
			return
		}
	}
	id := s.id("plink")
	l := map[string]any{"id": id, "amount": int64(amt), "currency": "INR", "status": "created", "reference_id": ref,
		"notes": in["notes"], "short_url": s.URL + "/l/" + id, "order_id": "", "payments": nil,
		"created_at": time.Now().Unix()}
	s.links[id] = l
	out := clone(l)
	s.mu.Unlock()
	writeJSON(w, out)
}

func (s *Server) listLinks(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("reference_id")
	s.mu.Lock()
	items := []map[string]any{}
	for _, l := range s.links {
		if ref == "" || l["reference_id"] == ref {
			items = append(items, clone(l))
		}
	}
	s.mu.Unlock()
	writeJSON(w, map[string]any{"payment_links": items})
}

func (s *Server) getLink(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	l, ok := s.links[r.PathValue("id")]
	out := clone(l)
	s.mu.Unlock()
	if !ok {
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "The id provided does not exist", "NA")
		return
	}
	writeJSON(w, out)
}

func (s *Server) cancelLink(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	l, ok := s.links[r.PathValue("id")]
	if !ok || l["status"] != "created" {
		s.mu.Unlock()
		fail(w, http.StatusBadRequest, "BAD_REQUEST_ERROR", "Payment link cannot be cancelled", "NA")
		return
	}
	l["status"] = "cancelled"
	out := clone(l)
	s.mu.Unlock()
	writeJSON(w, out)
}

// checkout is the hosted payment page, reduced to its effect: POST
// /l/{id}?vpa=... opens the link's order and pays it as vpa.
func (s *Server) checkout(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/l/")
	s.mu.Lock()
	l, ok := s.links[id]
	if !ok || l["status"] != "created" {
		s.mu.Unlock()
		http.Error(w, "this link can't be paid", http.StatusGone)
		return
	}
	if l["order_id"] == "" {
		o := map[string]any{"id": s.id("order"), "entity": "order", "amount": l["amount"], "currency": "INR",
			"receipt": "", "status": "created", "created_at": time.Now().Unix()}
		s.orders[o["id"].(string)] = o
		l["order_id"] = o["id"]
	}
	_, ev := s.payLocked(l["order_id"].(string), l["amount"].(int64), r.URL.Query().Get("vpa"), nil)
	evs := append([][]byte{ev}, s.pending...)
	s.pending = nil
	s.mu.Unlock()
	for _, e := range evs {
		s.post(e)
	}
	w.WriteHeader(http.StatusNoContent)
}

// Payer pays the fake's links the way the checkout package pays Razorpay's:
// open the link's page and pay as vpa.
type Payer struct{}

func (Payer) Pay(ctx context.Context, linkURL, vpa string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, linkURL+"?vpa="+url.QueryEscape(vpa), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("checkout answered %d", resp.StatusCode)
	}
	return nil
}
